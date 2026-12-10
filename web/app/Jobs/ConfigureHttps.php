<?php

namespace App\Jobs;

use App\Audit\AuditLogger;
use App\Enums\DomainStatus;
use App\Models\Domain;
use App\Models\User;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use App\Services\CertificateSync;
use Illuminate\Contracts\Queue\ShouldBeUnique;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Throwable;

/**
 * Turns HTTPS on/off (or changes HSTS). The agent rolls a failed change back
 * completely, so on failure the site keeps its previous settings. Not
 * retried automatically for CA refusals: the CA rate-limits failures.
 */
class ConfigureHttps implements ShouldBeUnique, ShouldQueue
{
    use Queueable;

    public int $tries = 2;

    public array $backoff = [60];

    public int $timeout = 330;

    public function __construct(public int $domainId, public bool $enable, public bool $hsts = false, public bool $www = true, public ?int $actorId = null)
    {
    }

    public function uniqueId(): string
    {
        return (string) $this->domainId;
    }

    public function handle(AgentClient $agent, CertificateSync $sync): void
    {
        $domain = Domain::find($this->domainId);
        if (! $domain || $domain->status !== DomainStatus::Updating) {
            return;
        }
        try {
            $res = $agent->setHttps($domain->domain, $this->enable, $this->hsts, $this->www);
        } catch (AgentException $e) {
            if (! $e->isPermanent() && $e->getCode() !== 500) {
                throw $e; // agent unreachable: retry
            }
            // 4xx, or 500 = a step failed and was rolled back (e.g. the CA could not validate)
            $this->restore($domain, $e->detail());

            return;
        }

        $domain->forceFill(['https' => $this->enable, 'hsts' => $this->enable && $this->hsts, 'status' => DomainStatus::Active,
            'last_error' => null, 'cert_error' => null, 'cert_expires_at' => null])->save();
        $sync->refresh($agent);
        AuditLogger::record($this->enable ? 'domain.https_enabled' : 'domain.https_disabled', $domain->owner, [
            'domain' => $domain->domain, 'hsts' => $this->enable && $this->hsts, 'notes' => $res['notes'] ?? [],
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
        $domain->forceFill(['status' => DomainStatus::Active, 'last_error' => mb_substr('HTTPS change failed (site unchanged): '.$error, 0, 4000)])->save();
        AuditLogger::record('domain.https_failed', $domain->owner, ['domain' => $domain->domain, 'enable' => $this->enable, 'error' => mb_substr($error, 0, 255)], actor: $this->actor());
    }

    private function actor(): ?User
    {
        return $this->actorId ? User::find($this->actorId) : null;
    }
}
