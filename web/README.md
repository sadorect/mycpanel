# web/ — mycpanel Laravel control plane

Laravel 12 app. All host changes go through `App\Services\Agent\AgentClient`,
which talks to the Go agent (`../agent`) over a Unix socket. Laravel never
shells out or touches system files itself.

## Run locally

```
cp .env.example .env && php artisan key:generate
touch database/database.sqlite && php artisan migrate
# in another terminal: run the agent (see ../docs/ARCHITECTURE.md), then
AGENT_SOCKET=/tmp/a.sock php artisan serve
```

Note: the distro Composer here needs `composer install --no-security-blocking`
(it calls a PHP 8.4 function on PHP 8.2).

## Tests
`php artisan test` (the agent is faked with `Http::fake`).
