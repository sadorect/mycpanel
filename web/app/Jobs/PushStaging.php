<?php

namespace App\Jobs;

use App\Audit\AuditLogger;
use App\Models\BackupRun;
use App\Models\SiteStaging;
use App\Models\User;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Throwable;

/**
 * Pushes a staging copy back to its live site: first a backup of the live
 * site (it appears with the site's other backups), then the agent copies
 * the chosen parts over it like a restore (the live config files stay the
 * live site's own; addresses go back to the live host). The agent runs one
 * backup, restore or copy at a time: while another runs, this waits.
 */
class PushStaging implements ShouldQueue
{
    use Queueable;

    public int $tries = 30;

    public int $maxExceptions = 1;

    public int $timeout = 21900;

    /**
     * @param  list<string>  $databases  the live databases to replace with their copies
     * @param  string  $liveHost  the host addresses go back to (the live site's preferred one)
     */
    public function __construct(public int $stagingId, public bool $files, public array $databases, public string $liveHost, public ?int $actorId = null)
    {
        $this->onConnection(config('mycpanel.backups.connection'))->onQueue('backups');
    }

    public function handle(AgentClient $agent): void
    {
        $st = SiteStaging::with('domain.owner')->find($this->stagingId);
        if (! $st || $st->status !== 'pushing' || ! $st->domain) {
            return;
        }
        $live = $st->domain;
        $pairs = collect($st->databases ?? [])->whereIn('live', $this->databases)->values();
        $push = $st->last_push ?? [];
        try {
            // 1. the way back, made once even when the copy has to wait its turn
            if (empty($push['pending_backup'])) {
                $existing = count($agent->backups($live->domain, 'local'));
                $keep = min(365, max((int) config('mycpanel.backups.default_keep'), $existing + 1));
                $run = BackupRun::create(['domain_id' => $live->id, 'user_id' => $this->actorId, 'kind' => 'backup', 'destination' => 'local']);
                $run->forceFill(['status' => 'running', 'started_at' => now()])->save();
                $res = $agent->backup($live->domain, 'local', $keep, $pairs->map(fn ($d) => ['engine' => $d['engine'], 'name' => $d['live']])->all());
                $mf = $res['manifest'] ?? [];
                $run->forceFill(['status' => 'done', 'finished_at' => now(), 'backup_id' => $res['id'] ?? null, 'size_bytes' => $mf['size_bytes'] ?? null,
                    'details' => ['warnings' => $res['warnings'] ?? [], 'pruned' => $res['pruned'] ?? [], 'location' => $res['location'] ?? null, 'before' => 'staging push']])->save();
                $push['pending_backup'] = $res['id'] ?? 'unknown';
                $st->forceFill(['last_push' => $push])->save();
            }

            // 2. the copy
            $res = $agent->copySite($st->host, $live->domain, $this->files,
                $pairs->map(fn ($d) => ['engine' => $d['engine'], 'from' => $d['staging'], 'to' => $d['live']])->all(),
                [['from' => $st->host, 'to' => $this->liveHost]], $this->files ? ($st->config_files ?? []) : []);
        } catch (AgentException $e) {
            if ($e->getCode() === 409) {
                if (isset($run) && $run->status === 'running') {
                    $run->delete(); // made again on the next try
                }
                $this->release(60); // another backup, restore or copy is running

                return;
            }
            if (isset($run) && $run->status === 'running') {
                $run->forceFill(['status' => 'failed', 'finished_at' => now(), 'error' => mb_substr($e->detail(), 0, 4000)])->save();
            }
            if (! $e->isPermanent()) {
                throw $e;
            }
            $this->fail($st, $e->detail());

            return;
        }

        $st->forceFill(['status' => 'ready', 'pushed_at' => now(), 'error' => null, 'last_push' => [
            'backup' => $push['pending_backup'], 'files' => $this->files, 'databases' => $this->databases,
            'host' => $this->liveHost, 'safety_copy' => $res['safety_copy'] ?? null, 'warnings' => $res['warnings'] ?? [],
        ]])->save();
        AuditLogger::record('staging.pushed', $st->owner, ['domain' => $live->domain, 'staging' => $st->host, 'files' => $this->files,
            'databases' => $this->databases, 'backup' => $push['pending_backup']], actor: $this->actor());
    }

    public function failed(Throwable $e): void
    {
        if ($st = SiteStaging::with('domain')->find($this->stagingId)) {
            $this->fail($st, $e instanceof AgentException ? $e->detail() : $e->getMessage());
        }
    }

    /** The agent undid its part, so the live site is as it was. */
    private function fail(SiteStaging $st, string $error): void
    {
        $push = $st->last_push ?? [];
        unset($push['pending_backup']);
        $st->forceFill(['status' => 'ready', 'last_push' => $push ?: null, 'error' => __('Push failed, the live site is unchanged: :e', ['e' => mb_substr($error, 0, 2000)])])->save();
        AuditLogger::record('staging.push_failed', $st->owner, ['domain' => $st->domain?->domain, 'staging' => $st->host, 'error' => mb_substr($error, 0, 255)], actor: $this->actor());
    }

    private function actor(): ?User
    {
        return $this->actorId ? User::find($this->actorId) : null;
    }
}
