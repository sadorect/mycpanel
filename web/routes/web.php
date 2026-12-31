<?php

use App\Http\Controllers\BackupDownloadController;
use App\Http\Controllers\DashboardController;
use App\Http\Controllers\FileDownloadController;
use App\Http\Controllers\LogDownloadController;
use App\Http\Controllers\UsernameAvailabilityController;
use App\Http\Middleware\EnsureSignupsOpen;
use Illuminate\Support\Facades\Route;

// No public landing page: the panel starts at the login (or the dashboard).
Route::get('/', fn () => redirect()->route(auth()->check() ? 'dashboard' : 'login'))->name('home');

Route::get('auth/username-available', UsernameAvailabilityController::class)
    ->middleware([EnsureSignupsOpen::class, 'guest', 'throttle:30,1'])
    ->name('username.available');

Route::middleware(['auth', 'verified'])->group(function () {
    Route::get('dashboard', DashboardController::class)->name('dashboard');
    Route::livewire('sites', 'pages::sites')->name('sites');
    // admins, or the database's / account's owner (checked in the pages)
    Route::livewire('databases/{database}/access', 'pages::database-access')->name('databases.access');
    Route::livewire('databases/{database}', 'pages::database-console')->name('databases.console');
    Route::livewire('docs/{page?}', 'pages::docs')->where('page', '[a-z-]+')->name('docs');
    Route::livewire('cron', 'pages::cron')->name('cron');
    Route::livewire('apps', 'pages::apps')->name('apps');
    Route::livewire('deploy', 'pages::deploy')->name('deploy');
    Route::livewire('staging', 'pages::staging')->name('staging');
    Route::livewire('site-rules', 'pages::site-rules')->name('site-rules');
    Route::livewire('site-logs', 'pages::site-logs')->name('site-logs');
    Route::livewire('wordpress', 'pages::wordpress')->name('wordpress');
    Route::livewire('files', 'pages::files')->name('files');
    Route::get('files/download', FileDownloadController::class)->name('files.download');
    Route::livewire('backups', 'pages::backups')->name('backups');
    Route::livewire('mail', 'pages::mail')->name('mail');
    Route::livewire('dns', 'pages::dns')->name('dns');
    Route::get('backups/{domain}/{backupId}/download', BackupDownloadController::class)->name('backups.download');

    Route::middleware('admin')->group(function () {
        Route::livewire('admin/users', 'pages::admin.users')->name('admin.users');
        Route::livewire('admin/monitoring', 'pages::admin.monitoring')->name('admin.monitoring');
        Route::livewire('admin/alerts', 'pages::admin.alerts')->name('admin.alerts');
        Route::livewire('admin/ai', 'pages::admin.ai')->name('admin.ai');
        Route::livewire('admin/setup', 'pages::admin.setup')->name('admin.setup');
        Route::livewire('admin/updates', 'pages::admin.updates')->name('admin.updates');
        Route::livewire('admin/firewall', 'pages::admin.firewall')->name('admin.firewall');
        Route::livewire('admin/logs', 'pages::admin.logs')->name('admin.logs');
        Route::get('admin/logs/{unit}/download', LogDownloadController::class)->name('admin.logs.download');
        Route::livewire('admin/audit', 'pages::admin.audit')->name('admin.audit');
        Route::livewire('admin/domains', 'pages::admin.domains')->name('admin.domains');
        Route::livewire('admin/databases', 'pages::admin.databases')->name('admin.databases');
        Route::livewire('admin/sftp', 'pages::admin.sftp')->name('admin.sftp');
        Route::livewire('admin/limits', 'pages::admin.limits')->name('admin.limits');
        Route::livewire('admin/plans', 'pages::admin.plans')->name('admin.plans');
        Route::livewire('admin/backups', 'pages::admin.backups')->name('admin.backups');
        Route::livewire('admin/import', 'pages::admin.import')->name('admin.import');
        Route::livewire('admin/mail-dns', 'pages::admin.mail-dns')->name('admin.mail-dns');
    });
});

require __DIR__.'/settings.php';

// A URL that matches no route still goes through the web middleware (session), so the 404 page knows who is signed in.
Route::fallback(fn () => abort(404));
