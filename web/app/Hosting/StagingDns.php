<?php

namespace App\Hosting;

use App\Models\SiteStaging;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Support\Str;

/** The address record a staging copy added to its live site's hosted zone. */
final class StagingDns
{
    /** Removes the copy's A/AAAA records again (best effort: a failure is reported, not fatal). */
    public static function remove(AgentClient $agent, SiteStaging $st): void
    {
        $zone = $st->domain?->domain;
        if (! $zone) {
            return;
        }
        $label = Str::beforeLast($st->host, '.'.$zone);
        try {
            $records = $agent->dnsZone($zone)['records'] ?? [];
            $keep = array_values(array_filter($records, fn ($r) => ! ($r['name'] === $label && in_array($r['type'], ['A', 'AAAA'], true))));
            if (count($keep) !== count($records)) {
                $agent->setZoneRecords($zone, $keep);
            }
            $st->forceFill(['dns_record' => false])->save();
        } catch (AgentException $e) {
            if ($e->getCode() !== 404) {
                report($e);
            }
        }
    }
}
