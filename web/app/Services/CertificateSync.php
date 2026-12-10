<?php

namespace App\Services;

use App\Audit\AuditLogger;
use App\Models\Domain;
use App\Services\Agent\AgentClient;
use Illuminate\Support\Carbon;

/**
 * Copies certificate expiry and renewal errors from the agent (which renews
 * on its own) into the panel, and records a warning when a certificate is
 * close to expiry: renewal normally happens 30 days ahead, so under 14 days
 * means renewal has been failing for two weeks.
 */
class CertificateSync
{
    public const WARN_DAYS = 14;

    /** @return list<string> domains that need attention */
    public function refresh(AgentClient $agent): array
    {
        $byName = collect($agent->domains())->keyBy('domain');
        $attention = [];
        foreach (Domain::where('https', true)->get() as $domain) {
            $remote = $byName->get($domain->domain);
            $expires = isset($remote['cert']['not_after']) ? Carbon::parse($remote['cert']['not_after']) : null;
            $error = $remote['https']['renew_error'] ?? ($remote && empty($remote['cert']) ? 'certificate missing on the server' : null);
            $domain->forceFill(['cert_expires_at' => $expires, 'cert_error' => $error])->save();

            $days = $domain->certDaysLeft();
            if ($error || ($days !== null && $days < self::WARN_DAYS)) {
                $attention[] = $domain->domain;
                $warnedToday = \App\Models\AuditLog::where('event', 'certificate.attention')
                    ->where('created_at', '>=', now()->startOfDay())->get()
                    ->contains(fn ($e) => ($e->metadata['domain'] ?? null) === $domain->domain);
                if (! $warnedToday) {
                    AuditLogger::record('certificate.attention', $domain->owner, ['domain' => $domain->domain, 'days_left' => $days, 'error' => $error]);
                }
            }
        }

        return $attention;
    }
}
