<?php

namespace App\Services\Ai;

/**
 * Removes secrets from error text before it leaves the server: private
 * keys, passwords and tokens in key=value form, credentials in URLs,
 * Authorization headers, .env-style lines and long random strings. What
 * is left is shown to the user as exactly what was sent.
 */
class Redactor
{
    public const MARK = '[removed]';

    private const SECRET_NAME = '[A-Za-z0-9_.-]*(?:pass(?:word|wd|phrase)?|pwd|secret|token|api[_-]?key|apikey|auth|credential|private[_-]?key|access[_-]?key|secret[_-]?key|session|cookie|salt|nonce|signature|dsn)[A-Za-z0-9_.-]*';

    /** @return array{0: string, 1: int} the text and how many values were removed */
    public function redact(string $text): array
    {
        $n = 0;
        $count = function (int $c) use (&$n) {
            $n += $c;
        };
        $m = self::MARK;

        // PEM blocks (private keys, certificates)
        $text = preg_replace('/-----BEGIN [A-Z0-9 ]+-----.*?(-----END [A-Z0-9 ]+-----|$)/s', '[key removed]', $text, -1, $c);
        $count($c);
        // credentials in URLs: scheme://user:pass@host
        $text = preg_replace('#\b([a-z][a-z0-9+.-]*://)[^/\s:@]*:[^/\s@]*@#i', '$1'.$m.'@', $text, -1, $c);
        $count($c);
        // Authorization headers and bearer tokens
        $text = preg_replace('/\b(Authorization|Proxy-Authorization)\s*[:=]\s*\S+(\s+\S+)?/i', '$1: '.$m, $text, -1, $c);
        $count($c);
        $text = preg_replace('/\b(Bearer|Basic)\s+[A-Za-z0-9._~+\/=-]{8,}/', '$1 '.$m, $text, -1, $c);
        $count($c);
        // WordPress: define('DB_PASSWORD', '...'), define('AUTH_KEY', '...')
        $text = preg_replace("/(define\\(\\s*['\"][A-Z0-9_]*(?:PASSWORD|KEY|SALT|SECRET|TOKEN)[A-Z0-9_]*['\"]\\s*,\\s*)(['\"]).*?\\2/i", '$1$2'.$m.'$2', $text, -1, $c);
        $count($c);
        // .env-style lines: NAME=value (all values: .env holds secrets)
        $text = preg_replace('/^(\s*(?:export\s+)?[A-Z][A-Z0-9_]*=)(?!\s*$).*$/m', '$1'.$m, $text, -1, $c);
        $count($c);
        // secret-looking names with a value: password=..., "api_key": "...", 'token' => '...', secret: ...
        // (not "using password: YES", and not a value removed already)
        $text = preg_replace_callback('/(["\']?\b'.self::SECRET_NAME.'\b["\']?\s*(?:=>|=|:)\s*)(?!\[removed\]|(?:YES|NO)\b)("[^"]*"|\'[^\']*\'|[^\s,;&)\]}"\']+)/i', function ($x) use (&$n, $m) {
            $n++;
            $q = in_array($x[2][0], ['"', "'"], true) ? $x[2][0] : '';

            return $x[1].$q.$m.$q;
        }, $text);
        // long random-looking strings (keys, tokens, hashes): letters and digits, 32+ characters
        $text = preg_replace_callback('/(?<![A-Za-z0-9+\/_=.-])[A-Za-z0-9+\/_=-]{32,}(?![A-Za-z0-9+\/_=-])/', function ($x) use (&$n, $m) {
            $s = $x[0];
            if (! preg_match('/[0-9]/', $s) || ! preg_match('/[A-Za-z]/', $s) || str_contains($s, '/') && preg_match('#^(/[A-Za-z0-9_.-]+)+$#', $s)) {
                return $s;
            }
            $n++;

            return $m;
        }, $text);

        return [$text, $n];
    }
}
