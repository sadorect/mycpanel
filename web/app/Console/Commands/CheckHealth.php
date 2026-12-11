<?php

namespace App\Console\Commands;

use App\Models\Alert;
use App\Models\Domain;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use App\Services\Alerts\Alerts;
use Illuminate\Console\Command;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Number;

/**
 * Looks for problems nobody may be watching: the agent not answering,
 * filesystems filling up, services that failed or stopped although they
 * are enabled, accounts at their disk limit. Opens an alert for each and
 * resolves the alerts whose problem is gone. Certificate and backup
 * failures are raised where they are detected (CertificateSync, RunBackup).
 */
class CheckHealth extends Command
{
    protected $signature = 'mycpanel:check-health';

    protected $description = 'Check the server and raise or resolve alerts';

    public function handle(AgentClient $agent, Alerts $alerts): int
    {
        try {
            $agent->health();
            $info = $agent->systemInfo();
        } catch (AgentException $e) {
            // one miss can be a restart: alert on the second in a row
            $misses = Cache::increment('alerts.agent_misses');
            if ($misses >= 2) {
                $alerts->raise('agent', 'agent', Alert::CRITICAL, __('The host agent is not answering'),
                    __('The panel cannot reach mycpanel-agent (:e). Site changes, backups and renewals wait until it is back: check "systemctl status mycpanel-agent".', ['e' => $e->getMessage()]));
            }
            $this->error('Agent unreachable: '.$e->getMessage());

            return self::FAILURE;
        }
        Cache::forget('alerts.agent_misses');
        $alerts->resolve('agent');

        $this->disks($info['disks'] ?? [], $alerts);
        $this->services($agent, $alerts);
        $this->accounts($agent, $alerts);
        $this->apps($agent, $alerts);
        $this->info('Health checked.');

        return self::SUCCESS;
    }

    private function disks(array $disks, Alerts $alerts): void
    {
        $warn = (int) config('mycpanel.alerts.disk_warn_percent', 90);
        $crit = (int) config('mycpanel.alerts.disk_critical_percent', 95);
        $seen = [];
        foreach ($disks as $d) {
            $total = (int) ($d['total_bytes'] ?? 0);
            if ($total <= 0) {
                continue;
            }
            $used = (int) round(100 - ($d['free_bytes'] ?? 0) / $total * 100);
            if ($used < $warn) {
                continue;
            }
            $key = 'disk:'.$d['mount'];
            $seen[] = $key;
            $alerts->raise($key, 'disk', $used >= $crit ? Alert::CRITICAL : Alert::WARNING,
                __('The filesystem holding :m is :p% full', ['m' => $d['mount'], 'p' => $used]),
                __(':free free of :total. When it fills up, sites, mail and databases stop writing and backups fail. Remove old backups or logs, or add space.',
                    ['free' => Number::fileSize($d['free_bytes'] ?? 0), 'total' => Number::fileSize($total)]));
        }
        $alerts->resolveOthers('disk:', $seen);
    }

    private function services(AgentClient $agent, Alerts $alerts): void
    {
        try {
            $services = $agent->serviceDetails();
        } catch (AgentException $e) {
            report($e);

            return;
        }
        $seen = [];
        foreach ($services as $s) {
            if (! ($s['exists'] ?? true)) {
                continue;
            }
            $failed = ($s['active'] ?? '') === 'failed';
            $stopped = ($s['active'] ?? '') === 'inactive' && ($s['enabled'] ?? '') === 'enabled';
            if (! $failed && ! $stopped) {
                continue;
            }
            $key = 'service:'.$s['name'];
            $seen[] = $key;
            $alerts->raise($key, 'service', ($s['policy']['critical'] ?? false) ? Alert::CRITICAL : Alert::WARNING,
                $failed ? __('The service :n has failed', ['n' => $s['name']]) : __('The service :n is stopped', ['n' => $s['name']]),
                __(':n should be running (it is enabled at boot) but is :state. See its log under Logs, then start it under Monitoring.', ['n' => $s['name'], 'state' => $s['active'].(! empty($s['sub']) ? ' ('.$s['sub'].')' : '')]));
        }
        $alerts->resolveOthers('service:', $seen);
    }

    private function accounts(AgentClient $agent, Alerts $alerts): void
    {
        try {
            $rep = $agent->limits();
        } catch (AgentException $e) {
            if ($e->getCode() !== 503) { // 503: limits are off on this agent
                report($e);
            }

            return;
        }
        $warn = (int) config('mycpanel.alerts.quota_warn_percent', 90);
        $seen = [];
        foreach ($rep['accounts'] ?? [] as $a) {
            $limitMb = (int) ($a['limits']['disk_mb'] ?? 0);
            if ($limitMb <= 0) {
                continue;
            }
            $usedB = (int) ($a['usage']['disk_bytes'] ?? 0);
            $pct = (int) floor($usedB / ($limitMb * 1024 * 1024) * 100);
            if ($pct < $warn) {
                continue;
            }
            $key = 'quota:'.$a['user'];
            $seen[] = $key;
            $owner = Domain::where('system_user', $a['user'])->with('owner')->first()?->owner;
            $alerts->raise($key, 'quota', $pct >= 100 ? Alert::CRITICAL : Alert::WARNING,
                __('The account :u uses :p% of its disk space', ['u' => $a['user'], 'p' => $pct]),
                __(':used of :limit. At the limit, its sites, mail and uploads can no longer write. Delete files or old mail, or ask for a higher limit.',
                    ['used' => Number::fileSize($usedB), 'limit' => Number::fileSize($limitMb * 1024 * 1024)]), $owner);
        }
        $alerts->resolveOthers('quota:', $seen);
    }

    /** Apps that should run but have crashed for good or keep restarting. */
    private function apps(AgentClient $agent, Alerts $alerts): void
    {
        try {
            $apps = $agent->apps();
        } catch (AgentException $e) {
            if ($e->getCode() !== 503) { // 503: apps are off on this agent
                report($e);
            }

            return;
        }
        $seen = [];
        foreach ($apps as $a) {
            $st = $a['status'] ?? null;
            if (! ($a['enabled'] ?? false) || $st === null) {
                continue;
            }
            $failed = $st['state'] === 'failed';
            $looping = $st['sub_state'] === 'auto-restart' || ($st['restarts'] ?? 0) >= 5;
            if (! $failed && ! $looping) {
                continue;
            }
            $key = 'app:'.$a['domain'].':'.$a['name'];
            $seen[] = $key;
            $owner = Domain::where('domain', $a['domain'])->with('owner')->first()?->owner;
            $alerts->raise($key, 'app', $failed ? Alert::CRITICAL : Alert::WARNING,
                $failed ? __('The app :n of :d has stopped', ['n' => $a['name'], 'd' => $a['domain']])
                    : __('The app :n of :d keeps restarting', ['n' => $a['name'], 'd' => $a['domain']]),
                $failed ? __('It crashed too often and systemd gave up. See its output on the Apps page, fix the cause, then start it again.')
                    : __('It has restarted :r times since it was started. See its output on the Apps page.', ['r' => $st['restarts'] ?? 0]),
                $owner);
        }
        $alerts->resolveOthers('app:', $seen);
    }
}
