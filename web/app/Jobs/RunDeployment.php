<?php

namespace App\Jobs;

use App\Audit\AuditLogger;
use App\Models\Alert;
use App\Models\Deployment;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use App\Services\Alerts\Alerts;
use DateTimeInterface;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Illuminate\Support\Carbon;
use Throwable;

/**
 * Starts a deploy on the agent, which runs it in the background, then
 * checks on it every few seconds (the job puts itself back on the queue,
 * so a worker is never held for the length of a build) until it ends.
 */
class RunDeployment implements ShouldQueue
{
    use Queueable;

    public int $timeout = 120;

    public int $maxExceptions = 20;

    public const POLL = 5;

    public function __construct(public int $deploymentId) {}

    public function retryUntil(): DateTimeInterface
    {
        return now()->addHours(4);
    }

    public function handle(AgentClient $agent, Alerts $alerts): void
    {
        $run = Deployment::with('domain.deploy', 'domain.owner')->find($this->deploymentId);
        if (! $run || ! $run->isActive()) {
            return;
        }
        $domain = $run->domain;
        $config = $domain?->deploy;
        if (! $config) {
            $this->finish($run, $alerts, ['state' => 'failed', 'error' => __('Deploys were turned off for this site.')]);

            return;
        }

        if ($run->status === 'queued') {
            try {
                $agent->deployStart($config->spec($run));
            } catch (AgentException $e) {
                if ($e->getCode() === 409 && ! $this->knownToAgent($agent, $run)) {
                    // another deploy of the site is running: wait for it
                    $this->release(15);

                    return;
                }
                if ($e->getCode() !== 409) {
                    if (! $e->isPermanent()) {
                        throw $e; // agent unreachable: retried
                    }
                    $this->finish($run, $alerts, ['state' => 'failed', 'error' => $e->detail()]);

                    return;
                }
            }
            $run->forceFill(['status' => 'running', 'started_at' => now()])->save();
            $this->release(self::POLL);

            return;
        }

        try {
            $status = $agent->deployStatus($domain->domain, $run->id, PHP_INT_MAX)['run'] ?? [];
        } catch (AgentException $e) {
            if ($e->getCode() === 404) {
                $this->finish($run, $alerts, ['state' => 'interrupted', 'error' => __('The agent has no record of this deploy.')]);

                return;
            }
            if (! $e->isPermanent()) {
                throw $e;
            }
            $this->finish($run, $alerts, ['state' => 'failed', 'error' => $e->detail()]);

            return;
        }
        $this->copy($run, $status);
        if (($status['state'] ?? 'running') === 'running') {
            $this->release(self::POLL);

            return;
        }
        $this->finish($run, $alerts, $status);
    }

    /** The job gave up (agent unreachable too long): the run must not stay "running". */
    public function failed(?Throwable $e): void
    {
        $run = Deployment::with('domain.owner')->find($this->deploymentId);
        if ($run && $run->isActive()) {
            $this->finish($run, app(Alerts::class), ['state' => 'interrupted',
                'error' => __('The panel lost track of this deploy: :e', ['e' => $e?->getMessage() ?? __('unknown error')])]);
        }
    }

    private function knownToAgent(AgentClient $agent, Deployment $run): bool
    {
        try {
            $agent->deployStatus($run->domain->domain, $run->id, PHP_INT_MAX);

            return true;
        } catch (AgentException) {
            return false;
        }
    }

    private function copy(Deployment $run, array $s): void
    {
        $run->forceFill(array_filter([
            'commit' => $s['commit'] ?? null,
            'message' => isset($s['message']) ? mb_substr($s['message'], 0, 200) : null,
            'release' => $s['release'] ?? null,
            'previous' => $s['previous'] ?? null,
        ], fn ($v) => $v !== null && $v !== ''))->save();
    }

    private function finish(Deployment $run, Alerts $alerts, array $s): void
    {
        $this->copy($run, $s);
        $state = in_array($s['state'] ?? '', ['succeeded', 'failed', 'interrupted'], true) ? $s['state'] : 'failed';
        $run->forceFill([
            'status' => $state,
            'error' => isset($s['error']) ? mb_substr((string) $s['error'], 0, 4000) : null,
            'warnings' => $s['warnings'] ?? null,
            'rolled_back' => (bool) ($s['rolled_back'] ?? false),
            'finished_at' => isset($s['finished_at']) ? Carbon::parse($s['finished_at']) : now(),
        ])->save();
        $domain = $run->domain;
        AuditLogger::record('deploy.'.$state, $domain?->owner, array_filter(['domain' => $domain?->domain, 'deployment' => $run->id,
            'commit' => $run->commit, 'release' => $run->release, 'error' => $run->error, 'rolled_back' => $run->rolled_back ?: null]));
        if (! $domain) {
            return;
        }
        $key = 'deploy:'.$domain->domain;
        if ($state === 'succeeded') {
            $alerts->resolve($key);
        } else {
            $alerts->raise($key, 'deploy', Alert::WARNING, __('Deploy of :d failed', ['d' => $domain->domain]),
                (string) $run->error, $domain->owner);
        }
    }
}
