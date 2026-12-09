# web/ — mycpanel Laravel control plane

Laravel 13 + Livewire 4 + Flux, from the official Livewire starter kit (Fortify auth).
Requires PHP 8.3+ (this machine: use `php8.5`, the only build with SQLite/MySQL drivers).

Host changes go through `App\Services\Agent\AgentClient`, which talks to the Go
agent (`../agent`) over a Unix socket. Laravel never shells out.

## Setup

```
cp .env.example .env
php8.5 /usr/bin/composer install
php8.5 artisan key:generate
touch database/database.sqlite && php8.5 artisan migrate
npm install && npm run build
php8.5 artisan mycpanel:make-admin you@example.com      # first admin
AGENT_SOCKET=/tmp/a.sock php8.5 artisan serve            # agent running separately
```

## Auth model (ported from the Node prototype)

| Prototype | Now |
|---|---|
| register → inactive → email activation link | register → Fortify email verification (the "activation" step; `verified` middleware) |
| `is_active` / admin activate-deactivate | `users.is_active` is an admin-only switch; disabled users cannot log in and are logged out on their next request |
| roles table (admin=1, user=2) | `users.role` enum (`admin`, `user`); not mass-assignable, self-registration is always `user` |
| login by email, username on account | login by email; unique lowercase `username` chosen at registration |
| math captcha on login/register/forgot/reset | `VerifyCaptcha` middleware (session-bound, single use); disable with `CAPTCHA_ENABLED=false` |
| username availability check, strength meter | live username hint (`/auth/username-available`, throttled; email is not checked to avoid enumeration) and an advisory strength meter |
| admin: list, activate/deactivate, role, resend activation, send reset | `/admin/users` (Livewire): search/filter, disable/enable, role, resend verification, mark verified, send reset link. Admins cannot change themselves, and the last active admin is protected |
| change password, profile | kit settings pages (plus 2FA and passkeys, which the prototype lacked) |

## Admin pages
`/admin/users`, `/admin/monitoring` (CPU, memory, load, network rates, services, top processes), `/admin/logs` (per-service journal viewer, filters, download). All admin-only and backed by the agent.

Not ported yet: auth audit log (login/reset/role-change events).

## Tests
`php8.5 artisan test` — the agent is faked with `Http::fake`; captcha is off in `phpunit.xml` except in `CaptchaTest`.
