<?php

namespace App\Http\Middleware;

use Closure;
use Illuminate\Http\Request;
use Symfony\Component\HttpFoundation\Response;

/**
 * Admins can create system users and change the server: they must protect
 * their account with two-factor authentication or a passkey. Until they
 * do, every page sends them to the security settings to set one up
 * (mycpanel.security.require_admin_2fa).
 */
class EnsureAdminHasTwoFactor
{
    /** Routes an admin without two-factor can still use: setting it up, confirming the password, logging out. */
    private const ALLOWED = ['security.edit', 'two-factor.*', 'passkey.*', 'password.confirm*', 'logout', 'verification.*', 'profile.edit', 'appearance.edit', '*livewire.*'];

    public function handle(Request $request, Closure $next): Response
    {
        $user = $request->user();
        if (! $user || ! $user->isAdmin() || ! config('mycpanel.security.require_admin_2fa', true) || $request->routeIs(...self::ALLOWED)) {
            return $next($request);
        }
        if ($user->hasEnabledTwoFactorAuthentication() || $user->passkeys()->exists()) {
            return $next($request);
        }
        if ($request->expectsJson()) {
            abort(403, __('Set up two-factor authentication first.'));
        }

        return redirect()->route('security.edit')->with('require_2fa', true);
    }
}
