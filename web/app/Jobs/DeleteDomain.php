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

class DeleteDomain implements ShouldBeUnique, ShouldQueue
{
    use Queueable;

    public int $tries = 3;

    public array $backoff = [15, 60];

    public function __construct(public int $domainId, public bool $removeUser = false, public ?int $actorId = null) {}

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
        $this->rememberKeptAccount($agent, $domain);
    }

    /** The account's last site went without the account: it stays the owner's until it is deleted too. */
    private function rememberKeptAccount(AgentClient $agent, Domain $domain): void
    {
        if ($this->removeUser || $domain->owner_id === null
            || Domain::where('system_user', $domain->system_user)->where('status', '!=', DomainStatus::Failed)->exists()) {
            return;
        }
        try {
            $kept = array_column($agent->keptAccounts()['accounts'] ?? [], 'user');
        } catch (AgentException $e) {
            report($e);
            // safer to remember one too many: it only blocks deleting the owner
            $kept = [$domain->system_user];
        }
        if (in_array($domain->system_user, $kept, true)) {
            KeptAccount::firstOrCreate(['system_user' => $domain->system_user], ['owner_id' => $domain->owner_id]);
        }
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
