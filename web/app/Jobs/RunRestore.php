<?php

namespace App\Jobs;

use App\Audit\AuditLogger;
use App\Models\BackupRun;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Throwable;

/**
 * Restores a site from a backup (details: files, databases). The agent
 * verifies checksums first and rolls a failed restore back; waiting for a
 * busy agent (409) is safe because nothing has started.
 */
class RunRestore implements ShouldQueue
{
    use Queueable;

    public int $tries = 40;

    public int $timeout = 21900;

    public int $maxExceptions = 1;

    public function __construct(public int $runId)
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
        $d = $run->details ?? [];
        $preview = (bool) ($d['dry_run'] ?? false);
        try {
            $res = $agent->restore($run->domain->domain, $run->backup_id, $run->destination, (bool) ($d['files'] ?? false), $d['databases'] ?? [], $preview, (bool) ($d['mail'] ?? false), (bool) ($d['dns'] ?? false));
        } catch (AgentException $e) {
            if ($e->getCode() === 409) {
                $run->forceFill(['status' => 'queued'])->save();
                $this->release(120);

                return;
            }
            $this->fail($e);

            return;
        }
        if ($preview) {
            // verification (download from S3, checksums, archive check) can take minutes, hence a job
            $run->forceFill(['status' => 'done', 'finished_at' => now(), 'details' => $d + ['plan' => [
                'steps' => $res['steps'] ?? [], 'warnings' => $res['warnings'] ?? [], 'archive' => $res['archive'] ?? null,
                'current_bytes' => $res['current_bytes'] ?? null, 'databases' => $res['databases'] ?? [], 'safety_copy' => $res['safety_copy'] ?? null,
                'mail_archive' => $res['mail_archive'] ?? null, 'zones' => $res['zones'] ?? [],
            ]]])->save();

            return;
        }
        $run->forceFill(['status' => 'done', 'finished_at' => now(),
            'details' => $d + ['safety_copy' => $res['safety_copy'] ?? null, 'warnings' => $res['warnings'] ?? []]])->save();
        AuditLogger::record('backup.restored', $run->domain->owner, [
            'domain' => $run->domain->domain, 'id' => $run->backup_id, 'destination' => $run->destination,
            'files' => (bool) ($d['files'] ?? false), 'databases' => array_map(fn ($x) => $x['engine'].':'.$x['name'], $d['databases'] ?? []),
            'mail' => (bool) ($d['mail'] ?? false), 'dns' => (bool) ($d['dns'] ?? false),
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
        if ($run->details['dry_run'] ?? false) {
            return; // a refused preview changed nothing
        }
        AuditLogger::record('backup.restore_failed', $run->domain?->owner, [
            'domain' => $run->domain?->domain, 'id' => $run->backup_id, 'error' => mb_substr($error, 0, 255),
        ], actor: $run->user);
    }
}
