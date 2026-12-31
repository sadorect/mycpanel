<?php

namespace App\Http\Middleware;

use App\Models\PanelSetting;
use Closure;
use Illuminate\Http\Request;
use Symfony\Component\HttpFoundation\Response;

/**
 * Closes the sign-up routes while an admin has sign-ups off (Users page).
 * Runs on every Fortify route (config/fortify.php), so it looks at the name.
 */
class EnsureSignupsOpen
{
    public const SETTING = 'signups.closed';

    private const ROUTES = ['register', 'register.store', 'username.available'];

    /** Open unless an admin closed them. */
    public static function open(): bool
    {
        return ! PanelSetting::get(self::SETTING, false);
    }

    public function handle(Request $request, Closure $next): Response
    {
        if (! $request->routeIs(...self::ROUTES) || self::open()) {
            return $next($request);
        }

        abort_unless($request->routeIs('register'), 403, __('New sign-ups are closed.'));

        return redirect()->route('login')->with('status', __('New sign-ups are closed. Ask an administrator for an account.'));
    }
}
