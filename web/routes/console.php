<?php

use App\Models\Alert;
use App\Models\AuditLog;
use Illuminate\Foundation\Inspiring;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\Schedule;

Artisan::command('inspire', function () {
    $this->comment(Inspiring::quote());
})->purpose('Display an inspiring quote');

// Remove audit entries older than mycpanel.audit.retention_days, resolved alerts after mycpanel.alerts.retention_days.
Schedule::command('model:prune', ['--model' => [AuditLog::class, Alert::class]])->daily();

// Certificate expiry / renewal errors from the agent (it renews by itself).
Schedule::command('mycpanel:sync-certificates')->hourly();

// Server problems (agent, disks, services, account disk limits) become alerts.
Schedule::command('mycpanel:check-health')->everyFiveMinutes()->withoutOverlapping();

// Scheduled site backups (admin → Backups).
Schedule::command('mycpanel:run-backup-schedules')->everyFiveMinutes()->withoutOverlapping();
