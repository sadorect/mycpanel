<?php

use App\Jobs\Heartbeat;
use App\Models\Alert;
use App\Models\AuditLog;
use App\Models\ErrorExplanation;
use Illuminate\Foundation\Inspiring;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\Schedule;

Artisan::command('inspire', function () {
    $this->comment(Inspiring::quote());
})->purpose('Display an inspiring quote');

// Remove audit entries older than mycpanel.audit.retention_days, resolved alerts after mycpanel.alerts.retention_days.
Schedule::command('model:prune', ['--model' => [AuditLog::class, Alert::class, ErrorExplanation::class]])->daily();

// Certificate expiry / renewal errors from the agent (it renews by itself).
Schedule::command('mycpanel:sync-certificates')->hourly();

// Server problems (agent, disks, services, account disk limits) become alerts.
Schedule::command('mycpanel:check-health')->everyFiveMinutes()->withoutOverlapping();

// Signs of life of the scheduler and the queue workers (the setup page shows them).
Schedule::call(function () {
    Cache::put('heartbeat.scheduler', now()->timestamp, 86400);
    Heartbeat::dispatch('default');
    Heartbeat::dispatch('long')->onConnection('long')->onQueue('long');
    Heartbeat::dispatch('backups')->onConnection('backups')->onQueue('backups');
})->everyMinute()->name('heartbeat');

// Scheduled site backups (admin → Backups).
Schedule::command('mycpanel:run-backup-schedules')->everyFiveMinutes()->withoutOverlapping();

// The outside heartbeat (admin → Alerts): pinged every minute, so a server that is down is noticed elsewhere.
Schedule::command('mycpanel:heartbeat')->everyMinute()->runInBackground()->withoutOverlapping(2);

// Restore tests of the newest backups (admin → Backup settings: every N days).
Schedule::command('mycpanel:test-restores')->dailyAt('04:30')->withoutOverlapping();
