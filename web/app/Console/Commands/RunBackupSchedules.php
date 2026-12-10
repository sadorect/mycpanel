<?php

namespace App\Console\Commands;

use App\Enums\DomainStatus;
use App\Jobs\RunBackup;
use App\Models\BackupRun;
use App\Models\BackupSchedule;
use App\Models\Domain;
use Illuminate\Console\Command;

/** Queues the backups of every schedule that is due (run by the scheduler). */
class RunBackupSchedules extends Command
{
    protected $signature = 'mycpanel:run-backup-schedules';

    protected $description = 'Queue scheduled site backups that are due';

    public function handle(): int
    {
        $now = now();
        foreach (BackupSchedule::where('enabled', true)->get() as $schedule) {
            if (! $schedule->isDue($now)) {
                continue;
            }
            $sites = $schedule->domain_id
                ? Domain::whereKey($schedule->domain_id)->where('status', DomainStatus::Active)->get()
                : Domain::where('status', DomainStatus::Active)->get();
            foreach ($sites as $site) {
                // a site whose previous backup is still waiting is not queued twice
                if (BackupRun::where('domain_id', $site->id)->where('kind', 'backup')->whereIn('status', ['queued', 'running'])->exists()) {
                    continue;
                }
                $run = BackupRun::create(['domain_id' => $site->id, 'schedule_id' => $schedule->id, 'kind' => 'backup', 'destination' => $schedule->destination]);
                RunBackup::dispatch($run->id, $schedule->keep, $schedule->include_databases);
            }
            $schedule->forceFill(['last_run_at' => $now])->save();
            $this->info($schedule->describe().': '.$sites->count().' site(s)');
        }

        return self::SUCCESS;
    }
}
