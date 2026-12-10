<?php

namespace App\Jobs;

use App\Audit\AuditLogger;
use App\Enums\DomainStatus;
use App\Models\Domain;
use App\Models\User;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Contracts\Queue\ShouldBeUnique;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Throwable;

class DeleteDomain implements ShouldBeUnique, ShouldQueue
{
    use Queueable;

    public int $tries = 3;

    public array $backoff = [15, 60];

    public function __construct(public int $domainId, public bool $removeUser = false, public ?int $actorId = null)
    {
    }

    public function uniqueId(): string
    {
        return (string) $this->domainId;
    }

    public function handle(AgentClient $agent): void
    {
        $domain = Domain::find($this->domainId);
        if (! $domain || $domain->status !== DomainStatus::Deleting) {
            return;
        }

        $notes = [];
        try {
            $notes = $agent->deleteDomain($domain->domain, $this->removeUser)['notes'] ?? [];
        } catch (AgentException $e) {
            if ($e->getCode() !== 404) { // 404: the agent no longer manages it, which is the goal
                if (! $e->isPermanent()) {
                    throw $e;
                }
                $this->restore($domain, $e->detail());

                return;
            }
            $notes = ['the agent no longer managed this site'];
        }

        AuditLogger::record('domain.deleted', $domain->owner, [
            'domain' => $domain->domain, 'system_user' => $domain->system_user, 'remove_user' => $this->removeUser, 'notes' => $notes,
        ], actor: $this->actor());
        $domain->delete();
    }

    public function failed(Throwable $e): void
    {
        if ($domain = Domain::find($this->domainId)) {
            $this->restore($domain, $e instanceof AgentException ? $e->detail() : $e->getMessage());
        }
    }

    /** A failed delete was rolled back by the agent, so the site is still live. */
    private function restore(Domain $domain, string $error): void
    {
        $domain->forceFill(['status' => DomainStatus::Active, 'last_error' => 'Delete failed: '.mb_substr($error, 0, 4000)])->save();
        AuditLogger::record('domain.delete_failed', $domain->owner, ['domain' => $domain->domain, 'error' => mb_substr($error, 0, 255)], actor: $this->actor());
    }

    private function actor(): ?User
    {
        return $this->actorId ? User::find($this->actorId) : null;
    }
}
