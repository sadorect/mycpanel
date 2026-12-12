<?php

use App\Http\Controllers\Api\V1\AccountController;
use App\Http\Controllers\Api\V1\BackupController;
use App\Http\Controllers\Api\V1\DeployController;
use App\Http\Controllers\Api\V1\MailboxController;
use App\Http\Controllers\Api\V1\StatusController;
use App\Http\Controllers\Api\V1\WordPressController;
use App\Http\Controllers\Hooks\DeployWebhookController;
use Illuminate\Support\Facades\Route;

// REST API v1: personal access tokens (Settings > API tokens), the
// token owner's own sites only. "read" tokens may only read; "write"
// tokens may also change things.
Route::prefix('v1')->middleware(['auth:sanctum', 'api.active', 'throttle:api'])->name('api.')->group(function () {
    Route::middleware('abilities:read')->group(function () {
        Route::get('me', [AccountController::class, 'me'])->name('me');
        Route::get('sites', [AccountController::class, 'sites'])->name('sites');
        Route::get('sites/{domain}', [AccountController::class, 'show'])->name('site');
        Route::get('sites/{domain}/stats', [AccountController::class, 'stats'])->name('stats');
        Route::get('sites/{domain}/logs', [AccountController::class, 'logs'])->name('logs');
        Route::get('sites/{domain}/mailboxes', [MailboxController::class, 'index'])->name('mailboxes');
        Route::get('databases', [AccountController::class, 'databases'])->name('databases');
        Route::get('sites/{domain}/deployments', [DeployController::class, 'index'])->name('deployments');
        Route::get('alerts', [StatusController::class, 'alerts'])->name('alerts');
        Route::get('sites/{domain}/status', [StatusController::class, 'status'])->name('status');
        Route::get('sites/{domain}/errors', [StatusController::class, 'errors'])->name('errors');
        Route::get('sites/{domain}/backups', [BackupController::class, 'index'])->name('backups');
        Route::get('wordpress/{id}', [WordPressController::class, 'show'])->whereNumber('id')->name('wordpress.show');
    });
    Route::middleware('abilities:write')->group(function () {
        Route::post('sites/{domain}/mailboxes', [MailboxController::class, 'store'])->name('mailboxes.store');
        Route::delete('sites/{domain}/mailboxes/{local}', [MailboxController::class, 'destroy'])->name('mailboxes.destroy');
        Route::post('sites/{domain}/deploy', [DeployController::class, 'store'])->name('deploy');
        Route::post('sites/{domain}/backups', [BackupController::class, 'store'])->name('backups.store');
        Route::post('sites/{domain}/wordpress', [WordPressController::class, 'store'])->name('wordpress.store');
    });
});

// Push webhooks from Git hosts: signed with the site's secret, no login.
Route::post('hooks/deploy/{hookId}', DeployWebhookController::class)
    ->where('hookId', '[A-Za-z0-9]{32}')->middleware('throttle:30,1')->name('deploy.webhook');
