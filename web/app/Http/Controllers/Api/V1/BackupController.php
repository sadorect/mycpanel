<?php

namespace App\Http\Controllers\Api\V1;

use App\Audit\AuditLogger;
use App\Jobs\RunBackup;
use App\Models\BackupRun;
use App\Models\RestoreTest;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\Request;

class BackupController extends ApiController
{
    /** The site's backups at a destination, its recent backup runs and its latest restore test. */
    public function index(Request $request, AgentClient $agent, string $domain): JsonResponse
    {
        $site = $this->site($request, $domain);
        $v = $request->validate(['destination' => ['nullable', 'in:local,s3']]);
        $dest = $v['destination'] ?? 'local';
        try {
            $backups = $agent->backups($site->domain, $dest);
        } catch (AgentException $e) {
            return $this->agentError($e);
        }
        $test = RestoreTest::where('domain_id', $site->id)->latest('id')->first();

        return response()->json([
            'destination' => $dest,
            'backups' => $backups,
            'runs' => BackupRun::where('domain_id', $site->id)->latest('id')->limit(10)->get()->map(fn (BackupRun $r) => self::runJson($r))->all(),
            'restore_test' => $test ? ['status' => $test->status, 'destination' => $test->destination, 'backup_id' => $test->backup_id,
                'checks' => $test->checks ?? [], 'error' => $test->error, 'created_at' => $test->created_at?->toIso8601String(),
                'finished_at' => $test->finished_at?->toIso8601String()] : null,
        ]);
    }

    /** Queues a backup now; poll GET .../backups for its run. */
    public function store(Request $request, string $domain): JsonResponse
    {
        $site = $this->site($request, $domain);
        $v = $request->validate([
            'destination' => ['nullable', 'in:local,s3'],
            'keep' => ['nullable', 'integer', 'min:1', 'max:'.(int) config('mycpanel.backups.max_keep')],
            'databases' => ['nullable', 'boolean'],
        ]);
        if (BackupRun::where('domain_id', $site->id)->where('kind', 'backup')->whereIn('status', ['queued', 'running'])->exists()) {
            return response()->json(['message' => __('A backup of this site is already queued.')], 409);
        }
        $dest = $v['destination'] ?? 'local';
        $keep = (int) ($v['keep'] ?? config('mycpanel.backups.default_keep'));
        $dbs = (bool) ($v['databases'] ?? true);
        $run = BackupRun::create(['domain_id' => $site->id, 'user_id' => $request->user()->id, 'kind' => 'backup', 'destination' => $dest]);
        AuditLogger::record('backup.requested', $site->owner, ['domain' => $site->domain, 'destination' => $dest, 'databases' => $dbs, 'keep' => $keep]);
        RunBackup::dispatch($run->id, $keep, $dbs);

        return response()->json(self::runJson($run->fresh()), 202);
    }

    public static function runJson(BackupRun $r): array
    {
        return ['id' => $r->id, 'kind' => $r->kind, 'status' => $r->status, 'destination' => $r->destination, 'backup_id' => $r->backup_id,
            'size_bytes' => $r->size_bytes, 'error' => $r->error, 'scheduled' => $r->schedule_id !== null,
            'created_at' => $r->created_at?->toIso8601String()];
    }
}
