<?php

namespace App\Audit;

use App\Models\User;
use Illuminate\Auth\Events\Failed;
use Illuminate\Auth\Events\Lockout;
use Illuminate\Auth\Events\Login;
use Illuminate\Auth\Events\Logout;
use Illuminate\Auth\Events\PasswordReset;
use Illuminate\Events\Dispatcher;
use Illuminate\Support\Str;
use Laravel\Fortify\Events\RecoveryCodesGenerated;
use Laravel\Fortify\Events\TwoFactorAuthenticationConfirmed;
use Laravel\Fortify\Events\TwoFactorAuthenticationDisabled;
use Laravel\Fortify\Events\TwoFactorAuthenticationEnabled;
use Laravel\Fortify\Events\TwoFactorAuthenticationFailed;
use Laravel\Passkeys\Events\PasskeyDeleted;
use Laravel\Passkeys\Events\PasskeyRegistered;

/**
 * Turns framework/Fortify/passkey events into audit entries. Lives outside
 * app/Listeners on purpose so event auto-discovery doesn't register it twice.
 */
class AuthEventSubscriber
{
    public function subscribe(Dispatcher $events): array
    {
        return [
            Login::class => fn (Login $e) => AuditLogger::record('auth.login', $e->user, ['remember' => $e->remember], actor: $e->user),
            Logout::class => fn (Logout $e) => $e->user ? AuditLogger::record('auth.logout', $e->user, actor: $e->user) : null,
            // Only the attempted email is kept: never the password from $e->credentials.
            Failed::class => function (Failed $e) {
                AuditLogger::record('auth.failed', $e->user ?? self::userByEmail($e->credentials['email'] ?? null), ['email' => self::email($e->credentials['email'] ?? null)]);
                FailedLoginLog::record(request()->ip());
            },
            Lockout::class => fn (Lockout $e) => AuditLogger::record('auth.lockout', null, ['email' => self::email($e->request->input('email'))]),
            PasswordReset::class => fn (PasswordReset $e) => AuditLogger::record('auth.password_reset', $e->user),

            TwoFactorAuthenticationEnabled::class => fn ($e) => AuditLogger::record('security.2fa_enabled', $e->user),
            TwoFactorAuthenticationConfirmed::class => fn ($e) => AuditLogger::record('security.2fa_confirmed', $e->user),
            TwoFactorAuthenticationDisabled::class => fn ($e) => AuditLogger::record('security.2fa_disabled', $e->user),
            RecoveryCodesGenerated::class => fn ($e) => AuditLogger::record('security.recovery_codes_generated', $e->user),
            TwoFactorAuthenticationFailed::class => function ($e) {
                AuditLogger::record('auth.2fa_failed', $e->user, actor: $e->user);
                FailedLoginLog::record(request()->ip());
            },

            PasskeyRegistered::class => fn (PasskeyRegistered $e) => AuditLogger::record('security.passkey_added', $e->user, ['name' => $e->passkey->name]),
            PasskeyDeleted::class => fn (PasskeyDeleted $e) => AuditLogger::record('security.passkey_removed', $e->user, ['name' => $e->passkey->name]),
        ];
    }

    /** Link a failed attempt to the targeted account, if it exists: that is what reveals a targeted attack. */
    private static function userByEmail(mixed $value): ?User
    {
        $email = self::email($value);

        return $email ? User::where('email', $email)->first() : null;
    }

    private static function email(mixed $value): ?string
    {
        return is_string($value) ? Str::limit(Str::lower(trim($value)), 255, '') : null;
    }
}
