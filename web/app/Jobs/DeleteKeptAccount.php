<?php

namespace App\Jobs;

use App\Audit\AuditLogger;
use App\Models\KeptAccount;
use App\Models\User;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Contracts\Queue\ShouldBeUnique;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Throwable;

/** Deletes a kept system account and its home directory (irreversible). */
class DeleteKeptAccount implements ShouldBeUnique, ShouldQueue
{
    use Queueable;

    public int $tries = 3;

    public array $backoff = [15, 60];

    public int $timeout = 600;

    public function __construct(public int $keptId, public ?int $actorId = null) {}

    public function uniqueId(): string
    {
        return (string) $this->keptId;
    }

    public function handle(AgentClient $agent): void
    {
        $kept = KeptAccount::find($this->keptId);
        if (! $kept || $kept->status !== 'deleting') {
            return;
        }
        $notes = [];
        try {
            $notes = $agent->deleteKeptAccount($kept->system_user)['notes'] ?? [];
        } catch (AgentException $e) {
            if ($e->getCode() !== 404) { // 404: nothing kept any more, which is the goal
                if (! $e->isPermanent()) {
                    throw $e;
                }
                $this->keep($kept, $e->detail());

                return;
            }
            $notes = ['the agent no longer kept this account'];
        }
        AuditLogger::record('account.deleted', $kept->owner, ['system_user' => $kept->system_user, 'notes' => $notes],
            actor: $this->actorId ? User::find($this->actorId) : null);
        $kept->delete();
    }

    public function failed(Throwable $e): void
    {
        if ($kept = KeptAccount::find($this->keptId)) {
            $this->keep($kept, $e instanceof AgentException ? $e->detail() : $e->getMessage());
        }
    }

    private function keep(KeptAccount $kept, string $error): void
    {
        $kept->forceFill(['status' => 'kept', 'last_error' => mb_substr($error, 0, 2000)])->save();
        AuditLogger::record('account.delete_failed', $kept->owner, ['system_user' => $kept->system_user, 'error' => mb_substr($error, 0, 255)],
            actor: $this->actorId ? User::find($this->actorId) : null);
    }
}
