<?php

namespace App\Jobs;

use App\Audit\AuditLogger;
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
use Throwable;

/**
 * Deletes a staging copy: its databases (dumped first, like any database
 * deletion), its site (the account stays: it still has the live site) and
 * the address record it was given. The live site is not touched.
 */
class DeleteStaging implements ShouldQueue
{
    use Queueable;

    public int $tries = 3;

    public array $backoff = [30, 120];

    public int $timeout = 3600;

    public function __construct(public int $stagingId, public ?int $actorId = null)
    {
        $this->onConnection(config('mycpanel.backups.connection'))->onQueue('backups');
    }

    public function handle(AgentClient $agent): void
    {
        $st = SiteStaging::with('domain', 'owner')->find($this->stagingId);
        if (! $st || $st->status !== 'deleting') {
            return;
        }
        try {
            foreach ($st->databases ?? [] as $d) {
                if (empty($d['staging'])) {
                    continue;
                }
                try {
                    $agent->deleteDatabase($d['engine'], $d['staging']);
                } catch (AgentException $e) {
                    if ($e->getCode() !== 404) {
                        throw $e;
                    }
                }
                HostedDatabase::where('engine', $d['engine'])->where('name', $d['staging'])->delete();
                Cache::forget('agent.db_list');
            }
            $site = $st->staging_domain_id ? Domain::find($st->staging_domain_id) : null;
            if ($site) {
                try {
                    $agent->deleteDomain($site->domain);
                } catch (AgentException $e) {
                    if ($e->getCode() !== 404) {
                        throw $e;
                    }
                }
                $site->delete();
            }
        } catch (AgentException $e) {
            if (! $e->isPermanent()) {
                throw $e;
            }
            $this->fail($st, $e->detail());

            return;
        }
        if ($st->dns_record) {
            StagingDns::remove($agent, $st);
        }
        AuditLogger::record('staging.deleted', $st->owner, ['domain' => $st->domain?->domain, 'staging' => $st->host,
            'databases' => array_column($st->databases ?? [], 'staging')], actor: $this->actor());
        $st->delete();
    }

    public function failed(Throwable $e): void
    {
        if ($st = SiteStaging::find($this->stagingId)) {
            $this->fail($st, $e instanceof AgentException ? $e->detail() : $e->getMessage());
        }
    }

    private function fail(SiteStaging $st, string $error): void
    {
        $st->forceFill(['status' => 'ready', 'error' => __('Deleting the copy failed: :e', ['e' => mb_substr($error, 0, 2000)])])->save();
        AuditLogger::record('staging.delete_failed', $st->owner, ['staging' => $st->host, 'error' => mb_substr($error, 0, 255)], actor: $this->actor());
    }

    private function actor(): ?User
    {
        return $this->actorId ? User::find($this->actorId) : null;
    }
}
