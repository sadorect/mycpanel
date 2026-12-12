<?php

namespace App\Hosting;

use App\Audit\AuditLogger;
use App\Jobs\RunDeployment;
use App\Models\Deployment;
use App\Models\Domain;
use App\Models\User;

/**
 * Queues deploys of sites published from Git. A deploy that is still
 * waiting to start already takes the branch's newest commit, so another
 * request for the branch joins it instead of queueing a second one.
 */
class Deploys
{
    public function queue(Domain $domain, string $trigger, ?User $by = null, ?string $commit = null, array $meta = []): Deployment
    {
        $config = $domain->deploy()->firstOrFail();
        if ($commit === null) {
            $waiting = Deployment::where('domain_id', $domain->id)->where('status', 'queued')
                ->where('trigger', '!=', 'redeploy')->latest('id')->first();
            if ($waiting) {
                return $waiting;
            }
        }
        $run = Deployment::create([
            'domain_id' => $domain->id,
            'requested_by' => $by?->id,
            'trigger' => $commit === null ? $trigger : 'redeploy',
            'branch' => $config->branch,
            'commit' => $commit,
        ]);
        AuditLogger::record('deploy.queued', $domain->owner, ['domain' => $domain->domain, 'deployment' => $run->id,
            'trigger' => $run->trigger, 'branch' => $run->branch] + ($commit ? ['commit' => $commit] : []) + $meta);
        RunDeployment::dispatch($run->id);

        return $run;
    }
}
