<?php

namespace App\Console\Commands;

use App\Enums\DomainStatus;
use App\Jobs\RunRestoreTest;
use App\Models\BackupRun;
use App\Models\Domain;
use App\Models\PanelSetting;
use App\Models\RestoreTest;
use Illuminate\Console\Command;

/**
 * Queues a restore test of each site's newest backup once every
 * restore_test.days days (admin → Backup settings; 0 turns them off), at
 * the destination its last backup went to.
 */
class RunRestoreTests extends Command
{
    protected $signature = 'mycpanel:test-restores';

    protected $description = 'Queue due restore tests of the newest backups';

    public const DEFAULT_DAYS = 7;

    public static function days(): int
    {
        return (int) PanelSetting::get('restore_test.days', self::DEFAULT_DAYS);
    }

    public function handle(): int
    {
        $days = self::days();
        if ($days <= 0) {
            return self::SUCCESS;
        }
        $queued = 0;
        foreach (Domain::where('status', DomainStatus::Active)->get(['id', 'domain']) as $d) {
            $last = RestoreTest::where('domain_id', $d->id)->latest('id')->first();
            if ($last && ($last->isActive() || $last->created_at->gt(now()->subDays($days)->addHour()))) {
                continue;
            }
            $backup = BackupRun::where('domain_id', $d->id)->where('kind', 'backup')->where('status', 'done')->latest('id')->first();
            if (! $backup) {
                continue; // never backed up: nothing to test
            }
            $test = RestoreTest::create(['domain_id' => $d->id, 'destination' => $backup->destination]);
            RunRestoreTest::dispatch($test->id);
            $queued++;
        }
        $this->info("queued $queued restore test(s)");

        return self::SUCCESS;
    }
}
