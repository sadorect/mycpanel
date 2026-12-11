<?php

namespace App\Services;

use App\Audit\AuditLogger;
use App\Models\Alert;
use App\Models\AuditLog;
use App\Models\Domain;
use App\Services\Agent\AgentClient;
use App\Services\Alerts\Alerts;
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

    /** Uploaded certificates are not renewed here: warn while there is time to get a new one. */
    public const WARN_DAYS_UPLOADED = 30;

    /** @return list<string> domains that need attention */
    public function refresh(AgentClient $agent, ?Alerts $alerts = null): array
    {
        $alerts ??= app(Alerts::class);
        $seen = [];
        $byName = collect($agent->domains())->keyBy('domain');
        $attention = [];
        foreach (Domain::where('https', true)->get() as $domain) {
            $remote = $byName->get($domain->domain);
            $expires = isset($remote['cert']['not_after']) ? Carbon::parse($remote['cert']['not_after']) : null;
            $error = $remote['https']['renew_error'] ?? ($remote && empty($remote['cert']) ? 'certificate missing on the server' : null);
            $method = $remote['https']['method'] ?? null;
            $domain->forceFill(['cert_expires_at' => $expires, 'cert_error' => $error, 'cert_method' => $remote ? ($method ?: 'http-01') : $domain->cert_method,
                'cert_names' => $remote['cert']['names'] ?? null])->save();

            $days = $domain->certDaysLeft();
            $warn = $domain->certUploaded() ? self::WARN_DAYS_UPLOADED : self::WARN_DAYS;
            if ($error || ($days !== null && $days < $warn)) {
                $attention[] = $domain->domain;
                $warnedToday = AuditLog::where('event', 'certificate.attention')
                    ->where('created_at', '>=', now()->startOfDay())->get()
                    ->contains(fn ($e) => ($e->metadata['domain'] ?? null) === $domain->domain);
                if (! $warnedToday) {
                    AuditLogger::record('certificate.attention', $domain->owner, ['domain' => $domain->domain, 'days_left' => $days, 'error' => $error, 'uploaded' => $domain->certUploaded()]);
                }
                $seen[] = 'cert:'.$domain->domain;
                $alerts->raise('cert:'.$domain->domain, 'certificate', $days !== null && $days < 7 ? Alert::CRITICAL : Alert::WARNING,
                    $days === null ? __('The certificate of :d has a problem', ['d' => $domain->domain])
                        : __('The certificate of :d expires in :n days', ['d' => $domain->domain, 'n' => max(0, $days)]),
                    $domain->certUploaded()
                        ? __('It was uploaded, so it is not renewed here: upload a new one, or switch the site to Let\'s Encrypt.').($error ? ' '.$error : '')
                        : __('Renewal is failing: :e. Visitors get a browser warning once it expires.', ['e' => $error ?: __('it was not renewed in time')]),
                    $domain->owner);
            }
        }
        $alerts->resolveOthers('cert:', $seen);

        return $attention;
    }
}
