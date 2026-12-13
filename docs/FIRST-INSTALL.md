# First install on a real server: checklist

mycpanel has not yet run on a real, internet-facing server. This checklist
is for that first run: what to prepare, how to install, and what to check,
feature by feature, so that each problem is found and written down.

## Where things stand

What has been tested, and how:

- **Unit and feature tests** for the agent (`go test ./...`) and the panel
  (`php artisan test`), run by CI on every push.
- **Real tools on a development machine**, where they are installed: Apache
  and PHP-FPM serving sites, MariaDB/MySQL and PostgreSQL
  (`scripts/test-db-servers.sh`), Postfix/Dovecot/opendkim configuration
  checks, BIND, nftables, fail2ban, and WordPress
  (`scripts/test/wordpress-test.sh`).
- **The whole panel against a sandboxed agent** (`scripts/dev-up.sh`), with
  the agent writing under a scratch folder instead of `/`, and certificates
  from a local test CA (`mycpanel-devca`) that really fetches HTTP-01 tokens.
- **The installer in containers**: `scripts/test/install-test.sh` installs a
  release into Debian 13 and Ubuntu 26.04 containers running systemd, with
  every feature installed, and checks that the services run, the panel and
  its WebSocket answer, a site serves PHP as its account, an app runs under
  systemd, the firewall and fail2ban are loaded, a second run upgrades in
  place and a tampered release is refused. It does not try databases, mail
  or DNS from outside, and the containers cannot reach Let's Encrypt, so the
  panel stays on its self-signed certificate.

Never exercised yet (this run is for these):

- Let's Encrypt itself: over HTTP-01 for the panel and sites, and over DNS-01
  for wildcards (hosted zone, CNAME delegation, Cloudflare, Route 53).
- Mail between servers on port 25, deliverability (SPF, DKIM, DMARC, reverse
  DNS), TLS with SNI on Postfix and Dovecot, and Roundcube.
- A DNS zone delegated from a registrar to this server, and DNSSEC with a DS
  record at the registrar.
- A real SFTP login into the jail, and disk quotas on a real filesystem.
- Backups to S3, restoring onto a server with other user ids, and the weekly
  restore test on real data.
- Self-update over the network from one published release to the next,
  including the automatic rollback.
- Telegram alerts, the outside heartbeat, Explain this error and
  `mycpanel-mcp` against a panel on the internet.

## 0. Before the server: a release with everything in it

**v0.2.1** is the first release to install with every roadmap step. v0.1.0
was built before steps 27–32, and v0.1.0 and v0.2.0 have a panel archive
only root can read (the install stops with "Could not open input file
.../web/artisan"). `install.sh` takes the latest release. Making a
release:

1. Set the version in `agent/internal/server/server.go` (`const Version`).
   The tag must match it.
2. Commit, then push the tag, for example `v0.2.1`. The Release workflow
   tests, builds, signs and publishes it. The `mycpanel-mcp` binaries are
   included.
3. Check that the release on GitHub has `install.sh`, both
   `mycpanel-agent-linux-*`, `mycpanel-web-VERSION.tar.gz`, the
   `mycpanel-mcp-*` binaries, `SHA256SUMS` and `SHA256SUMS.sig`.

Later, to test self-update (step 9), you need one more release after this
one, for example `v0.2.2`.

## 1. Prepare the server

- [ ] **A fresh VPS** running Debian 13 or Ubuntu 26.04 (the panel needs
      PHP 8.4, which these ship). Nothing else installed on it.
- [ ] **At least 2 GB of RAM**; 4 GB if mail is on, because rspamd and both
      database servers add up. Swap helps on small servers.
- [ ] **A public IPv4 address**, and IPv6 if the provider gives one.
- [ ] **A snapshot right after the server is created**, so you can go back
      to a clean server and install again.
- [ ] **Port 25**: many providers block outgoing port 25 by default. Ask
      for it to be opened if you will test mail.
- [ ] **Reverse DNS (PTR)** of the IP set to the mail hostname, for example
      `panel.example.com`. It is set at the provider, not in the panel.
- [ ] **DNS records at your registrar, before installing**:
  - `panel.example.com` → the server (A, and AAAA if it has IPv6). The
    panel gets its Let's Encrypt certificate only once this resolves.
  - A test site, for example `site1.example.com` → the server.
  - To test DNS hosting: a subdomain delegated to the server, for example
    NS records for `hosted.example.com` pointing to `panel.example.com`.
- [ ] **A second SSH session kept open** during the install. The installer
      turns on the firewall (SSH stays open on the ports in `sshd_config`)
      and fail2ban (five failed logins in ten minutes ban the address, with
      longer bans each time). Do not test wrong passwords from your own
      address.

## 2. Install

As root, with every feature on:

```
curl -fsSLO https://github.com/sadorect/mycpanel/releases/latest/download/install.sh
bash install.sh --hostname panel.example.com --admin-email you@example.com \
  --features sftp,cron,files,limits,backups,imports,apps,deploy,firewall,databases=mysql+postgresql,mail,dns
```

The default web server is nginx. To test Apache, add `--webserver apache`
(on a second install from the snapshot).

Optional: if you expect to install many times, Let's Encrypt's weekly limits
can run out. Then add
`--acme-directory https://acme-staging-v02.api.letsencrypt.org/directory`.
Staging certificates are not trusted by browsers. Once things work, rerun
`install.sh --acme-directory letsencrypt`, then get the panel's certificate
again on **Setup** and each site's on its HTTPS dialog.

- [ ] The installer lists what it will install, asks once, and finishes
      without errors. Its log is `/var/log/mycpanel/install.log`. If it
      stops half-way, fix the cause and run the same command again: it
      carries on over its own half-finished install.
- [ ] It prints a one-time link for the first administrator. Open it and set
      the password.
- [ ] `https://panel.example.com:8443/` has a Let's Encrypt certificate (the
      installer warns if the hostname did not resolve yet; then the panel
      tries again every 6 hours, or at once from **Setup**).
- [ ] `http://panel.example.com/` redirects to the panel.
- [ ] Two-factor authentication is required for the administrator. Set it up.
- [ ] **Setup** (`/admin/setup`): read every item and note what is left to
      do. Disk quotas are often off on the root filesystem of a VPS; the
      page says how to turn them on.

## 3. Sites, PHP, HTTPS

- [ ] **Sites**: create `site1.example.com` with a new owner account. The
      preview shows what will change; the site turns active.
- [ ] The site's welcome page loads over HTTP.
- [ ] **HTTPS** with Let's Encrypt over HTTP: the certificate is issued,
      with the redirect from HTTP and the `www` alias.
- [ ] **PHP**: change the version and a limit (`memory_limit`); a
      `phpinfo()` page shows the change. Remove the page afterwards.
- [ ] **WordPress**: install it on the site and sign in with the password
      shown once.
- [ ] **Aliases, redirects, protected folders, error pages** on the site.
- [ ] **Site logs and statistics** show requests.

## 4. Databases, files, SFTP, cron

- [ ] **Databases**: one MySQL/MariaDB and one PostgreSQL database; open
      them in the web UI and run a query.
- [ ] **Remote access** for a database from your own IP, and the database
      port opened for that IP on **Firewall** (it is not opened by itself);
      connect from your machine.
- [ ] **SFTP**: turn it on under **SFTP access** (`/admin/sftp`); log in as
      the owner with a key. The owner sees only their home and cannot leave
      it.
- [ ] **Files**: upload, edit, download and delete a file.
- [ ] **Cron**: a job that writes the date to a file every minute.
- [ ] **Resource limits**: with quotas on, an account over its disk limit
      cannot write more, and an alert opens at 90%.

## 5. Mail

- [ ] **Mail** on the site: create a mailbox. The DNS page or the mail page
      gives the SPF, DKIM and DMARC records; add them at the registrar (or
      they are already there if the zone is hosted here).
- [ ] Send from Roundcube to an outside address (Gmail, Outlook) and back.
- [ ] Mail-tester.com (or similar) scores the message; note what it reports.
- [ ] An IMAP client (Thunderbird, phone) connects over TLS without a
      certificate warning (the mail hostname must be covered by a site's
      certificate: see the mail settings).
- [ ] Spam: a GTUBE test message lands in Junk. A filter and a vacation
      reply work.

## 6. DNS and wildcard certificates

- [ ] **DNS**: host the delegated zone `hosted.example.com`. `dig` from
      outside answers with its records.
- [ ] **DNSSEC**: turn it on, put the DS record at the parent zone, and
      check with a DNSSEC validator (dnsviz.net).
- [ ] **Wildcard certificate** over DNS-01 for a hosted zone, and one by
      CNAME delegation or a DNS provider (Cloudflare or Route 53) for a
      domain whose DNS is elsewhere.

## 7. Apps, Git deploy, staging

- [ ] **Apps**: a Node or Go app served from a path of the site, including a
      WebSocket. Kill its process: it restarts, and an alert opens if it
      keeps failing.
- [ ] **Git deploy**: deploy a public repository (the Laravel preset), then
      a private one with the deploy key the page shows. A push webhook
      starts a deploy. A broken build is reported and the live site stays
      on the old release.
- [ ] **Staging**: make a staging copy of the WordPress site, change it,
      and push it back to the live site.

## 8. Backups, alerts, monitoring

- [ ] **Backups**: back up a site (files, databases, mail, DNS), download
      it, and restore it over a changed site.
- [ ] **Off-site backups**: S3 (or any S3-compatible storage) under
      **Backups** in admin. A backup appears in the bucket.
- [ ] **Restore test**: run it now from the backups page; it passes.
- [ ] **Alerts**: set up the mailer (`MAIL_*` in
      `/var/www/mycpanel/shared/.env`); stop a service (for example
      `systemctl stop postfix`) and get the alert by mail, then when it is
      resolved.
- [ ] **Telegram**: bot token on **Alerts**, connect under **Settings →
      Notifications**, and send a test message.
- [ ] **Outside heartbeat**: a healthchecks.io check; stop the panel's
      scheduler (`systemctl stop mycpanel-scheduler`) and get its alarm.
      Start it again.
- [ ] **Monitoring**: live numbers; restart a service from the page.
- [ ] **Firewall and fail2ban**: the firewall page lists the open ports;
      a ban from another address (not yours) shows up and can be lifted.

## 9. Updates

Needs a release newer than the installed one (step 0).

- [ ] **Updates** (`/admin/updates`) shows the new release; **Update now**
      installs it and the panel comes back on the new version.
- [ ] Rerunning `install.sh` upgrades too, with the same settings.
- [ ] Optional: a deliberately broken release is rolled back by itself.

## 10. AI and API

- [ ] **Explain this error** (`/admin/ai`): the claude-web URL and key, or an
      Anthropic key; **Check the key**; then Explain on an alert, a failed
      deploy and a PHP error in the site logs.
- [ ] **API tokens** (Settings → API tokens) and `mycpanel-mcp` from your
      own machine against `https://panel.example.com:8443`: list sites, get
      a site's status, start a backup (with a token that may write).
- [ ] **Import from Virtualmin**, if you have a Virtualmin backup to try.

## 11. Remove

- [ ] `bash install.sh --uninstall` removes the panel and the agent and
      keeps sites, databases, mail and `/home`. Sites keep serving.
- [ ] Then go back to the snapshot for the next run.

## When something fails

Write down the step, what you did and what you saw, and keep:

- `/var/log/mycpanel/install.log` (the installer)
- `journalctl -u mycpanel-agent` (the agent; every change it makes is
  audited there too)
- `/var/www/mycpanel/shared/storage/logs/laravel.log` (the panel)
- `journalctl -u mycpanel-queue -u mycpanel-scheduler` (queued jobs and
  scheduled checks)
- the panel's **Audit log** (`/admin/audit`) and **Logs** (`/admin/logs`)

Remove passwords, keys and tokens from anything you copy out.
