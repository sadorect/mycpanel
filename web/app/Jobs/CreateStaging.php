<?php

namespace App\Jobs;

use App\Audit\AuditLogger;
use App\Enums\DomainStatus;
use App\Hosting\PlanLimits;
use App\Hosting\StagingConfig;
use App\Hosting\StagingDns;
use App\Models\Domain;
use App\Models\HostedDatabase;
use App\Models\SiteStaging;
use App\Models\User;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Str;
use RuntimeException;
use Throwable;

/**
 * Makes a staging copy: a new site of the same account, a copy of each
 * chosen database, the live files and data copied in (addresses rewritten
 * to the copy's host), the copy's config pointed at its own databases and
 * a password in front of it. Anything that fails takes all of it away
 * again. Runs once.
 */
class CreateStaging implements ShouldQueue
{
    use Queueable;

    public int $tries = 1;

    public int $timeout = 21900;

    /** What this run created, taken away again on failure. */
    private ?Domain $site = null;

    /** @var list<HostedDatabase> */
    private array $created = [];

    public function __construct(public int $stagingId)
    {
        $this->onConnection(config('mycpanel.backups.connection'))->onQueue('backups');
    }

    public function handle(AgentClient $agent, PlanLimits $limits): void
    {
        $st = SiteStaging::with('domain.owner', 'domain.deploy')->find($this->stagingId);
        if (! $st || $st->status !== 'creating' || ! $st->domain) {
            return;
        }
        $live = $st->domain;
        $owner = $live->owner;
        $chosen = $st->databases ?? [];
        try {
            if ($why = $limits->refusal($owner, 'sites') ?? ($chosen ? $limits->refusal($owner, 'databases', count($chosen)) : null)) {
                throw new RuntimeException($why);
            }
            if (Domain::where('domain', $st->host)->exists()) {
                throw new RuntimeException(__(':h is already a site.', ['h' => $st->host]));
            }
            $notes = [];

            // 1. the site
            $this->site = Domain::create(['domain' => $st->host, 'owner_id' => $live->owner_id, 'system_user' => $live->system_user,
                'php_version' => $live->php_version, 'web_dir' => $live->web_dir]);
            $agent->createDomain($st->host, $live->system_user, $live->php_version, $live->web_dir);
            $this->site->forceFill(['status' => DomainStatus::Active, 'last_error' => null])->save();
            $st->forceFill(['staging_domain_id' => $this->site->id])->save();

            // 2. its databases
            $map = [];
            foreach ($chosen as $i => $d) {
                $name = StagingConfig::databaseName($d['live']);
                $res = $agent->createDatabase($d['engine'], $live->system_user, $name);
                if (empty($res['password'])) {
                    throw new RuntimeException(__('The database :n already exists on the server.', ['n' => $name]));
                }
                $this->created[] = HostedDatabase::create(['engine' => $d['engine'], 'name' => $name, 'owner_id' => $live->owner_id, 'system_user' => $live->system_user]);
                Cache::forget('agent.db_list');
                $chosen[$i]['staging'] = $name;
                $map[$d['live']] = ['name' => $name, 'password' => $res['password']];
            }
            $st->forceFill(['databases' => $chosen])->save();

            // 3. the copy
            $hosts = ['www.'.$live->domain => $st->host, $live->domain => $st->host];
            $files = ! $live->deploy;
            $res = $agent->copySite($live->domain, $st->host, $files,
                array_map(fn ($d) => ['engine' => $d['engine'], 'from' => $d['live'], 'to' => $d['staging']], $chosen),
                array_map(fn ($f, $t) => ['from' => $f, 'to' => $t], array_keys($hosts), $hosts));
            $notes = array_merge($notes, $res['warnings'] ?? []);
            if (! $files) {
                $notes[] = __(':d is published from Git, so only its databases were copied: deploy your branch to :h on the Git deploy page.', ['d' => $live->domain, 'h' => $st->host]);
            }

            // 4. its config
            $rewritten = [];
            if ($files) {
                foreach (StagingConfig::candidates($live->web_dir) as $rel) {
                    $path = '/domains/'.$st->host.'/'.$rel;
                    try {
                        $content = $agent->readFile($live->system_user, $path, 1 << 20)['content'];
                    } catch (AgentException $e) {
                        if ($e->getCode() === 404) {
                            continue;
                        }
                        throw $e;
                    }
                    $uses = StagingConfig::databaseOf($rel, $content);
                    if ($uses !== null && $uses !== '' && ! isset($map[$uses])) {
                        $notes[] = __(':f still uses the database :db, which was not copied: the copy changes the live data.', ['f' => $rel, 'db' => $uses]);
                    }
                    $new = StagingConfig::rewrite($rel, $content, $map, $hosts);
                    if ($new !== null) {
                        $agent->writeFile($live->system_user, $path, $new, overwrite: true);
                        $rewritten[] = $rel;
                    }
                }
                if ($map && ! $rewritten) {
                    $notes[] = __('No wp-config.php or .env with the database settings was found: point the copy\'s config at its databases yourself.');
                }
            }

            // 5. a password in front of it
            $user = 'staging';
            $password = Str::random(20);
            $agent->setSiteRules($st->host, ['protected' => [['path' => '/', 'realm' => 'Staging copy of '.$live->domain,
                'users' => [['name' => $user, 'password' => $password]]]]]);

            // 6. its address
            if ($note = $this->addDnsRecord($agent, $st, $live)) {
                $notes[] = $note;
            }
        } catch (Throwable $e) {
            $this->undo($agent, $st);
            $this->fail($st, $e instanceof AgentException ? $e->detail() : $e->getMessage());

            return;
        }

        $st->forceFill(['status' => 'ready', 'config_files' => $rewritten, 'auth_user' => $user, 'auth_password' => $password,
            'notes' => $notes, 'error' => null])->save();
        AuditLogger::record('staging.created', $owner, ['domain' => $live->domain, 'staging' => $st->host,
            'databases' => array_column($chosen, 'staging'), 'files' => $files, 'config' => $rewritten], actor: $this->actor($st));
        if ($live->https) {
            ConfigureHttps::dispatch($this->site->id, true, false, false, $st->requested_by);
        }
    }

    public function failed(Throwable $e): void
    {
        if ($st = SiteStaging::find($this->stagingId)) {
            $this->fail($st, $e instanceof AgentException ? $e->detail() : $e->getMessage());
        }
    }

    /**
     * When the live site's zone is hosted here, the copy gets the same
     * addresses as the zone's apex (unless a record of that name or a
     * wildcard already answers). Otherwise the owner is told what to add.
     */
    private function addDnsRecord(AgentClient $agent, SiteStaging $st, Domain $live): ?string
    {
        $label = Str::beforeLast($st->host, '.'.$live->domain);
        $elsewhere = __('Point :h at this server (an A record like :d\'s) so it can be reached.', ['h' => $st->host, 'd' => $live->domain]);
        try {
            $zone = $agent->dnsZone($live->domain);
        } catch (AgentException $e) {
            if ($e->getCode() === 404 || $e->getCode() === 503) {
                return $elsewhere;
            }
            throw $e;
        }
        $records = $zone['records'] ?? [];
        if (collect($records)->contains(fn ($r) => in_array($r['name'], [$label, '*'], true))) {
            return null;
        }
        $apex = collect($records)->filter(fn ($r) => $r['name'] === '@' && in_array($r['type'], ['A', 'AAAA'], true));
        if ($apex->isEmpty()) {
            return $elsewhere;
        }
        foreach ($apex as $r) {
            $records[] = ['id' => '', 'name' => $label, 'type' => $r['type'], 'value' => $r['value'], 'ttl' => $r['ttl'] ?? 0];
        }
        $agent->setZoneRecords($live->domain, $records);
        $st->forceFill(['dns_record' => true])->save();

        return null;
    }

    private function undo(AgentClient $agent, SiteStaging $st): void
    {
        foreach ($this->created as $db) {
            try {
                $agent->deleteDatabase($db->engine, $db->name);
                $db->delete();
            } catch (AgentException $e) {
                report($e); // the row stays, so it can be deleted by hand
            }
        }
        Cache::forget('agent.db_list');
        if ($this->site) {
            try {
                if ($this->site->status === DomainStatus::Active) {
                    $agent->deleteDomain($this->site->domain);
                }
                $this->site->delete();
            } catch (AgentException $e) {
                report($e);
                $this->site->forceFill(['status' => DomainStatus::Failed, 'last_error' => 'Staging copy failed; delete this site: '.mb_substr($e->detail(), 0, 500)])->save();
            }
        }
        if ($st->dns_record) {
            StagingDns::remove($agent, $st);
        }
    }

    private function fail(SiteStaging $st, string $error): void
    {
        $st->forceFill(['status' => 'failed', 'error' => mb_substr($error, 0, 2000), 'staging_domain_id' => null])->save();
        AuditLogger::record('staging.create_failed', $st->owner, ['domain' => $st->domain?->domain, 'staging' => $st->host,
            'error' => mb_substr($error, 0, 255)], actor: $this->actor($st));
    }

    private function actor(SiteStaging $st): ?User
    {
        return $st->requested_by ? User::find($st->requested_by) : null;
    }
}
