<?php

namespace App\Http\Controllers;

use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Http\Request;
use Symfony\Component\HttpFoundation\StreamedResponse;

class LogDownloadController extends Controller
{
    public function __invoke(Request $request, AgentClient $agent, string $unit): StreamedResponse
    {
        // The agent enforces its own allowlist; this pattern also keeps the filename header safe.
        abort_unless(preg_match('/^[a-z0-9][a-z0-9@._-]{0,63}$/i', $unit) === 1, 404);

        $priority = $request->query('priority');
        abort_unless($priority === null || $priority === '' || preg_match('/^[0-7]$/', (string) $priority) === 1, 422);

        try {
            $lines = $agent->serviceLogs($unit, 500, $priority === null || $priority === '' ? null : (int) $priority);
        } catch (AgentException $e) {
            report($e);
            abort($e->getCode() === 403 ? 404 : 502);
        }

        $name = $unit.'-'.now()->format('Ymd-His').'.log';

        return response()->streamDownload(function () use ($lines) {
            echo implode("\n", $lines)."\n";
        }, $name, ['Content-Type' => 'text/plain; charset=UTF-8', 'X-Content-Type-Options' => 'nosniff']);
    }
}
