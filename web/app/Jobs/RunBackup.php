<?php

namespace App\Jobs;

use App\Audit\AuditLogger;
use App\Models\Alert;
use App\Models\BackupRun;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use App\Services\Alerts\Alerts;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Throwable;

/**
 * Makes one site backup. The agent does one backup or restore at a time:
 * while another runs (409) the job waits its turn; an unreachable agent is
 * retried; anything else fails the run with the agent's explanation.
 */
class RunBackup implements ShouldQueue
{
    use Queueable;

    public int $tries = 40;

    public int $timeout = 21900;

    public int $maxExceptions = 3;

    public function __construct(public int $runId, public int $keep, public bool $includeDatabases = true)
    {
        $this->onConnection(config('mycpanel.backups.connection'))->onQueue('backups');
    }

    public function handle(AgentClient $agent): void
    {
        $run = BackupRun::with('domain')->find($this->runId);
        if (! $run || ! $run->isActive() || ! $run->domain) {
            return;
        }
        $run->forceFill(['status' => 'running', 'started_at' => now()])->save();
        try {
            $res = $agent->backup($run->domain->domain, $run->destination, $this->keep, $this->includeDatabases ? null : []);
        } catch (AgentException $e) {
            if ($e->getCode() === 409) {
                $run->forceFill(['status' => 'queued'])->save();
                $this->release(120);

                return;
            }
            if ($e->getCode() === 0 || $e->getCode() === 503) {
                $run->forceFill(['status' => 'queued'])->save();
                throw $e; // agent unreachable: retried
            }
            $this->fail($e);

            return;
        }
        $mf = $res['manifest'] ?? [];
        $run->forceFill([
            'status' => 'done', 'finished_at' => now(), 'backup_id' => $res['id'] ?? null, 'size_bytes' => $mf['size_bytes'] ?? null,
            'details' => ['warnings' => $res['warnings'] ?? [], 'pruned' => $res['pruned'] ?? [], 'location' => $res['location'] ?? null,
                'databases' => array_map(fn ($d) => $d['engine'].':'.$d['name'], $mf['databases'] ?? [])],
        ])->save();
        app(Alerts::class)->resolve('backup:'.$run->domain->domain);
        AuditLogger::record('backup.completed', $run->domain->owner, [
            'domain' => $run->domain->domain, 'destination' => $run->destination, 'id' => $res['id'] ?? null,
            'size' => $mf['size_bytes'] ?? null, 'warnings' => count($res['warnings'] ?? []), 'scheduled' => $run->schedule_id !== null,
        ], actor: $run->user);
    }

    public function failed(Throwable $e): void
    {
        $run = BackupRun::with('domain')->find($this->runId);
        if (! $run) {
            return;
        }
        $error = $e instanceof AgentException ? $e->detail() : $e->getMessage();
        $run->forceFill(['status' => 'failed', 'finished_at' => now(), 'error' => mb_substr($error, 0, 4000)])->save();
        if ($run->domain) {
            app(Alerts::class)->raise('backup:'.$run->domain->domain, 'backup', Alert::WARNING,
                __('The backup of :d failed', ['d' => $run->domain->domain]),
                __(':how backup to :dest failed: :e', ['how' => $run->schedule_id ? __('The scheduled') : __('A'), 'dest' => $run->destination, 'e' => mb_substr($error, 0, 500)]),
                $run->domain->owner);
        }
        AuditLogger::record('backup.failed', $run->domain?->owner, [
            'domain' => $run->domain?->domain, 'destination' => $run->destination, 'error' => mb_substr($error, 0, 255),
        ], actor: $run->user);
    }
}
