<?php

return [
    // Math captcha on login, register, forgot-password and reset-password.
    'captcha' => [
        'enabled' => (bool) env('CAPTCHA_ENABLED', true),
        'paths' => ['login', 'register', 'forgot-password', 'reset-password'],
    ],
];
