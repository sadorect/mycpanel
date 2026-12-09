<?php

namespace App\Support;

/**
 * Tiny session-bound arithmetic challenge. The answer lives only in the
 * server session and is single use: every verification attempt consumes it.
 */
class MathCaptcha
{
    private const KEY = 'captcha.answer';

    public static function challenge(): string
    {
        $a = random_int(1, 9);
        $b = random_int(1, 9);
        session()->put(self::KEY, $a + $b);

        return "{$a} + {$b}";
    }

    public static function verify(mixed $answer): bool
    {
        $expected = session()->pull(self::KEY);

        return $expected !== null
            && is_string($answer)
            && preg_match('/^\s*\d{1,3}\s*$/', $answer) === 1
            && (int) $answer === $expected;
    }
}
