<?php

return [
    // Math captcha on login, register, forgot-password and reset-password.
    'captcha' => [
        'enabled' => (bool) env('CAPTCHA_ENABLED', true),
        'paths' => ['login', 'register', 'forgot-password', 'reset-password'],
    ],

    // What site owners are told to connect to for SFTP.
    'sftp' => [
        'host' => env('SFTP_HOST', parse_url((string) env('APP_URL', 'localhost'), PHP_URL_HOST) ?: 'localhost'),
        'port' => (int) env('SFTP_PORT', 22),
    ],

    'backups' => [
        // Queue connection for backup/restore jobs (see config/queue.php).
        'connection' => env('BACKUP_QUEUE_CONNECTION', 'backups'),
        'default_keep' => 7,
        // Owners may keep at most this many backups per site.
        'max_keep' => 60,
    ],

    // Queue connection for long jobs somebody waits for (see config/queue.php).
    'long_jobs' => [
        'connection' => env('LONG_QUEUE_CONNECTION', 'long'),
    ],

    'files' => [
        // Largest upload in the file manager. PHP must accept it too:
        // upload_max_filesize and post_max_size in the panel's php.ini.
        'max_upload_mb' => (int) env('FILES_MAX_UPLOAD_MB', 512),
        // Largest file opened in the editor (the agent's limit is 2 MB).
        'max_edit_bytes' => 2 * 1024 * 1024,
    ],

    'alerts' => [
        // Alerts are e-mailed to active admins (and to the owner, for their
        // sites and account) through the mailer in config/mail.php.
        'mail' => (bool) env('ALERTS_MAIL', true),
        // Optional: every alert event is also POSTed here as JSON, signed
        // with X-Mycpanel-Signature: sha256=HMAC(body, secret) when a secret is set.
        'webhook_url' => env('ALERTS_WEBHOOK_URL', ''),
        'webhook_secret' => env('ALERTS_WEBHOOK_SECRET', ''),
        // Repeat an alert this often while it stays open (0: only once).
        'remind_hours' => (int) env('ALERTS_REMIND_HOURS', 24),
        'disk_warn_percent' => (int) env('ALERTS_DISK_WARN', 90),
        'disk_critical_percent' => (int) env('ALERTS_DISK_CRITICAL', 95),
        'quota_warn_percent' => (int) env('ALERTS_QUOTA_WARN', 90),
        // Resolved alerts are removed after this many days.
        'retention_days' => 90,
    ],

    // Where browsers reach Reverb when not at the panel's own address
    // (which passes /app to it); empty values mean the panel's address.
    // the release (VERSION is written by scripts/build-release.sh)
    'version' => is_file(base_path('VERSION')) ? trim((string) file_get_contents(base_path('VERSION'))) : 'dev',

    'reverb_public' => [
        'host' => env('REVERB_PUBLIC_HOST'),
        'port' => env('REVERB_PUBLIC_PORT'),
        'scheme' => env('REVERB_PUBLIC_SCHEME'),
    ],

    'security' => [
        // Admins must set up two-factor authentication (or a passkey) before using the panel.
        'require_admin_2fa' => (bool) env('REQUIRE_ADMIN_2FA', true),
        // Failed logins, one line each, for fail2ban (the agent's --panel-auth-log).
        'failed_login_log' => env('FAILED_LOGIN_LOG', storage_path('logs/auth-failures.log')),
    ],

    'audit' => [
        // Entries older than this are removed by the daily `model:prune` run.
        'retention_days' => (int) env('AUDIT_RETENTION_DAYS', 365),
    ],
];
