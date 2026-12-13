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
- Git deploys with build commands and releases, staging copies of a site
  pushed back after a preview, one-click WordPress, redirects, protected
  folders, error pages, per-site logs and statistics.
- Monitoring, service control, logs, alerts by mail, webhook or Telegram, an
  outside heartbeat, weekly restore tests of backups, and an audit log.
- A REST API with tokens, and `mycpanel-mcp`, an MCP server that lets AI
  assistants use it.
- Optional "Explain this error" on logs, failed deploys and alerts, with an
  Anthropic API key or a claude-web Jobs API key.
- Self-update from signed releases, with automatic rollback.

## Status

Every roadmap step in docs/ARCHITECTURE.md is built and tested: by unit and
feature tests, against real services on a development machine, and by
installing a release into Debian and Ubuntu containers. **It has not yet run
on a real, internet-facing server**: Let's Encrypt itself, mail between
servers, DNS delegation and self-update over the network are untested there.
[docs/FIRST-INSTALL.md](docs/FIRST-INSTALL.md) is the checklist for that first
real install. Until it has been done, use a test server, not one that hosts
sites people rely on.

v0.2.1 is the first release to install with every roadmap step. v0.1.0
predates steps 27–32 (Git deploys, staging, Telegram alerts, restore tests,
the MCP server and Explain this error), and both v0.1.0 and v0.2.0 were
built with a panel archive only root could read, so their install stops at
`artisan`.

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

On a fresh Debian 13+ or Ubuntu 26.04+ server (the panel needs PHP 8.4), as root:

```
curl -fsSLO https://github.com/sadorect/mycpanel/releases/latest/download/install.sh
bash install.sh --hostname panel.example.com --admin-email you@example.com
```

It checks the server, asks which database servers sites get (MariaDB,
PostgreSQL, both or none; SQLite needs no server) and whether to host mail and
DNS, shows what it will install and asks once, then installs the packages for
the chosen features (or give them with `--features`, default
`sftp,cron,files,limits,backups,imports,apps,deploy,firewall,databases=mysql`; add
`mail`, `dns`, `databases=mysql+postgresql`), the agent and the panel from a
signed release, and turns on the firewall and automatic security updates.
The panel is at `https://HOSTNAME:8443/` (443 stays free for hosted sites)
with a Let's Encrypt certificate once the hostname points to the server, a
self-signed one until then. It prints a one-time link to set the first
administrator's password; the panel's **Setup** page lists what is left to do
(reverse DNS for mail, off-site backups, disk quotas...).

Updates: the panel's **Updates** page shows new releases (checked daily),
installs one with "Update now" or automatically if you turn that on, and goes
back to the previous version by itself if the new one does not work. Running
`install.sh` again also upgrades to the newest release with the same
settings (`--add-feature mail` adds features; `--acme-directory URL` tests
against Let's Encrypt staging until `--acme-directory letsencrypt`);
`--uninstall` removes the panel
and the agent but keeps sites, databases, mail and `/home`.

Releases: `scripts/release-key.sh` creates the signing key once; pushing a
tag `vX.Y.Z` makes CI test, build (`scripts/build-release.sh`), sign and
publish it. `scripts/test/install-test.sh` installs a release into a
Debian or Ubuntu container running systemd and checks the result.
