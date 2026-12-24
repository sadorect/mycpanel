<?php

namespace App\Services\Setup;

use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\DB;

/**
 * What is left to do after installing: each check says ok, warn (works,
 * but something is missing), fail (broken) or off (a feature not enabled),
 * with how to fix it. Shown on /admin/setup.
 */
class SetupChecks
{
    public const OK = 'ok';

    public const WARN = 'warn';

    public const FAIL = 'fail';

    public const OFF = 'off';

    /** @var list<array{key: string, title: string, status: string, detail: string, fix: ?string}> */
    private array $checks = [];

    public function __construct(private AgentClient $agent) {}

    /** @return list<array{key: string, title: string, status: string, detail: string, fix: ?string}> */
    public function run(): array
    {
        $this->checks = [];
        if (! $this->agentCheck()) {
            return $this->checks;
        }
        $this->panelAddress();
        $this->workers();
        $this->liveUpdates();
        $this->alertMail();
        $this->twoFactor();
        $this->firewall();
        $this->quotas();
        $this->mail();
        $this->backups();
        $this->updates();

        return $this->checks;
    }

    private function add(string $key, string $title, string $status, string $detail, ?string $fix = null): void
    {
        $this->checks[] = compact('key', 'title', 'status', 'detail', 'fix');
    }

    /** Calls the agent; null when the feature is off there (503). */
    private function call(callable $fn): ?array
    {
        try {
            return $fn($this->agent);
        } catch (AgentException $e) {
            if ($e->getCode() === 503) {
                return null;
            }
            throw $e;
        }
    }

    private function agentCheck(): bool
    {
        try {
            $h = $this->agent->health();
        } catch (AgentException $e) {
            $this->add('agent', __('Host agent'), self::FAIL, __('The panel cannot reach mycpanel-agent: :e', ['e' => $e->getMessage()]),
                __('Check it with: systemctl status mycpanel-agent; journalctl -u mycpanel-agent'));

            return false;
        }
        $panel = (string) config('mycpanel.version');
        $agent = (string) ($h['version'] ?? '?');
        if ($panel !== 'dev' && strtok($panel, '-') !== strtok($agent, '-')) {
            $this->add('agent', __('Host agent'), self::WARN, __('The agent is version :a, the panel :p.', ['a' => $agent, 'p' => $panel]),
                __('Install both from the same release: rerun install.sh.'));
        } else {
            $this->add('agent', __('Host agent'), self::OK, __('Version :a is running.', ['a' => $agent]));
        }

        return true;
    }

    private function panelAddress(): void
    {
        try {
            $p = $this->call(fn ($a) => $a->panel());
        } catch (AgentException $e) {
            $this->add('panel', __('Panel address and certificate'), self::WARN, $e->detail());

            return;
        }
        if ($p === null) {
            $this->add('panel', __('Panel address and certificate'), self::OFF, __('The agent does not serve the panel (no --panel-root): its web server is set up by hand.'));

            return;
        }
        if (($p['host'] ?? '') === '') {
            $this->add('panel', __('Panel address and certificate'), self::WARN,
                __('The panel is reached by IP address with a self-signed certificate, so browsers warn.'),
                __('Point a hostname at this server and rerun install.sh with --hostname NAME.'));
        } elseif ($p['self_signed'] ?? true) {
            $this->add('panel', __('Panel address and certificate'), self::WARN,
                __('No Let\'s Encrypt certificate for :h yet: the panel uses a self-signed one.', ['h' => $p['host']]).(($p['cert_error'] ?? '') !== '' ? ' '.__('Last attempt: :e', ['e' => $p['cert_error']]) : ''),
                __('Make :h point to this server (DNS A/AAAA record) and keep port 80 open; it is retried every 6 hours, or use "Get certificate now".', ['h' => $p['host']]));
        } else {
            $this->add('panel', __('Panel address and certificate'), self::OK,
                __(':url, Let\'s Encrypt certificate valid until :d.', ['url' => $p['url'], 'd' => substr((string) ($p['cert']['not_after'] ?? ''), 0, 10)]));
        }
    }

    private function age(string $key): ?int
    {
        $t = Cache::get($key);

        return $t ? now()->timestamp - (int) $t : null;
    }

    private function workers(): void
    {
        $sched = $this->age('heartbeat.scheduler');
        if ($sched === null || $sched > 180) {
            $this->add('scheduler', __('Scheduler'), self::FAIL,
                $sched === null ? __('The scheduler has not run yet.') : __('The scheduler last ran :m minutes ago.', ['m' => intdiv($sched, 60)]),
                __('Certificate checks, alerts and scheduled backups need it: systemctl status mycpanel-scheduler'));
        } else {
            $this->add('scheduler', __('Scheduler'), self::OK, __('Runs every minute.'));
        }
        foreach (['default' => [__('Queue worker'), 'mycpanel-queue'], 'long' => [__('Long jobs worker'), 'mycpanel-queue-long-1 mycpanel-queue-long-2'], 'backups' => [__('Backup worker'), 'mycpanel-queue-backups']] as $q => [$title, $unit]) {
            $age = $this->age('heartbeat.queue.'.$q);
            if ($age !== null && $age <= 300) {
                $this->add('queue-'.$q, $title, self::OK, __('Picks up jobs.'));
            } elseif ($q !== 'default' && $this->busy($q)) {
                // a backup or a large copy runs longer than the heartbeat's limit
                $this->add('queue-'.$q, $title, self::OK, __('Busy with a long job.'));
            } elseif ($sched === null || $sched > 180) {
                $this->add('queue-'.$q, $title, self::WARN, __('Unknown until the scheduler runs.'));
            } else {
                $this->add('queue-'.$q, $title, self::FAIL, __('No job has been picked up for a while: site changes and backups wait.'), 'systemctl status '.$unit);
            }
        }
    }

    /** Is a worker of this queue on a job right now (picked up within the job's own limit)? */
    private function busy(string $queue): bool
    {
        $c = config("queue.connections.$queue");

        return ($c['driver'] ?? null) === 'database'
            && DB::connection($c['connection'])->table($c['table'])->where('queue', $queue)
                ->where('reserved_at', '>', now()->timestamp - $c['retry_after'])->exists();
    }

    private function liveUpdates(): void
    {
        if (config('broadcasting.default') !== 'reverb') {
            $this->add('reverb', __('Live updates'), self::WARN, __('Broadcasting is off: the monitoring page refreshes by polling.'), __('Set BROADCAST_CONNECTION=reverb and the REVERB_ settings in .env.'));

            return;
        }
        $c = config('broadcasting.connections.reverb.options');
        $sock = @fsockopen((string) ($c['host'] ?? '127.0.0.1'), (int) ($c['port'] ?? 8081), $errno, $errstr, 2);
        if ($sock) {
            fclose($sock);
            $this->add('reverb', __('Live updates'), self::OK, __('Reverb is running.'));
        } else {
            $this->add('reverb', __('Live updates'), self::FAIL, __('Reverb does not answer (:e).', ['e' => $errstr]), 'systemctl status mycpanel-reverb');
        }
    }

    private function alertMail(): void
    {
        $mailer = (string) config('mail.default');
        if (in_array($mailer, ['log', 'array'], true)) {
            $this->add('alert-mail', __('Mail from the panel'), self::WARN, __('Alerts and password links are only written to the log (MAIL_MAILER=:m).', ['m' => $mailer]),
                __('Set MAIL_MAILER (smtp with MAIL_HOST, MAIL_USERNAME…, or sendmail when this server sends mail) in :f, then php artisan config:cache.', ['f' => base_path('.env')]));
        } else {
            $this->add('alert-mail', __('Mail from the panel'), self::OK, __('Sent with :m from :f.', ['m' => $mailer, 'f' => config('mail.from.address')]));
        }
    }

    private function twoFactor(): void
    {
        config('mycpanel.security.require_admin_2fa')
            ? $this->add('2fa', __('Two-factor for administrators'), self::OK, __('Required.'))
            : $this->add('2fa', __('Two-factor for administrators'), self::WARN, __('Not required.'), __('Set REQUIRE_ADMIN_2FA=true.'));
    }

    private function firewall(): void
    {
        $f = $this->call(fn ($a) => $a->firewall());
        if ($f === null) {
            $this->add('firewall', __('Firewall'), self::OFF, __('Not managed by the panel (agent without --firewall).'));
        } elseif ($f['settings']['enabled'] ?? false) {
            $this->add('firewall', __('Firewall'), self::OK, __('On: only the ports in use are open.'));
        } else {
            $this->add('firewall', __('Firewall'), self::WARN, __('Off: every listening port is reachable.'), __('Turn it on under Firewall.'));
        }
    }

    private function quotas(): void
    {
        $l = $this->call(fn ($a) => $a->limits());
        if ($l === null) {
            $this->add('quotas', __('Disk limits'), self::OFF, __('Resource limits are not enabled on the agent.'));
        } elseif ($l['quota'] ?? false) {
            $this->add('quotas', __('Disk limits'), self::OK, __('Enforced by disk quotas.'));
        } else {
            $this->add('quotas', __('Disk limits'), self::WARN, __('Shown but not enforced: the filesystem holding /home has no user quotas.').(($l['quota_note'] ?? '') !== '' ? ' '.$l['quota_note'] : ''),
                __('Add usrquota to its mount options in /etc/fstab, remount, then: quotacheck -cum /home && quotaon -u /home'));
        }
    }

    private function mail(): void
    {
        $m = $this->call(fn ($a) => $a->mailOverview());
        if ($m === null || ! ($m['setup']['enabled'] ?? false)) {
            $this->add('mail', __('E-mail hosting'), self::OFF, $m === null ? __('Not enabled on the agent.') : __('Not set up yet (Mail & DNS settings).'));

            return;
        }
        $host = (string) ($m['setup']['hostname'] ?? '');
        $this->add('mail', __('E-mail hosting'), self::OK, __('Mail host :h.', ['h' => $host]));
        // the network checks are slow: once per 10 minutes
        [$port25, $ptr] = Cache::remember('setup.mail-network.'.$host, 600, function () use ($host) {
            $s = @fsockopen('gmail-smtp-in.l.google.com', 25, $errno, $errstr, 5);
            if ($s) {
                fclose($s);
            }
            $ip = gethostbyname($host);
            $rev = $ip !== $host ? gethostbyaddr($ip) : false;

            return [(bool) $s, [$ip !== $host ? $ip : null, $rev ?: null]];
        });
        $port25
            ? $this->add('mail-25', __('Outgoing mail (port 25)'), self::OK, __('This server can reach other mail servers.'))
            : $this->add('mail-25', __('Outgoing mail (port 25)'), self::FAIL, __('Connections to port 25 of other mail servers are blocked: mail to other domains cannot leave.'),
                __('Many hosting providers block it on new servers: ask yours to unblock port 25, or relay through a smarthost.'));
        [$ip, $rev] = $ptr;
        if ($ip === null) {
            $this->add('mail-ptr', __('Reverse DNS'), self::WARN, __(':h does not resolve.', ['h' => $host]), __('Add an A record for :h pointing to this server.', ['h' => $host]));
        } elseif (strcasecmp((string) $rev, $host) !== 0) {
            $this->add('mail-ptr', __('Reverse DNS'), self::WARN, __(':ip points back to :r, not :h: other servers may reject or junk the mail.', ['ip' => $ip, 'r' => $rev ?? __('nothing'), 'h' => $host]),
                __('Set the reverse DNS (PTR) of :ip to :h in your hosting provider\'s control panel.', ['ip' => $ip, 'h' => $host]));
        } else {
            $this->add('mail-ptr', __('Reverse DNS'), self::OK, __(':ip points back to :h.', ['ip' => $ip, 'h' => $host]));
        }
    }

    private function updates(): void
    {
        $u = $this->call(fn ($a) => $a->updateStatus());
        if ($u === null) {
            $this->add('updates', __('Updates'), self::OFF, __('The agent does not install updates (--updates): rerun install.sh to update.'));
        } elseif (in_array($u['last']['state'] ?? '', ['failed', 'rolled-back'], true)) {
            $this->add('updates', __('Updates'), self::WARN, __('The update to :v did not work: :m', ['v' => $u['last']['to'], 'm' => $u['last']['message'] ?? '']), __('See :log, then try again under Updates.', ['log' => $u['log']]));
        } elseif ($u['available'] ?? false) {
            $this->add('updates', __('Updates'), self::WARN, __('Version :v is available (installed: :c).', ['v' => $u['latest']['version'], 'c' => $u['current']]), __('Install it under Updates.'));
        } elseif (! empty($u['check_error'])) {
            $this->add('updates', __('Updates'), self::WARN, __('Checking for updates failed: :e', ['e' => $u['check_error']]));
        } else {
            $this->add('updates', __('Updates'), self::OK, empty($u['checked_at']) ? __('Checked daily; not checked yet.') : __('Up to date (:v).', ['v' => $u['current']]));
        }
    }

    private function backups(): void
    {
        $d = $this->call(fn ($a) => $a->backupDestinations());
        if ($d === null) {
            $this->add('backups', __('Off-site backups'), self::OFF, __('Backups are not enabled on the agent.'));
        } elseif (! empty($d['s3'])) {
            $this->add('backups', __('Off-site backups'), self::OK, __('Backups can go to S3 (:b).', ['b' => $d['s3']['bucket'] ?? '']));
        } else {
            $this->add('backups', __('Off-site backups'), self::WARN, __('Backups are kept on this server only: a disk failure loses them with the sites.'),
                __('Add an S3 destination under Backups and schedule backups to it.'));
        }
    }
}
