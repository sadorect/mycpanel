<?php

namespace App\Http\Controllers\Api\V1;

use App\Models\Alert;
use App\Models\BackupRun;
use App\Models\Deployment;
use App\Models\RestoreTest;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\Request;

/** Read-only overviews for scripts and AI assistants (step 31). */
class StatusController extends ApiController
{
    /** The account's open alerts (problems with its own sites). */
    public function alerts(Request $request): JsonResponse
    {
        return response()->json(['alerts' => Alert::open()->where('owner_id', $request->user()->id)->orderByDesc('last_seen_at')->limit(100)->get()
            ->map(fn (Alert $a) => self::alertJson($a))->all()]);
    }

    /** One site at a glance: its settings, open alerts, newest deploy, backup and restore test. */
    public function status(Request $request, string $domain): JsonResponse
    {
        $site = $this->site($request, $domain);
        $alerts = Alert::open()->where('owner_id', $request->user()->id)->where('key', 'like', '%:'.$site->domain)->get()
            ->filter(fn (Alert $a) => str_ends_with($a->key, ':'.$site->domain))->values();
        $deploy = Deployment::where('domain_id', $site->id)->latest('id')->first();
        $backup = BackupRun::where('domain_id', $site->id)->where('kind', 'backup')->latest('id')->first();
        $test = RestoreTest::where('domain_id', $site->id)->latest('id')->first();

        return response()->json(self::siteJson($site) + [
            'git_deploys' => $site->deploy()->exists(),
            'alerts' => $alerts->map(fn (Alert $a) => self::alertJson($a))->all(),
            'last_deployment' => $deploy ? DeployController::json($deploy) : null,
            'last_backup' => $backup ? BackupController::runJson($backup) : null,
            'last_restore_test' => $test ? ['status' => $test->status, 'backup_id' => $test->backup_id, 'finished_at' => $test->finished_at?->toIso8601String()] : null,
        ]);
    }

    /** The newest lines of the site's web server and PHP error logs. */
    public function errors(Request $request, AgentClient $agent, string $domain): JsonResponse
    {
        $site = $this->site($request, $domain);
        $v = $request->validate(['lines' => ['integer', 'min:1', 'max:500']]);
        $lines = (int) ($v['lines'] ?? 50);
        $out = [];
        foreach (['error', 'php-error'] as $file) {
            try {
                $log = $agent->siteLog($site->domain, $file, $lines);
                $out[$file] = ['lines' => $log['lines'] ?? [], 'size' => $log['size'] ?? 0];
            } catch (AgentException $e) {
                if (! $e->isPermanent() && ! in_array($e->getCode(), [404, 422], true)) {
                    return $this->agentError($e);
                }
                $out[$file] = ['lines' => [], 'error' => $e->detail()];
            }
        }

        return response()->json(['domain' => $site->domain, 'logs' => $out]);
    }

    private static function alertJson(Alert $a): array
    {
        return ['key' => $a->key, 'kind' => $a->kind, 'severity' => $a->severity, 'title' => $a->title, 'message' => $a->message,
            'first_seen_at' => $a->first_seen_at?->toIso8601String(), 'last_seen_at' => $a->last_seen_at?->toIso8601String()];
    }
}
