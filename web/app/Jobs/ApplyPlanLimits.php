<?php

namespace App\Jobs;

use App\Audit\AuditLogger;
use App\Hosting\PlanLimits;
use App\Models\User;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Contracts\Queue\ShouldBeUnique;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;

/**
 * Gives every system account of a customer the resource limits of their
 * plan. A plan without limits leaves accounts as they are. Repeating it is
 * harmless: the agent answers "unchanged".
 */
class ApplyPlanLimits implements ShouldBeUnique, ShouldQueue
{
    use Queueable;

    public int $tries = 3;

    public array $backoff = [30, 120];

    public function __construct(public int $userId) {}

    public function uniqueId(): string
    {
        return (string) $this->userId;
    }

    public function handle(AgentClient $agent): void
    {
        $user = User::find($this->userId);
        $limits = $user?->plan?->limits;
        if (! $limits) {
            return;
        }
        $failed = [];
        foreach (PlanLimits::accounts($user) as $account) {
            try {
                $agent->setLimits($account, true, $limits);
            } catch (AgentException $e) {
                if (! $e->isPermanent()) {
                    throw $e; // agent down: retry the whole (idempotent) job
                }
                $failed[$account] = mb_substr($e->detail(), 0, 255);
            }
        }
        AuditLogger::record('plan.limits_applied', $user, ['plan' => $user->plan->name, 'limits' => $limits, 'failed' => $failed]);
    }
}
