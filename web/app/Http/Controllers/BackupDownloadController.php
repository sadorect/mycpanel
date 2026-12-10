<?php

namespace App\Http\Controllers;

use App\Audit\AuditLogger;
use App\Models\Domain;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Http\Request;
use Illuminate\Support\Facades\Auth;
use Symfony\Component\HttpFoundation\StreamedResponse;

/**
 * Streams one file of a backup (the site's files or a database dump) from
 * the agent to the browser: never buffered in memory or on disk, so size
 * does not matter. Admins, or the site's owner.
 */
class BackupDownloadController extends Controller
{
    public function __invoke(Request $request, AgentClient $agent, Domain $domain, string $backupId): StreamedResponse
    {
        $user = Auth::user();
        abort_unless($user->isAdmin() || $domain->owner_id === $user->id, 403);
        $destination = (string) $request->query('destination', 'local');
        $file = (string) $request->query('file');
        abort_unless(in_array($destination, ['local', 's3'], true), 404);
        abort_unless(preg_match('/^\d{8}-\d{6}(-\d{1,2})?$/', $backupId) === 1, 404);
        abort_unless(preg_match('/^(files\.tar\.gz|db-(mysql|postgresql)-[a-z0-9_]{1,64}\.(sql\.gz|dump))$/', $file) === 1, 404);

        try {
            $backup = collect($agent->backups($domain->domain, $destination))->firstWhere('id', $backupId);
        } catch (AgentException $e) {
            report($e);
            abort($e->isPermanent() ? 404 : 502);
        }
        $items = $backup ? array_merge(isset($backup['files']) ? [$backup['files']] : [], $backup['databases'] ?? []) : [];
        $item = collect($items)->firstWhere('file', $file);
        abort_unless($item !== null, 404);

        AuditLogger::record('backup.downloaded', $domain->owner, ['domain' => $domain->domain, 'id' => $backupId, 'file' => $file, 'destination' => $destination]);

        return response()->stream(function () use ($agent, $domain, $backupId, $destination, $file) {
            $ok = $agent->streamBackupFile($domain->domain, $backupId, $destination, $file, function (string $chunk) {
                echo $chunk;
                flush();
            });
            if (! $ok) {
                report(new \RuntimeException("backup download of {$domain->domain} {$backupId}/{$file} broke off"));
            }
        }, 200, [
            'Content-Type' => 'application/octet-stream',
            'Content-Length' => (string) $item['size'],
            'Content-Disposition' => 'attachment; filename="'.$domain->domain.'-'.$backupId.'-'.$file.'"',
            'X-Content-Type-Options' => 'nosniff',
            'Cache-Control' => 'no-store',
        ]);
    }
}
