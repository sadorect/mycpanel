# mycpanel

A web hosting control panel for a Linux server: sites with PHP, HTTPS,
databases, mail, DNS, backups and more, managed from the browser by
administrators and site owners.

It has two parts:

- **`web/`**: the panel, a Laravel 13 + Livewire app. It runs unprivileged
  and owns users, permissions, queues, the audit log and the UI. See
  [web/README.md](web/README.md) for setup and what each page does.
- **`agent/`**: `mycpanel-agent`, a Go program that runs as root and makes
  every change to the server: system users, web server and PHP-FPM
  configuration, certificates, databases, mail, DNS, the firewall. The
  panel talks to it over a Unix socket. It offers a fixed set of
  checked operations and no way to run arbitrary commands.

[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) explains the design, the
agent's API, how each feature works and was tested, and the roadmap.

## Features

- Sites on nginx or Apache, with PHP-FPM per account and per-site PHP
  settings, aliases, and HTTPS: Let's Encrypt over HTTP or DNS
  (wildcards; DNS hosted here, by CNAME, or at Cloudflare or Route 53),
  or uploaded certificates.
- MySQL/MariaDB and PostgreSQL databases.
- Mail: Postfix, Dovecot, DKIM, spam filtering (rspamd), filters and
  vacation replies, sending limits, Roundcube webmail.
- DNS hosting (BIND, DNSSEC).
- SFTP limited to each owner's home, cron jobs, a web file manager, and
  CPU, memory, process and disk limits.
- Backups (local and S3), including mail and DNS, and imports from
  Virtualmin.
- Firewall (nftables), fail2ban, two-factor authentication required for
  administrators.
- App processes: Laravel queue workers, Horizon, Reverb and Octane, and
  apps in Go, Rust, Node… run as services and served from a path of the
  site (WebSockets included).
- Monitoring, service control, logs, alerts by mail or webhook, and an
  audit log.

## Development

```
scripts/dev-up.sh     # the whole panel without root: agent in --sandbox mode, a dev CA, throwaway databases
```

Tests:

```
cd agent && go test ./...
cd web && php artisan test
```

Some agent tests run the real tools (Postfix, Dovecot, BIND, nftables,
fail2ban…) when they are available; see docs/ARCHITECTURE.md.

## Installing on a server

There is no installer yet (roadmap step 24). Until then, follow
`agent/deploy/mycpanel-agent.service` (the agent's flags and the packages
each feature needs), `web/deploy/` (queue workers, scheduler, Reverb) and
the setup steps in web/README.md.
