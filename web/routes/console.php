<?php

use Illuminate\Foundation\Inspiring;
use Illuminate\Support\Facades\Artisan;

Artisan::command('inspire', function () {
    $this->comment(Inspiring::quote());
})->purpose('Display an inspiring quote');

// Remove audit entries older than mycpanel.audit.retention_days.
\Illuminate\Support\Facades\Schedule::command('model:prune', ['--model' => [\App\Models\AuditLog::class]])->daily();

// Certificate expiry / renewal errors from the agent (it renews by itself).
\Illuminate\Support\Facades\Schedule::command('mycpanel:sync-certificates')->hourly();

// Scheduled site backups (admin → Backups).
\Illuminate\Support\Facades\Schedule::command('mycpanel:run-backup-schedules')->everyFiveMinutes()->withoutOverlapping();
