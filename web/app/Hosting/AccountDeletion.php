<?php

namespace App\Hosting;

use App\Enums\DomainStatus;
use App\Models\Domain;
use App\Models\HostedDatabase;
use App\Models\KeptAccount;
use App\Models\User;
use Illuminate\Support\Facades\DB;

/**
 * Deleting a panel account: refused while it still owns anything on the
 * server, so nothing is left running without an owner.
 */
class AccountDeletion
{
    /** @return list<string> what still has to go first; empty when the account can be deleted */
    public static function blockers(User $user): array
    {
        $out = [];
        // a failed site left nothing on the server
        if ($n = Domain::where('owner_id', $user->id)->where('status', '!=', DomainStatus::Failed)->count()) {
            $out[] = trans_choice(':n site (with its mail, DNS, apps and backups)|:n sites (with their mail, DNS, apps and backups)', $n, ['n' => $n]);
        }
        if ($n = HostedDatabase::where('owner_id', $user->id)->count()) {
            $out[] = trans_choice(':n database|:n databases', $n, ['n' => $n]);
        }
        if ($n = KeptAccount::where('owner_id', $user->id)->count()) {
            $out[] = trans_choice(':n system account kept with its files|:n system accounts kept with their files', $n, ['n' => $n]);
        }

        return $out;
    }

    /** Deletes the account and what is only the panel's record of it; refuses while blockers() is not empty. */
    public static function delete(User $user): bool
    {
        return DB::transaction(function () use ($user) {
            // lock the row, but delete the caller's instance: the audit log
            // knows it as the actor and must see it gone
            User::whereKey($user->id)->lockForUpdate()->firstOrFail();
            if (self::blockers($user) !== []) {
                return false;
            }
            Domain::where('owner_id', $user->id)->where('status', DomainStatus::Failed)->delete();
            $user->tokens()->delete();
            DB::table('sessions')->where('user_id', $user->id)->delete();
            $user->delete();

            return true;
        });
    }
}
