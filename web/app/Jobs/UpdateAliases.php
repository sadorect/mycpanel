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
use Illuminate\Support\Carbon;
use Throwable;

/**
 * Replaces a live site's aliases. With HTTPS the agent may request a
 * certificate for the new names (if the CA refuses, the aliases are still
 * served and redirect to the site's own name), so this runs on the queue.
 * A failed change is rolled back by the agent.
 */
class UpdateAliases implements ShouldBeUnique, ShouldQueue
{
    use Queueable;

    public int $tries = 2;

    public array $backoff = [60];

    public int $timeout = 400;

    /** @param  list<string>  $aliases */
    public function __construct(public int $domainId, public array $aliases, public ?int $actorId = null)
    {
    }

    public function uniqueId(): string
    {
        return (string) $this->domainId;
    }

    public function handle(AgentClient $agent): void
    {
        $domain = Domain::find($this->domainId);
        if (! $domain || $domain->status !== DomainStatus::Updating) {
            return;
        }
        $before = $domain->aliases ?? [];
        try {
            $result = $agent->setAliases($domain->domain, $this->aliases);
        } catch (AgentException $e) {
            if (! $e->isPermanent()) {
                throw $e;
            }
            $this->restore($domain, $e->detail());

            return;
        }
        $fill = ['aliases' => $this->aliases ?: null, 'status' => DomainStatus::Active, 'last_error' => null];
        // the certificate may now cover more (or fewer) names
        if ($domain->https) {
            try {
                $remote = collect($agent->domains())->firstWhere('domain', $domain->domain);
                if (isset($remote['cert'])) {
                    $fill += ['cert_names' => $remote['cert']['names'] ?? null,
                        'cert_expires_at' => isset($remote['cert']['not_after']) ? Carbon::parse($remote['cert']['not_after']) : null];
                }
            } catch (AgentException $e) {
                report($e); // the hourly certificate sync catches up
            }
        }
        $domain->forceFill($fill)->save();
        AuditLogger::record('domain.aliases_changed', $domain->owner, [
            'domain' => $domain->domain, 'from' => $before, 'to' => $this->aliases,
            'agent_status' => $result['status'] ?? null, 'notes' => $result['notes'] ?? [],
        ], actor: $this->actor());
    }

    public function failed(Throwable $e): void
    {
        if ($domain = Domain::find($this->domainId)) {
            $this->restore($domain, $e instanceof AgentException ? $e->detail() : $e->getMessage());
        }
    }

    private function restore(Domain $domain, string $error): void
    {
        $domain->forceFill(['status' => DomainStatus::Active, 'last_error' => mb_substr('Alias change failed (site unchanged): '.$error, 0, 4000)])->save();
        AuditLogger::record('domain.aliases_failed', $domain->owner, [
            'domain' => $domain->domain, 'aliases' => $this->aliases, 'error' => mb_substr($error, 0, 255),
        ], actor: $this->actor());
    }

    private function actor(): ?User
    {
        return $this->actorId ? User::find($this->actorId) : null;
    }
}
