<?php

return [
    // Math captcha on login, register, forgot-password and reset-password.
    'captcha' => [
        'enabled' => (bool) env('CAPTCHA_ENABLED', true),
        'paths' => ['login', 'register', 'forgot-password', 'reset-password'],
    ],

    'audit' => [
        // Entries older than this are removed by the daily `model:prune` run.
        'retention_days' => (int) env('AUDIT_RETENTION_DAYS', 365),
    ],
];
