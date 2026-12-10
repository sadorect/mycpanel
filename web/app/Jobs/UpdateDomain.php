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

/**
 * Changes a live site's PHP version / web directory. The desired settings
 * travel with the job; the row is only updated once the agent has applied
 * them, so it always describes what is actually live. A failed change is
 * rolled back by the agent, so the site stays up with its old settings.
 */
class UpdateDomain implements ShouldBeUnique, ShouldQueue
{
    use Queueable;

    public int $tries = 3;

    public array $backoff = [15, 60];

    public function __construct(public int $domainId, public ?string $php, public string $webDir = '', public ?int $actorId = null, public ?array $phpSettings = null)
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
        $before = ['php' => $domain->php_version, 'web_dir' => $domain->web_dir, 'php_settings' => $domain->php_settings];

        try {
            $result = $agent->updateDomain($domain->domain, $this->php, $this->webDir, phpSettings: $this->phpSettings);
        } catch (AgentException $e) {
            if (! $e->isPermanent()) {
                throw $e;
            }
            $this->restore($domain, $e->detail());

            return;
        }

        $fill = ['php_version' => $this->php, 'web_dir' => $this->webDir, 'status' => DomainStatus::Active, 'last_error' => null];
        if ($this->phpSettings !== null) {
            $fill['php_settings'] = array_filter($this->phpSettings) ?: null;
        }
        $domain->forceFill($fill)->save();
        AuditLogger::record('domain.updated', $domain->owner, [
            'domain' => $domain->domain, 'from' => $before, 'to' => ['php' => $this->php, 'web_dir' => $this->webDir, 'php_settings' => $this->phpSettings],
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
        $domain->forceFill(['status' => DomainStatus::Active, 'last_error' => mb_substr('Settings change failed (site unchanged): '.$error, 0, 4000)])->save();
        AuditLogger::record('domain.update_failed', $domain->owner, [
            'domain' => $domain->domain, 'php' => $this->php, 'web_dir' => $this->webDir, 'error' => mb_substr($error, 0, 255),
        ], actor: $this->actor());
    }

    private function actor(): ?User
    {
        return $this->actorId ? User::find($this->actorId) : null;
    }
}
