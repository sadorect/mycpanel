<?php

namespace App\Audit;

use App\Models\User;

/**
 * Catches account changes from every code path (admin UI, CLI, tinker,
 * settings pages), so a role or status change cannot slip past the log.
 */
class UserObserver
{
    public function created(User $user): void
    {
        AuditLogger::record('user.created', $user, ['role' => $user->role, 'username' => $user->username]);
    }

    public function updated(User $user): void
    {
        if ($user->wasChanged('role')) {
            AuditLogger::record('user.role_changed', $user, [
                'from' => $user->getOriginal('role'),
                'to' => $user->role,
            ]);
        }

        if ($user->wasChanged('is_active')) {
            AuditLogger::record($user->is_active ? 'user.enabled' : 'user.disabled', $user);
        }

        if ($user->wasChanged('email')) {
            AuditLogger::record('user.email_changed', $user, ['from' => $user->getOriginal('email'), 'to' => $user->email]);
        }

        if ($user->wasChanged('email_verified_at') && $user->email_verified_at !== null) {
            AuditLogger::record('user.email_verified', $user);
        }
    }

    public function deleted(User $user): void
    {
        AuditLogger::record('user.deleted', $user, ['username' => $user->username]);
    }
}
