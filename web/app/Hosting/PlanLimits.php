<?php

namespace App\Hosting;

use App\Enums\DomainStatus;
use App\Models\Domain;
use App\Models\HostedDatabase;
use App\Models\Plan;
use App\Models\User;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;

/**
 * What a customer's plan allows. Counts the panel keeps (sites, databases)
 * come from its database; the others (mailboxes, cron jobs, apps) live on
 * the host and are asked from the agent, only when the plan limits them.
 */
class PlanLimits
{
    public function __construct(private AgentClient $agent) {}

    /** @return list<string> the system accounts of a customer's sites */
    public static function accounts(User $user): array
    {
        return Domain::where('owner_id', $user->id)->where('status', '!=', DomainStatus::Failed)
            ->distinct()->orderBy('system_user')->pluck('system_user')->all();
    }

    /**
     * How many of $what the customer has.
     *
     * @throws AgentException
     */
    public function used(User $user, string $what): int
    {
        return match ($what) {
            'sites' => Domain::where('owner_id', $user->id)->where('status', '!=', DomainStatus::Failed)->count(),
            'databases' => HostedDatabase::where('owner_id', $user->id)->count(),
            'mailboxes' => $this->mailboxes($user),
            'cron_jobs' => array_sum(array_map(fn ($a) => count($this->agent->cronJobs($a)), self::accounts($user))),
            'apps' => array_sum(array_map(fn ($a) => count($this->agent->apps(user: $a)), self::accounts($user))),
            default => throw new \InvalidArgumentException("unknown plan count $what"),
        };
    }

    private function mailboxes(User $user): int
    {
        $own = Domain::where('owner_id', $user->id)->pluck('domain')->all();

        return (int) collect($this->agent->mailOverview()['domains'] ?? [])->whereIn('domain', $own)->sum('mailboxes');
    }

    /**
     * Why the customer may not add $adding more of $what, or null when the
     * plan allows it (or there is no plan).
     *
     * @throws AgentException
     */
    public function refusal(?User $user, string $what, int $adding = 1): ?string
    {
        $plan = $user?->plan;
        $max = $plan?->max($what);
        if ($max === null) {
            return null;
        }
        $used = $this->used($user, $what);
        if ($used + $adding <= $max) {
            return null;
        }

        return __('The plan :plan of :user allows :max :what (:used in use).', [
            'plan' => $plan->name, 'user' => $user->name, 'max' => $max, 'what' => mb_strtolower(__(Plan::COUNTS[$what])), 'used' => $used,
        ]);
    }

    /** Why a mailbox of $quotaMb (0 = no limit) is too large, or null. */
    public static function mailboxQuotaRefusal(?User $user, int $quotaMb): ?string
    {
        $max = $user?->plan?->max_mailbox_mb;
        if ($max === null || ($quotaMb > 0 && $quotaMb <= $max)) {
            return null;
        }

        return __('The plan :plan allows mailboxes of at most :max MB.', ['plan' => $user->plan->name, 'max' => $max]);
    }

    /**
     * Usage of what the plan limits, for the customer's dashboard (used is
     * null when the agent could not be asked).
     *
     * @return array<string, array{used: int|null, max: int}>
     */
    public function usage(User $user): array
    {
        $out = [];
        foreach (array_keys(Plan::COUNTS) as $what) {
            if ($user->plan?->max($what) === null) {
                continue;
            }
            try {
                $used = $this->used($user, $what);
            } catch (AgentException) {
                $used = null;
            }
            $out[$what] = ['used' => $used, 'max' => $user->plan?->max($what)];
        }

        return $out;
    }
}
