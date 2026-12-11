<?php

namespace App\Audit;

use App\Models\AuditLog;
use App\Models\User;
use Closure;
use Illuminate\Contracts\Auth\Authenticatable;
use Illuminate\Database\Eloquent\Model;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Str;
use Throwable;

class AuditLogger
{
    /** Metadata keys that must never be stored, whatever the caller passes. */
    private const SECRET_KEY = '/pass|token|secret|code|key|credential/i';

    private static ?Authenticatable $actorOverride = null;

    /** Count of swallowed write failures; the test suite fails if this is ever non-zero. */
    public static int $failures = 0;

    /**
     * Record an event. The actor defaults to the logged-in user.
     *
     * Fails open: a write error is reported but never blocks the user's action,
     * since a broken audit table must not lock everyone out of the panel.
     */
    public static function record(string $event, ?Authenticatable $subject = null, array $metadata = [], ?Authenticatable $actor = null): void
    {
        $actor ??= self::$actorOverride ?? Auth::user();
        $request = request();
        // what an API token did says so, and which token
        if ($request?->is('api/*') && $actor instanceof User && ($token = $actor->currentAccessToken()) && isset($token->name)) {
            $metadata['via'] = 'api token "'.$token->name.'"';
        }

        try {
            AuditLog::create([
                'event' => $event,
                'actor_id' => self::id($actor),
                'actor_email' => $actor instanceof User ? $actor->email : null,
                'subject_id' => self::id($subject),
                'subject_email' => $subject instanceof User ? $subject->email : null,
                'ip' => $request?->ip(),
                'user_agent' => $request ? Str::limit((string) $request->userAgent(), 250, '') ?: null : null,
                'metadata' => self::clean($metadata) ?: null,
            ]);
        } catch (Throwable $e) {
            self::$failures++;
            report($e);
        }
    }

    /** Attribute everything recorded inside $callback to $actor (e.g. self-deletion after logout). */
    public static function actingAs(?Authenticatable $actor, Closure $callback): mixed
    {
        $previous = self::$actorOverride;
        self::$actorOverride = $actor;

        try {
            return $callback();
        } finally {
            self::$actorOverride = $previous;
        }
    }

    /** A deleted account keeps its email snapshot but cannot be referenced by foreign key. */
    private static function id(?Authenticatable $user): mixed
    {
        if ($user === null || ($user instanceof Model && ! $user->exists)) {
            return null;
        }

        return $user->getAuthIdentifier();
    }

    private static function clean(array $metadata): array
    {
        $out = [];
        foreach ($metadata as $key => $value) {
            if (preg_match(self::SECRET_KEY, (string) $key)) {
                continue;
            }
            $out[$key] = match (true) {
                is_array($value) => self::clean($value),
                is_string($value) => Str::limit($value, 255),
                is_scalar($value), $value === null => $value,
                $value instanceof \BackedEnum => $value->value,
                default => get_debug_type($value),
            };
        }

        return $out;
    }
}
