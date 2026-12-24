<?php

namespace App\Jobs;

use App\Audit\AuditLogger;
use App\Enums\DatabaseStatus;
use App\Models\HostedDatabase;
use App\Models\User;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Contracts\Queue\ShouldBeUnique;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Throwable;

/**
 * Dumps then drops a database. Retrying is safe: the agent's drops are
 * IF EXISTS, and a database that is already gone is not dumped again.
 */
class DeleteDatabase implements ShouldBeUnique, ShouldQueue
{
    use Queueable;

    public int $tries = 3;

    public array $backoff = [30, 120];

    // a dump of a large database may take a while (agent allows 30 minutes)
    public int $timeout = 1950;

    public function __construct(public int $databaseId, public ?int $actorId = null)
    {
        $this->onConnection(config('mycpanel.long_jobs.connection'))->onQueue('long');
    }

    public function uniqueId(): string
    {
        return (string) $this->databaseId;
    }

    public function handle(AgentClient $agent): void
    {
        $db = HostedDatabase::find($this->databaseId);
        if (! $db || $db->status !== DatabaseStatus::Deleting) {
            return;
        }

        $result = [];
        try {
            $result = $agent->deleteDatabase($db->engine, $db->name);
        } catch (AgentException $e) {
            if ($e->getCode() !== 404) {
                if (! $e->isPermanent()) {
                    throw $e;
                }
                $this->restore($db, $e->detail());

                return;
            }
            // 404: the agent no longer manages it, so there is nothing left to remove
        }

        AuditLogger::record('database.deleted', $db->owner, [
            'engine' => $db->engine, 'name' => $db->name, 'backup' => $result['backup'] ?? null,
        ], actor: $this->actor());
        $db->delete();
    }

    public function failed(Throwable $e): void
    {
        if ($db = HostedDatabase::find($this->databaseId)) {
            $this->restore($db, $e instanceof AgentException ? $e->detail() : $e->getMessage());
        }
    }

    private function restore(HostedDatabase $db, string $error): void
    {
        $db->forceFill(['status' => DatabaseStatus::Active, 'last_error' => mb_substr('Delete failed: '.$error, 0, 4000)])->save();
        AuditLogger::record('database.delete_failed', $db->owner, ['engine' => $db->engine, 'name' => $db->name, 'error' => mb_substr($error, 0, 255)], actor: $this->actor());
    }

    private function actor(): ?User
    {
        return $this->actorId ? User::find($this->actorId) : null;
    }
}
