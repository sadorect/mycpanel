<?php

namespace App\Jobs;

use App\Audit\AuditLogger;
use App\Enums\DomainStatus;
use App\Models\Domain;
use App\Models\KeptAccount;
use App\Models\User;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Contracts\Queue\ShouldBeUnique;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Throwable;

/**
 * Creates the site on the host. Retrying is safe: the agent treats a repeat
 * of an already-satisfied request as "unchanged".
 */
class CreateDomain implements ShouldBeUnique, ShouldQueue
{
    use Queueable;

    public int $tries = 3;

    public array $backoff = [15, 60];

    public function __construct(public int $domainId, public ?int $actorId = null) {}

    public function uniqueId(): string
    {
        return (string) $this->domainId;
    }

    public function handle(AgentClient $agent): void
    {
        $domain = Domain::find($this->domainId);
        if (! $domain || $domain->status !== DomainStatus::Pending) {
            return; // discarded or already handled
        }

        try {
            $result = $agent->createDomain($domain->domain, $domain->system_user, $domain->php_version, $domain->web_dir, blankPage: $domain->blank_page);
        } catch (AgentException $e) {
            if (! $e->isPermanent()) {
                throw $e; // agent down or 5xx: let the queue retry
            }
            $this->markFailed($domain, $e->detail());

            return;
        }

        $domain->forceFill(['status' => DomainStatus::Active, 'last_error' => null])->save();
        // a kept account that has a site again is an ordinary account
        KeptAccount::where('system_user', $domain->system_user)->delete();
        // a new account gets the resource limits of the owner's plan
        if ($domain->owner?->plan?->limits) {
            ApplyPlanLimits::dispatch($domain->owner_id);
        }
        AuditLogger::record('domain.created', $domain->owner, [
            'domain' => $domain->domain, 'system_user' => $domain->system_user, 'php' => $domain->php_version, 'web_dir' => $domain->web_dir,
            'agent_status' => $result['status'] ?? null, 'notes' => $result['notes'] ?? [],
        ], actor: $this->actor());
    }

    public function failed(Throwable $e): void
    {
        if ($domain = Domain::find($this->domainId)) {
            $this->markFailed($domain, $e instanceof AgentException ? $e->detail() : $e->getMessage());
        }
    }

    private function markFailed(Domain $domain, string $error): void
    {
        $domain->forceFill(['status' => DomainStatus::Failed, 'last_error' => mb_substr($error, 0, 4000)])->save();
        AuditLogger::record('domain.create_failed', $domain->owner, ['domain' => $domain->domain, 'error' => mb_substr($error, 0, 255)], actor: $this->actor());
    }

    private function actor(): ?User
    {
        return $this->actorId ? User::find($this->actorId) : null;
    }
}
