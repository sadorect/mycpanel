<?php

namespace App\Support;

use App\Models\Domain;
use App\Models\User;

/** The hosting accounts (system users) a panel user may manage. */
class HostingAccounts
{
    /** @return list<string> admins: every account; owners: their own */
    public static function for(User $user): array
    {
        $q = Domain::query();
        if (! $user->isAdmin()) {
            $q->where('owner_id', $user->id);
        }

        return $q->orderBy('system_user')->distinct()->pluck('system_user')->all();
    }

    public static function allows(User $user, string $account): bool
    {
        return $account !== '' && in_array($account, self::for($user), true);
    }
}
