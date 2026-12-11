<?php

namespace App\Http\Middleware;

use Closure;
use Illuminate\Http\Request;
use Symfony\Component\HttpFoundation\Response;

/** API calls of a disabled or unverified account are refused (tokens stay, unusable). */
class EnsureApiUserIsActive
{
    public function handle(Request $request, Closure $next): Response
    {
        $user = $request->user();
        if (! $user || ! $user->is_active) {
            return response()->json(['message' => __('This account has been disabled.')], 403);
        }
        if (! $user->hasVerifiedEmail()) {
            return response()->json(['message' => __('Verify the account\'s e-mail address first.')], 403);
        }

        return $next($request);
    }
}
