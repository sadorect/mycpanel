<?php

namespace App\Jobs;

use App\Audit\AuditLogger;
use App\Models\Domain;
use App\Models\User;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Illuminate\Support\Facades\Cache;

/**
 * File operations that can take long (extract, compress, copy, delete of
 * big trees) run here, not in the web request; the file manager polls the
 * outcome under the cache key for $token.
 */
class RunFileOperation implements ShouldQueue
{
    use Queueable;

    public int $tries = 1;

    public int $timeout = 7500; // the agent bounds one operation at 2 h

    public function __construct(public int $userId, public string $account, public string $op, public array $params, public string $token)
    {
        $this->onConnection(config('mycpanel.long_jobs.connection'))->onQueue('long');
    }

    public static function key(string $token): string
    {
        return 'files.op.'.$token;
    }

    public function handle(AgentClient $agent): void
    {
        $actor = User::find($this->userId);
        try {
            $res = $agent->fileOp($this->account, $this->op, $this->params);
            Cache::put(self::key($this->token), ['status' => 'done', 'result' => $res], 3600);
            AuditLogger::record('files.'.$this->op, Domain::where('system_user', $this->account)->first()?->owner, ['user' => $this->account] + $this->params + ['count' => $res['count'] ?? null], actor: $actor);
        } catch (AgentException $e) {
            if (! $e->isPermanent()) {
                report($e);
            }
            Cache::put(self::key($this->token), ['status' => 'failed', 'error' => $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.')], 3600);
        }
    }

    public function failed(\Throwable $e): void
    {
        Cache::put(self::key($this->token), ['status' => 'failed', 'error' => __('The operation did not finish: :m', ['m' => $e->getMessage()])], 3600);
    }
}
