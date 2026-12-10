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

    'audit' => [
        // Entries older than this are removed by the daily `model:prune` run.
        'retention_days' => (int) env('AUDIT_RETENTION_DAYS', 365),
    ],
];
