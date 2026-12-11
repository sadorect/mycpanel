<?php

namespace App\Audit;

/**
 * Appends one line per failed panel login, for fail2ban's mycpanel-panel
 * jail (the agent's --panel-auth-log points at this file):
 * "2026-12-11T10:00:00+00:00 mycpanel login failed from 203.0.113.9".
 * The offset matters: fail2ban reads it to know how old a failure is.
 */
class FailedLoginLog
{
    public static function record(?string $ip): void
    {
        $path = (string) config('mycpanel.security.failed_login_log');
        if ($path === '' || ! is_string($ip) || filter_var($ip, FILTER_VALIDATE_IP) === false) {
            return;
        }
        $line = now()->format('Y-m-d\TH:i:sP').' mycpanel login failed from '.$ip."\n";
        try {
            @mkdir(dirname($path), 0o755, true);
            file_put_contents($path, $line, FILE_APPEND | LOCK_EX);
        } catch (\Throwable $e) {
            report($e);
        }
    }
}
