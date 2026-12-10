<?php

namespace App\Http\Controllers;

use App\Audit\AuditLogger;
use App\Models\Domain;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use App\Support\HostingAccounts;
use Illuminate\Http\Request;
use Illuminate\Support\Facades\Auth;
use Symfony\Component\HttpFoundation\HeaderUtils;
use Symfony\Component\HttpFoundation\StreamedResponse;

/** Streams a file of a hosting account from the agent (any size). */
class FileDownloadController extends Controller
{
    public function __invoke(Request $request, AgentClient $agent): StreamedResponse
    {
        $account = (string) $request->query('account');
        $path = (string) $request->query('path');
        abort_unless(HostingAccounts::allows(Auth::user(), $account), 403);
        abort_unless(str_starts_with($path, '/') && strlen($path) <= 4096, 404);

        try {
            $entry = $agent->statFile($account, $path);
        } catch (AgentException $e) {
            report($e);
            abort($e->isPermanent() ? 404 : 502);
        }
        abort_unless(($entry['type'] ?? '') === 'file', 404);

        if (Auth::user()->isAdmin() && ! Domain::where('system_user', $account)->where('owner_id', Auth::id())->exists()) {
            AuditLogger::record('files.downloaded', Domain::where('system_user', $account)->first()?->owner, ['user' => $account, 'path' => $path]);
        }
        $name = basename($path);
        $fallback = preg_replace('/[^A-Za-z0-9._-]/', '_', $name) ?: 'download';

        return response()->stream(function () use ($agent, $account, $path) {
            if (! $agent->streamFile($account, $path, function (string $chunk) {
                echo $chunk;
                flush();
            })) {
                report(new \RuntimeException("file download {$account}:{$path} broke off"));
            }
        }, 200, [
            'Content-Type' => 'application/octet-stream',
            'Content-Length' => (string) $entry['size'],
            'Content-Disposition' => HeaderUtils::makeDisposition('attachment', $name, $fallback),
            'X-Content-Type-Options' => 'nosniff',
            'Cache-Control' => 'no-store',
        ]);
    }
}
