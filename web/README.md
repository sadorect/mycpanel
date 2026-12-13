# web/ — mycpanel Laravel control plane

Laravel 13 + Livewire 4 + Flux, from the official Livewire starter kit (Fortify auth).
Requires PHP 8.4+ (this machine: use `php8.5`, the only build with SQLite/MySQL drivers).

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

## Domains

`/admin/domains`: enter a domain, owner, system user (suggested from the domain), PHP version (defaults to the newest installed; "None" for a static site) and optional web directory (`public` for Laravel). **Preview** shows exactly what the agent will do, the generated vhost and PHP-FPM pool, then **Create** queues a `CreateDomain` job. **Settings** on a live site switches the PHP version, turns PHP on/off or changes the web directory, again with a preview; the `UpdateDomain` job only updates the row once the agent has applied the change, so the table always shows what is live. Deleting asks for the domain to be typed and shows the agent's plan; deleting the system user and its files is opt-in and marked irreversible. Owners see their sites at `/sites`.

Jobs need a worker: `php8.5 artisan queue:work` (or Horizon/supervisor in production). Agent 4xx answers (invalid, conflict, config rejected) fail the job immediately with the reason shown on the page; agent downtime is retried. One system account never holds two owners' sites.

## Monitoring and services

`/admin/monitoring` shows CPU, memory, load, network, top processes and services. Each service row offers the actions its policy allows: start/stop/restart/reload, previewed first (config test, what goes offline). Stopping the web server, PHP-FPM or a database requires typing its name. SSH can only be reloaded, after `sshd -t`; the agent never controls itself. A failed action shows the config test output or the unit's last log lines.

**Live updates** use Laravel Reverb: with `BROADCAST_CONNECTION=reverb` and the `REVERB_*` settings, run `php8.5 artisan reverb:start` and `php8.5 artisan mycpanel:broadcast-monitoring`. The publisher reads the agent only while someone has the page open, and pushes a sample every few seconds on a private, admins-only channel. Without Reverb the page polls every 3 s; if pushes stop reaching a browser, the page says so and refreshes by itself every 10 s. `web/deploy/` has systemd units for the queue worker, scheduler, Reverb and the publisher. In production, put Reverb behind the same TLS proxy as the panel (`REVERB_SCHEME=https`).

## Alerts

`/admin/alerts` lists problems the panel noticed and is still seeing:
- every 5 minutes (`mycpanel:check-health` in the scheduler): the agent not answering (twice in a row), a filesystem holding `/`, the homes or the backups over 90% full (critical at 95%), an allowlisted service that failed or is stopped although enabled, an account over 90% of its disk limit;
- as they happen: a certificate whose renewal fails or that expires within 14 days (30 for uploaded ones, critical under 7), a failed backup (resolved by the next good one).

Each alert is e-mailed to the active admins, and to the owner when it is about their site or account: when it opens, when it becomes critical, every 24 hours while it lasts (`ALERTS_REMIND_HOURS`) and when it is resolved. Mail needs a real mailer in `.env` (`MAIL_MAILER=smtp` and `MAIL_*`); the page warns while it is `log`. `ALERTS_WEBHOOK_URL` also receives each event as JSON (`{"event":"alert.raised|escalated|reminder|resolved","alert":{...}}`), signed with `X-Mycpanel-Signature: sha256=HMAC` when `ALERTS_WEBHOOK_SECRET` is set. Thresholds: `ALERTS_DISK_WARN`, `ALERTS_DISK_CRITICAL`, `ALERTS_QUOTA_WARN`. Resolved alerts are kept 90 days.

## Firewall and fail2ban

`/admin/firewall` (agent `--firewall`, needs nftables) filters incoming traffic: only the ports the enabled features need (listed on the page, e.g. 80/443 for sites, 53 for DNS, the mail ports once mail is set up, webmail's port), the SSH ports (always open, read from `sshd_config`) and your own openings (port or range, TCP/UDP, optionally only from some addresses) get through. Blocked addresses reach nothing, SSH included; the page shows the address you are connecting from and warns before you block it. A change is applied at once and kept only when your browser's next request confirms it: if it cut you off, the agent puts the previous rules back after 2 minutes. Confirmed rules are loaded at boot. It will not filter while ufw or firewalld is enabled.

With fail2ban installed (`apt install fail2ban python3-systemd`), the same page bans addresses that keep failing to log in: SSH/SFTP, mail apps and webmail (once mail is set up) and this panel. Failures allowed, the time window, the ban length (or for ever), longer bans for repeat offenders, never-banned addresses; banned addresses are listed per jail with an Unban button. The panel's jail reads `storage/logs/auth-failures.log` (`FAILED_LOGIN_LOG`), which the panel appends to on every failed login or two-factor code; start the agent with `--panel-auth-log` pointing at it.

## Two-factor authentication for admins

Admins must set up two-factor authentication or a passkey: until they do, every page sends them to Settings → Security (`REQUIRE_ADMIN_2FA=false` turns this off). Site owners may use it but are not required to.

## Backups

`/backups` (owners: their own sites; admins: all) lists a site's backups on this server or off-site, makes one now, downloads the files archive or any database dump (streamed from the agent, any size), and restores. A restore first runs a check: the agent verifies the backup's checksums (downloading it from S3 if needed) and inspects the archive. You see what will be replaced, choose files, databases, mail (mailboxes, their mail, forwarders, filters, DKIM key) and/or DNS records, and type the domain to confirm. Mail and DNS are in every backup of a domain that has them, but are never restored unless chosen. Each database is dumped before it is replaced. The previous files are kept beside the site until the next restore, and a failure rolls everything back. Admins can delete backups.

`/admin/backups`: the S3 destination (AWS or any S3-compatible service; the agent writes, reads, lists and deletes a test object before saving, and never returns the secret), schedules (daily or weekly, one site or all, keep N, with or without databases) and every site's recent runs.

Backups and restores run on their own queue so they never hold up site changes. They need a dedicated worker, `php8.5 artisan queue:work backups --queue=backups --timeout=22000` (`web/deploy/mycpanel-queue-backups.service`), plus the scheduler. The agent needs `--backups`.

## Files

`/files` is a file manager for the home folder of each hosting account the user may manage (owners: their own; admins: all), exactly as SFTP shows it. Browse, edit text files (up to 2 MB; a file changed meanwhile is not overwritten), upload (limit `FILES_MAX_UPLOAD_MB`, default 512; PHP's `upload_max_filesize` and `post_max_size` must allow it, else the page uses PHP's lower limit and admins are told which settings to raise; files over the limit are refused in the browser before uploading), download, rename or move, copy, delete, change permissions, extract .zip/.tar/.tar.gz and compress to .zip/.tar.gz. Copy, delete, extract and compress run on the queue (the worker must run). The agent does everything as the account and never outside its home; it needs `--files`.

## Import from Virtualmin

`/admin/import` brings sites over from a Virtualmin backup: their files, MySQL/PostgreSQL databases and cron jobs. It takes one file per domain or the single-file form, as .tar.gz, .tar.bz2, .tar.zst or .zip. Upload it (limit `FILES_MAX_UPLOAD_MB`), or copy bigger backups as root to the agent's incoming folder shown on the page. The backup is analyzed first and nothing changes until you apply. You then pick each account's system user and owner, and choose which sites to import with their PHP version and web directory. Preview shows the exact steps. On import, `wp-config.php` and `.env` are pointed at the new databases, and cron jobs arrive disabled; enable them once DNS points here. Alias domains and a site's extra ServerAlias names become aliases of the site (untick to leave them out). A site's existing certificate can be installed with it, turning HTTPS on: it is ticked when browsers trust it and only offered when it is self-signed; it is never renewed here, so switch to Let's Encrypt once DNS points here. A failed import undoes itself. An applied one can be rolled back until its backup is removed. A site's mail comes along when mail is set up here: its mailboxes (passwords kept), their mail, forwarders and its own DKIM key. Its DNS zone can be hosted here, with the old server's addresses pointing to this one; nothing changes for visitors until the domain's name servers point here. Both can be unticked per site, and the result lists anything that could not come along (autoreplies, deliveries to programs). It runs on the backups queue and its worker; the agent needs `--imports`.

## Mail and DNS

An admin first sets this server's name servers (with glue addresses when they live inside a domain hosted here), its public addresses and any secondary servers, then sets up mail (host name, the site whose HTTPS certificate covers it, message size limit) on `/admin/mail-dns`. Owners and admins then use `/dns` to host a site domain's zone: edit its records, sign it with DNSSEC (the page shows the DS record for the registrar), or stop hosting it. The name server and mail records are maintained by the panel; a record of your own with the same name and type replaces one. `/mail` turns mail on for a site domain, creates mailboxes (the password is shown once; a new one needs a recently confirmed account password), sets quotas, shows usage, manages forwarders and the catch-all, lists the DNS records to publish, and checks public DNS. A site with mail cannot be deleted until its mail is removed; deleting a site removes its zone. The agent needs `--dns` and `--mail`.

## Spam, filters and vacation answers

With rspamd and Redis installed, **Spam filtering** on `/admin/mail-dns` scores every message: spam goes to the mailbox's Junk folder, very likely spam is refused, and greylisting asks doubtful senders to retry. The thresholds are set there. With Dovecot's Sieve plugin, each mailbox on `/mail` has **Filters**: rules on From, To/Cc, Subject or any header that move to a folder, forward, send a copy or delete, applied in order, plus a vacation answer with optional dates. With spam filtering on, **Sending limits** caps the recipients each hosting account sends to per hour, through its mailboxes or from its sites, shows what each sent this hour, and can stop an account sending (limit 0). Mail sent by sites from ACCOUNT@HOSTNAME is DKIM-signed with the host name's key; its records are listed there when the host name's DNS is elsewhere. With postsrsd installed, **Rewrite the sender of forwarded mail (SRS)** (on by default) lets forwarders and forwarding filters deliver to other providers without failing SPF. With Roundcube installed, **Offer webmail** serves it at `https://MAILHOST:2096/` (port adjustable; open it in the firewall); owners see the link on `/mail` and sign in with the full address. The page says what is missing when a feature cannot be offered.

## Domain aliases

**Aliases** on a live site (in `/admin/domains`) sets other domains that show the same site, one per line; `www.` is served with each. A name belongs to one site only. The change is previewed, then queued as an `UpdateAliases` job. With HTTPS, the certificate is extended to the aliases that already point here (HTTP validation) or whose DNS is hosted here (DNS validation). Aliases it does not cover are marked "no HTTPS" and redirect to `https://DOMAIN` over HTTP; run **HTTPS** again once their DNS points here. If the CA refuses, the aliases are still added and the old certificate stays. An uploaded certificate is not changed. An alias's own zone can be hosted on `/dns` by the site's owner. On `/mail`, **Receive mail for the aliases** makes the domain's mailboxes and forwarders answer at each alias too (info@ALIAS arrives in info@DOMAIN); the MX record each alias needs is published when its zone is hosted here, and listed otherwise.

## Resource limits

`/admin/limits` sets CPU (100% = one core), memory, process and disk limits per hosting account, or the defaults that accounts follow unless given their own (0 = no limit). Each change shows the agent's plan first. They cover the account's PHP, cron jobs and SSH/SFTP sessions; disk limits are enforced only when the home filesystem has user quotas on (the page says so otherwise, with the fix). Owners see their usage against the limits on **My sites**. The agent needs `--limits`.

## HTTPS

**HTTPS** on a live site (in `/admin/domains`) previews and then queues a `ConfigureHttps` job: the agent checks DNS, gets a Let's Encrypt certificate and switches the site to HTTPS with HTTP redirecting. HSTS is opt-in. The certificate can be validated over HTTP (the domain must point here, port 80 open) or over DNS (allows a wildcard certificate; the domain's zone hosted on this server and delegated to it, a CNAME from `_acme-challenge.DOMAIN` into a zone hosted here, or a Cloudflare or Route 53 account added under Mail & DNS settings, where you can also check which way a domain would be validated), or be uploaded (certificate with intermediates and an unencrypted key in PEM, checked in the preview and installed at once without the queue; never renewed here, so the panel warns 30 days ahead). "Also cover mail.DOMAIN" lets that domain's mail users connect to mail.DOMAIN with a matching certificate. The agent renews Let's Encrypt certificates itself; run the scheduler (`php8.5 artisan schedule:work`, or `schedule:run` from cron every minute) so the hourly `mycpanel:sync-certificates` shows expiry and renewal problems on the domains page and "My sites".

## Apps

**Apps** (sidebar, for owners and admins; agent flag `--apps`) keep processes running for a site: a Laravel queue worker, Horizon, Reverb (browsers connect to `wss://DOMAIN/app`) or Octane (serves the whole site instead of PHP-FPM), or your own app in Go, Rust, Node… that listens on `127.0.0.1:$PORT`. Give it a path (`/` for the whole site, `/api`…) and the web server passes those requests to it, WebSockets included. Each app runs as the site's account within its limits, is restarted if it exits, and shows its state, memory and output; a change is kept only if the app stays running, otherwise you see why. Restart queue workers after deploying new code. Environment variables are stored readable by root only. An app that crashes for good or keeps restarting raises an alert for its owner.

## PHP limits, database access and cron

The domain **Settings** dialog sets per-site PHP limits (memory, upload size, execution time, workers; 0 = default) and lists the loaded extensions. Each database has a **Logins & remote access** page (admins and the owner) for extra full or read-only logins and per-login remote IP allowlists; passwords are shown once, after confirming the account password. **Cron jobs** lists the jobs of the owner's accounts (the agent must run with `--cron`).

## SFTP

Admins turn SFTP on per hosting account in **SFTP access** (the agent must run with `--sftp`). Owners then see the `sftp` command on **My sites**, add their public keys and, if password logins are allowed, set a password (shown once, after confirming their panel password). Set `SFTP_HOST`/`SFTP_PORT` if the server is reached by a different name than `APP_URL`.

## Databases

`/admin/databases`: pick a server (only configured and reachable ones are offered), a hosting account (the system user of an active site) and a name; the database and its login are both called `<account>_<name>`. **Preview**, then **Create**: the generated password is shown once and stored nowhere, not even in Laravel. **Reset password** (admins, and owners on `/sites` for their own databases) asks for the account password if it was not confirmed recently. **Delete** asks for the name to be typed; a `DeleteDatabase` job (needs the queue worker) dumps the database on the server first, then drops it.

## Git deploy, staging, restore tests, Telegram, API and AI

These later features are described for users in the panel's own help
(`resources/docs/`, served at `/docs`): Git deploys (`deploy.md`), staging
copies (`staging.md`), restore tests (`backups.md`), Telegram alerts and the
outside heartbeat, and Explain this error (`admin-server.md`, `logs.md`), the
REST API and `mycpanel-mcp` (`api.md`). docs/ARCHITECTURE.md has how each one
works.

## Audit log

Append-only `audit_logs` table, viewable at `/admin/audit` (search by email/IP/detail, category, date range; "View activity" from the users page).

- **Auth:** login, logout, failed login (linked to the targeted account when it exists), lockout (one entry per throttle window), captcha failure, blocked login to a disabled account, password reset.
- **Security:** 2FA enabled/confirmed/disabled/failed, recovery codes regenerated, passkey added/removed, password changed in settings.
- **Accounts:** created, role changed (from/to), enabled/disabled, email changed, email verified, deleted. Recorded by a `User` observer, so changes from the CLI or tinker are caught too (actor shown as "guest / system").
- **Admin:** verification email and reset link sent.

Rules: entries can't be updated or deleted through the model; keys that look like secrets (`pass`, `token`, `secret`, `code`, `key`, `credential`) are dropped from metadata; actor/subject emails are snapshotted so entries survive account deletion. Writes fail open (a broken audit table never locks anyone out) but are reported, and the test suite fails if any write is swallowed. Entries older than `AUDIT_RETENTION_DAYS` (default 365) are pruned daily by `model:prune`, so the scheduler must run (`* * * * * php8.5 artisan schedule:run`).

## Tests
`php8.5 artisan test` — the agent is faked with `Http::fake`; captcha is off in `phpunit.xml` except in `CaptchaTest`.
