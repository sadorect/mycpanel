# mycpanel Architecture (Laravel control plane + Go host agent)

Status: roadmap steps 0–32 are built (see Roadmap). v0.2.1 is the
first release that installs with all of them (v0.1.0 predates steps 27–32;
v0.1.0 and v0.2.0 shipped a panel archive only root could read). Tested by unit and feature tests,
against real services on a development machine and by installing releases
into Debian 13 and Ubuntu 26.04 containers; not yet on a real,
internet-facing server: [FIRST-INSTALL.md](FIRST-INSTALL.md) is the
checklist for that.
The original Node/React prototype was retired after its auth and file
manager were ported (removed in step 22; it is in git history, and
`docs/PROJECT_BRIEF.md` is the original brief).

## Two halves

```
 Browser ──HTTPS──▶ Laravel (web/)  ──Unix socket, JSON──▶ mycpanel-agent (agent/)
                    unprivileged       peer-uid checked      root / narrow caps
                    UI, auth, RBAC,    closed op set         OS: users, vhosts,
                    queues, audit,     audit log             services, DBs, backups
                      │
                   SQLite (panel data, sessions, cache, queue)
```

- **Laravel** owns the domain model (accounts, domains, databases, jobs), UI,
  RBAC, queues/scheduling and a business-level audit trail. It runs as an
  unprivileged user.
- **Agent** owns every action that touches the host. It exposes typed
  operations only. There is no endpoint that runs an arbitrary command or path.

## Security rules for the agent

1. Transport is a Unix socket (mode 0660, group = web user's group). No TCP.
2. Caller identity is the kernel-verified peer uid (`SO_PEERCRED`) checked
   against `--allowed-uids`. Anything else gets 403 and an audit entry.
3. Every operation validates its inputs against an allowlist or strict pattern
   (e.g. systemd units come from `--services`). Arguments go to `exec` as
   argv elements, never through a shell.
4. Every call writes one JSON audit line (op, args, peer uid, result).
5. Mutating operations (later phases) must support dry-run and be idempotent so
   Laravel queue retries are safe.
6. Run under systemd with hardening (`agent/deploy/mycpanel-agent.service`).
   Test destructive operations in a VM or container, not on a dev machine.

## Agent API (v1, implemented)

| Method/Path | Purpose |
|---|---|
| `GET /v1/health` | liveness and version |
| `GET /v1/system/info` | hostname, OS, kernel, CPUs, uptime, load, memory, disks (from `/proc`) |
| `GET /v1/system/metrics` | CPU % (sampled over ~300 ms), load, memory, uptime, per-interface byte counters |
| `GET /v1/system/processes?sort=cpu\|mem\|pid\|name&limit=1..200` | name, pid, uid, state, threads, RSS, CPU %. **Command lines are never exposed** (they often contain credentials) |
| `GET /v1/services` | `systemctl is-active` for every allowlisted unit |
| `GET /v1/services/{name}` | the same for one unit |
| `GET /v1/services/{name}/logs?lines=1..500&priority=0..7&grep=` | `journalctl` tail for an allowlisted unit; `grep` is a case-insensitive filter applied by the agent and never reaches the command line |

| `GET /v1/domains` | sites the agent manages (from its ownership records) |
| `POST /v1/domains` `{"domain","user","php","web_dir","blank_page","dry_run"}` | create a site: system user (no shell), docroot, optional PHP-FPM pool, log rotation, vhost, config tests, reloads. `php` is `""` (static) or an installed version; `web_dir` is a folder inside `public_html` such as `public` (Laravel). Dry run returns the plan, rendered vhost and pool. Repeating a satisfied request returns `unchanged` |
| `POST /v1/domains/update` `{"domain","php","web_dir","dry_run"}` | change a live site's PHP version (or turn PHP on/off) and web directory; the full desired state is sent. Rolled back as a whole if any test fails, so the site stays up on its old settings |
| `POST /v1/domains/aliases` `{"domain","aliases","dry_run"}` | replace a site's aliases (bare domains, each served with its `www.`); a name another site serves is refused (409), as is removing an alias whose DNS zone is hosted here. With a Let's Encrypt certificate it is extended to the aliases it can cover; if the CA refuses, the aliases are still served (a note says so) |
| `POST /v1/domains/https` `{"domain","enable","hsts","www","mail","method","wildcard","cert","key","dry_run"}` | enable/disable HTTPS: `method` `http-01` (DNS preflight, challenge alias), `dns-01` (zone hosted here; `wildcard` adds `*.domain`) or `upload` (`cert` with its chain and `key` in PEM, checked; the key is never audited); `mail` also covers `mail.domain`; HTTPS vhost, test, reload; rolled back as a whole on failure (the previous certificate restored). `GET /v1/domains` includes each site's `https` state and installed `cert` (names, issuer, expiry, renewal error) |
| `GET /v1/sftp` | hosting accounts with SFTP state, password set or not, key fingerprints; whether password logins are allowed |
| `POST /v1/sftp/enable` / `disable` `{"user","dry_run"}` | grant (group membership, sshd drop-in tested before reload, chroot-ready home) or revoke (and end open sessions) |
| `POST /v1/sftp/password` `{"user"}` | generate and set a login password (via `chpasswd` stdin), returned once; never audited |
| `POST /v1/sftp/keys` `{"user","add":[lines],"remove":[fingerprints]}` | validated public keys; options such as `command=` refused |
| `POST /v1/domains/update` `php_settings` | `{"memory_mb","upload_mb","max_execution_sec","max_children"}`; omitted keeps the current limits, all zero restores the defaults |
| `POST /v1/databases/logins` `{"engine","name","login","read_only","dry_run"}` | add a login to a database (full, or read-only); password returned once. `/v1/databases/logins/delete` removes one (objects it created go to the main login) |
| `POST /v1/databases/hosts` `{"engine","name","login","hosts","dry_run"}` | remote addresses allowed for a login (empty = local only). MySQL: one account per address, so a new password is generated and returned once; PostgreSQL: `mycpanel_hba.conf`, password unchanged. `/v1/databases/password` takes `login` too |
| `GET /v1/cron?user=` / `POST /v1/cron` `{"user","jobs","dry_run"}` | an account's cron jobs (`schedule`, `command`, `timeout_min`, `allow_overlap`, `enabled`); POST replaces the list, new jobs get an id |
| `GET /v1/files?user=&path=` | one folder of the account's home (`/` = the home): name, type (dir, file, link with its text and target type), size, mode, mtime (ns); dirs first, at most 5000 |
| `GET /v1/files/stat?user=&path=` | one entry (links followed inside the home) |
| `GET /v1/files/read?user=&path=&max=` | streams a regular file (`X-Mtime` header); `max` refuses bigger files |
| `POST /v1/files/write?user=&path=&overwrite=&expect_mtime=` | body (`application/octet-stream`, up to 16 GB) becomes the file, atomically (temporary file + rename), keeping an existing file's mode; refused if it exists without `overwrite`, or changed since `expect_mtime` |
| `POST /v1/files/op` `{"user","op","path","paths","to","mode","overwrite"}` | `mkdir`, `rename` (move), `copy` (trees, links as links), `delete` (`paths`, links removed not followed), `chmod` (0000-0777 only), `extract` (.zip/.tar/.tar.gz into `to`), `compress` (`paths` into a new .zip/.tar.gz) |
| `GET /v1/imports[?id=]` | Virtualmin imports (newest first) with the backups waiting in the incoming folder and its path; with `id`, one import with its analysis, result and journal |
| `POST /v1/imports/upload?name=` | body (`application/octet-stream`, up to 200 GB) is stored as a new import |
| `POST /v1/imports/adopt` `{"name"}` | moves a backup from the incoming folder into a new import (same filesystem: a rename) |
| `POST /v1/imports/analyze` `{"id"}` | reads the whole backup and stores the plan: accounts, sites (server, sub-server, subdomain, alias), proposed system users and database names, files, databases, certificates, cron jobs, notes on what is not carried over |
| `POST /v1/imports/apply` `{"id","accounts":[{"virtualmin_user","user"}],"domains":[{"domain","import","php","web_dir"}],"dry_run"}` | carries out the plan (dry run: the steps); journaled, and undone completely if any step fails (the import is then ready to apply again) |
| `POST /v1/imports/rollback` `{"id"}` / `/v1/imports/delete` `{"id"}` | undo an applied import from its journal / remove the import's files (an applied import can then no longer be rolled back) |
| `GET /v1/dns` | DNS settings, whether they are complete (`configured`), the zones (domain, owner, DNSSEC, serial, record count) and the record types |
| `GET /v1/dns/zone?domain=` | one zone: custom records (with ids), managed records (`managed`: `nameservers` or `mail`), name servers, DS records for the registrar (or why there are none yet) |
| `POST /v1/dns/zones` `{"domain","dnssec","dry_run"}` / `/v1/dns/zones/delete` `{"domain","dry_run"}` | serve a site domain's zone (default records: the site's addresses at `@` and `www`) / stop serving it (files moved aside, newest 5 kept) |
| `POST /v1/dns/records` `{"domain","records","dry_run"}` | replace a zone's custom records (A, AAAA, CNAME, MX, TXT, SRV, CAA, NS; at most 500); a record with the same name and type as a managed one replaces it |
| `POST /v1/dns/dnssec` `{"domain","enable","dry_run"}` | sign a zone with BIND's default policy / move it to `insecure` (keys kept until the DS record is gone) |
| `GET /v1/dns/providers` | DNS provider accounts for DNS-01 (no secrets) |
| `POST /v1/dns/providers/add` `{"kind":"cloudflare"|"route53","name","token","access_key","secret_key"}` | checks the credentials with the provider, then stores them |
| `POST /v1/dns/providers/remove` `{"id"}` | forgets an account |
| `GET /v1/dns/route?domain=` | how the DNS-01 challenge of a domain would be published, or why it cannot be |
| `GET /v1/firewall` | firewall settings, the openings the features need, whether it filters, a pending change, fail2ban jails with banned addresses |
| `POST /v1/firewall` `{"settings":{"enabled","rules":[{"port","proto","from","note"}],"blocked"},"dry_run"}` | applies live and returns a token; rolled back after 2 minutes unless confirmed (turning it off is immediate) |
| `POST /v1/firewall/confirm` `{"token"}` | keeps a pending change and loads it at boot |
| `GET /v1/apps?domain=&user=` | a site's (or account's, or all) apps with their systemd state: active/sub state, pid, restarts, since, memory |
| `POST /v1/apps` `{"domain","name","kind","command","dir","path","env","memory_mb","enabled","dry_run"}` | creates or changes an app and (re)starts it; kept only if it stays running (otherwise rolled back, with its last output in the error). The audit log gets variable names, not values |
| `POST /v1/apps/action` `{"domain","name","action"}` | start, stop (also at boot) or restart |
| `POST /v1/apps/delete` `{"domain","name","dry_run"}` | gives its path back to the site, then stops and removes the service |
| `GET /v1/apps/logs?domain=&name=&lines=` | the app's last lines in the journal |
| `GET /v1/panel` · `POST /v1/panel/certificate` | the panel's own address and certificate; get Let's Encrypt's now |
| `POST /v1/domains/rules` | a site's preferred host, redirects, protected folders (passwords hashed, never logged) and error pages |
| `GET /v1/sites/logs` | the last lines of a site's access, error, PHP error or slow log, optionally filtered |
| `GET /v1/sites/stats` | a site's visitor statistics per day for up to 90 days, from its access logs |
| `POST /v1/wordpress/install` | installs the current WordPress into an empty PHP site with a given database; returns the admin password once |
| `GET /v1/accounts/kept` | system users mycpanel created whose last site was deleted without them (still on the server, no site) |
| `POST /v1/accounts/delete` | deletes such a kept account and its home (irreversible); refused for any other account, or while something (a database) still uses it |
| `POST /v1/databases/query` | runs SQL in a database as a temporary login with the database's own rights (the database web UI) |
| `GET /v1/update` | installed and latest version, settings, the last update (`--updates`) |
| `POST /v1/update/check` · `/v1/update/settings` · `/v1/update/apply` | look for releases now; automatic updates and channel; download, check and install a release |
| `POST /v1/firewall/fail2ban` `{"settings":{"enabled","max_retry","find_min","ban_min","ignore_ips","escalating"},"dry_run"}` | writes the jails, tests them, reloads fail2ban |
| `POST /v1/firewall/unban` `{"address"}` | lifts a ban in every jail |
| `POST /v1/dns/settings` `{"settings":{"nameservers":[{"host","ipv4","ipv6"}],"ipv4","ipv6","secondaries","hostmaster","ttl"},"dry_run"}` | server-wide settings; every zone is rewritten (all restored on failure) |
| `GET /v1/mail` | mail setup (host name, certificate site, size limit), Dovecot version, mail domains with counts |
| `GET /v1/mail/domain?domain=` / `GET /v1/mail/check?domain=` | one mail domain: mailboxes with usage, aliases, the DNS records it needs, whether its zone is hosted here / MX, SPF, DKIM, DMARC and reverse DNS as public DNS answers |
| `POST /v1/mail/setup` `{"hostname","cert_domain","size_limit_mb","spam","srs","webmail","dry_run"}` / `/v1/mail/teardown` | configure Postfix, Dovecot and OpenDKIM (original `main.cf` values recorded) / undo it (refused while mail domains exist). `spam` `{"enabled","greylisting","junk_score","reject_score"}` turns rspamd on or off, `srs` sender rewriting, `webmail` `{"enabled","port"}` Roundcube (left out: kept). `GET /v1/mail` says whether spam filtering (`spam_available`, `spam_problem`), Sieve (`sieve_available`) and webmail (`webmail_available`, `webmail_problem`, `webmail_url`) can be offered |
| `POST /v1/mail/domains` `{"domain","dry_run"}` / `/v1/mail/domains/delete` | turn mail on for a site domain (DKIM key, records published into a hosted zone) / off (refused while mailboxes exist) |
| `POST /v1/mail/mailboxes` `{"domain","local","quota_mb","password","dry_run"}` | create a mailbox; a generated password is returned once (never logged). `/update` (quota), `/password` (new password returned once), `/delete` (the mail goes too; refused while a forwarder points at it) |
| `POST /v1/mail/alias-domains` `{"domain","enabled","dry_run"}` | the site's aliases receive mail for the domain's mailboxes and forwarders (or stop); `GET /v1/mail/domain` shows `site_aliases`, `alias_mail` and the records each alias needs (`alias_zones`) |
| `POST /v1/mail/aliases` `{"domain","aliases":[{"local","to"}],"dry_run"}` | replace a domain's forwarders; `local: "*"` is the catch-all |
| `POST /v1/mail/filters` `{"domain","local","filters":[{"field","header","match","value","action","target"}],"vacation":{"enabled","subject","body","start","end","days"},"dry_run"}` | replace a mailbox's Sieve filters (from/to/subject/header; contains/is/not_contains; move/forward/copy/discard) and vacation answer; the generated script is compiled with `sievec` before it is written |
| `POST /v1/mail/limits` `{"default_per_hour","accounts":{"USER":n},"dry_run"}` / `GET /v1/mail/sending` | sending limits per hosting account (recipients per hour; 0 = may not send; needs spam filtering) / each account's limit and recipients this hour (from Redis) |
| `GET /v1/limits?user=` | defaults, whether disk quotas are enforced (and why not), and each account's limits (`custom` or following the defaults) with usage: disk bytes/files (from the quota system, or the last scan), memory, processes and total CPU time of its slices |
| `POST /v1/limits` `{"user","custom","limits":{"cpu_percent","memory_mb","tasks","disk_mb"},"dry_run"}` | set an account's limits (0 = no limit); `custom:false` returns it to the defaults |
| `POST /v1/limits/defaults` `{"limits","dry_run"}` | change the defaults and apply them to every account that follows them (all restored on failure) |
| `POST /v1/limits/scan` | measure disk use now (when quotas are off) |
| `GET /v1/backups?domain=&destination=` | complete backups of a site at `local` or `s3`, newest first (manifests: files and database dumps with sizes and SHA-256) |
| `POST /v1/backups` `{"domain","destination","databases","keep","skip_files","skip_mail","skip_dns","dry_run"}` | back up a site: files archived as the site's user (logs excluded), the owner's databases dumped (`databases: null` = all, `[]` = none), stored, then the newest `keep` kept |
| `POST /v1/backups/restore` `{"domain","id","destination","files","databases","mail","dns","dry_run"}` | verify checksums (downloading from S3 first), check the archive, then restore files and/or databases; the dry run returns the plan and numbers |
| `POST /v1/backups/copy` `{"from","to","files","keep_files","databases":[{"engine","from","to"}],"hosts":[{"from","to"}],"dry_run"}` | copy a site's files and databases over another site of the same account, like a restore (staging copies, step 28) |
| `POST /v1/backups/verify` `{"domain","destination","id"}` | restore test of a backup (the newest when `id` is empty) into a scratch folder and scratch databases, removed afterwards; returns each check |
| `POST /v1/backups/delete` | delete one backup |
| `GET/POST /v1/backups/destinations` | the S3 destination (secret never returned); saving tests write/read/list/delete first; `{"remove":true}` removes it |
| `GET /v1/backups/download?domain=&id=&destination=&file=` | streams one file of a backup (`application/octet-stream`, Content-Length from the manifest; only files listed in the manifest) |
| `GET /v1/services/details` | installed allowlisted units: state, since, main PID, memory, enabled, and the actions their policy allows (reload only where systemd says the unit can) |
| `POST /v1/services/action` `{"name","action","dry_run"}` | start/stop/restart/reload: config test first (`nginx -t`, `apache2ctl configtest`, `php-fpmX.Y -t`, `sshd -t`), then systemctl, then a check that the unit reached the expected state; failures return the test output (422) or the last journal lines (500). The preview lists what goes offline |
| `GET /v1/php` | installed PHP-FPM versions (`/etc/php/X.Y/fpm`), oldest first |
| `GET /v1/databases/engines` | configured database servers, their versions, or why they do not answer |
| `GET /v1/databases` | managed databases with owner and current size (approximate for InnoDB) |
| `POST /v1/databases` `{"engine","owner","name","password","dry_run"}` | create database + login `name` (must be `<owner>_...`, owner must be the system user of a mycpanel site). The password is generated when empty and returned **once**; it is never stored or logged |
| `POST /v1/databases/password` `{"engine","name","password"}` | set a new password (generated when empty), returned once |
| `POST /v1/databases/delete` `{"engine","name","dry_run"}` | dump, then drop database and login; retry-safe |

Errors from the database server itself (down, refused) are 502 with its message in `detail` (passwords scrubbed).
| `POST /v1/domains/delete` `{"domain","remove_user","dry_run"}` | back up and remove the vhost, test, reload; files kept unless `remove_user` and no other site uses that account (then the account and home go, as the last, irreversible step) |

Domain management is enabled with `--webserver nginx|apache` (`--home-base`, `--state-dir` adjust paths; `--web-group` (default `www-data`) is given access to PHP sockets; `--php-max-children` is the default cap on PHP workers per site (sites can override it); `--sandbox DIR` for development). Write requests must be `application/json`, at most 64 KiB, with no unknown fields; 409 means a conflict with something mycpanel did not create, 422 means the web server rejected the config (its own output is returned and the change was rolled back).

Errors are `{"error": "..."}`: 400 (bad or malformed parameters; unparseable query strings are rejected, not ignored), 403 (peer or unit not allowed), 504 (journal read timed out; the limit is 20 s because cold reads of a multi-GB journal are slow), 500 (internal, detail only in the audit log, including the tool's stderr).

The agent needs to read `/proc` (do not set `ProtectProc=invisible`) and the journal (run as root, or add the user to `systemd-journal`).

Try it:
```
cd agent && make build
./bin/mycpanel-agent --socket /tmp/a.sock --allowed-uids $(id -u) --audit-log -
curl --unix-socket /tmp/a.sock http://a/v1/system/info
```

## Write operations (from step 4)

Every operation that changes the host follows the same pattern, implemented
once in `agent/internal/mutate`:

1. **Validate** every input against a strict pattern (domain names per RFC 1123,
   Linux usernames, reserved names refused). Requests are JSON with a 64 KiB
   limit and unknown fields rejected.
2. **Plan**: compute an ordered list of steps without touching anything. Each
   step has a description, a `Do` and, where possible, an `Undo`.
3. **Dry run**: `"dry_run": true` returns the plan (step list and the rendered
   config) and stops. Laravel shows this as a preview before anything happens.
4. **Apply**: run the steps in order. If a step fails, the completed steps are
   undone in reverse order and the error says what was rolled back.
5. **Verify inside the plan**: the web server's own config test
   (`nginx -t` / `apache2ctl configtest`) is a step, before the reload step, so
   a bad config is rolled back before it ever goes live.
6. **Idempotent and serialised**: repeating a request that is already satisfied
   returns `unchanged`; a conflicting request returns 409. One mutation runs at
   a time (a global lock), so two admins cannot interleave config edits.
7. **Irreversible steps last**: anything that cannot be undone (deleting a
   home directory) runs only after everything else, including the reload, has
   succeeded, and only when explicitly requested.

The agent keeps its own record of what it created
(`/var/lib/mycpanel/domains/<domain>.json`) and only ever modifies or deletes
things that record says it owns. It never edits a config it did not write.

### What a site gets (step 4 + 4b)

- **Isolation**: one system user per owner, no login shell, home `0711`.
  PHP runs in a per-site PHP-FPM pool *as that user*, with `open_basedir`
  limited to the home directory and private `tmp` for uploads and sessions.
  One account never holds two panel users' sites.
- **PHP-FPM pool** (`/etc/mycpanel/php-fpm/X.Y/<user>.d/<domain>.conf`,
  one per site since step 8 so each site has its own limits, inside the
  account's own FPM master since step 11, see "Resource limits"; older
  layouts are migrated at agent start, in plans that restore the old
  layout on failure): `pm = ondemand` (no idle workers, so hundreds of small
  sites cost almost no memory), `max_children` cap, workers recycled every
  500 requests, slow log after 5 s, errors to the site's log folder, OPcache
  on, larger realpath cache. Per-site limits (defaults in brackets):
  `memory_limit` [256 MB, hard: `php_admin_value`], `upload_max_filesize`
  [64 MB] with `post_max_size` 8 MB above it and the web server's request
  body limit equal to that, `max_execution_time` [60 s; the app may change
  it] with `request_terminate_timeout` and the proxy/FastCGI timeout 30 s
  above it (a slow script gets PHP's error rather than a 504), and
  `max_children` [`--php-max-children`]. Per-site pools do not add idle
  cost (ondemand); the account's total CPU/memory is capped by its slice.
  Checked with `php-fpm -t -y <account master>` before reload; the
  master is reloaded (or started) before the web server so the socket
  exists first.
- **Vhost**: gzip/deflate for text including HTML, 30-day caching for static
  assets, dotfiles (`.env`, `.git`) refused, `try_files` / `FallbackResource`
  front-controller routing for PHP apps. Hidden folders are refused as a
  whole (nginx: that rule comes before the one for static files). Links are
  followed only to files of the same owner (`disable_symlinks
  if_not_owner`, `SymLinksIfOwnerMatch`). `.htaccess` is off: Apache applies
  it as the user that serves every account. An administrator can turn
  it on for one site (`Record.Htaccess`, `/v1/domains/htaccess`), which
  trusts that site's owner with every account. At start the agent
  rewrites site configurations an older version wrote (`RefreshSites`), as
  one change that is put back if a test fails. Static sites refuse `.php` outright, so source
  can never be served as text; Apache PHP sites are refused unless
  `mod_proxy_fcgi` is loaded, for the same reason.
- **Logs**: `/var/log/mycpanel/sites/<domain>/` (root's folder, mode 0750,
  the account's group may read): the web server and the PHP-FPM masters open
  logs as root, so no account may be able to change a folder on the way.
  Rotated daily or at 100 MB, 14 kept, compressed, `copytruncate` so no
  reloads (`/etc/logrotate.d/mycpanel-site.logs`). `~/logs` holds the
  account's own output (cron); `/etc/logrotate.d/mycpanel-<user>` rotates it
  with `su` as the owner.
- **Backups** of removed configs are kept, newest 5 per domain.

Verified for real (not only in tests): the generated Apache vhost and pool,
run by a real Apache and PHP-FPM 8.3 as an unprivileged user, served PHP,
routed `/users/42` to `index.php`, refused `.env` and a static site's `.php`
without leaking source, confined scripts by `open_basedir`, gzipped HTML and
sent cache headers. `apache2 -t`, both installed `php-fpm -t` and
`logrotate -d` accept the templates in the test suite. The nginx template is
covered by unit tests only until nginx is installed on a test machine.

### HTTPS (step 6)

- **ACME client in the agent** (`internal/certs`, `golang.org/x/crypto/acme`):
  no certbot. One ECDSA account key; ECDSA P-256 certificate keys; files
  written atomically under `/var/lib/mycpanel/certs/live/<domain>` (0700).
  Challenges are served from `/var/lib/mycpanel/acme-webroot`, aliased at
  `/.well-known/acme-challenge/` in **every** vhost, so issuance works the
  same for static, PHP and front-controller sites and owners cannot break it.
- **Preflight**: the domain must resolve (no request reaches the CA
  otherwise, because the CA rate-limits failures); `www.` is included only if
  it resolves; a note if DNS points elsewhere (fine behind NAT).
- **Vhost**: port 80 serves challenges and 301-redirects everything else
  (path and query kept); 443 with TLS 1.2/1.3 and forward-secret AEAD ciphers
  (Mozilla intermediate), no session tickets, HTTP/2 (`http2 on` on nginx
  1.25.1+, `listen ... http2` before; `Protocols h2` on Apache), optional HSTS
  (two years; on nginx repeated in the static-asset location because a
  location's `add_header` replaces the server's). Apache needs `mod_ssl`
  (and `mod_headers` for HSTS): checked before anything changes.
- **Renewal**: the agent checks every 12 h (first 1 min after start) and
  renews once a third of the lifetime remains (30 days for 90-day
  certificates; adapts as CAs shorten lifetimes), then reloads the web
  server. Failures are stored on the site, audited, retried next run.
  Laravel's hourly `mycpanel:sync-certificates` shows days left and renewal
  errors, and audits `certificate.attention` (once a day) under 14 days.
- Deleting a site removes its certificate (otherwise renewal would keep
  asking the CA for a dead site); disabling HTTPS restores the HTTP vhost.

Verified end to end with `mycpanel-devca` (a small ACME CA in this repo,
`internal/certs/acmetest`, which really fetches HTTP-01 tokens): agent →
CA → real Apache serving the challenge → certificate installed → HTTPS
over HTTP/2 with a verified chain, HSTS, redirect with path and query,
challenge path still reachable, TLS 1.2 with an ECDHE-GCM cipher → the
renewal loop replaced the certificate on its own → deletion removed it.
Not yet exercised against Let's Encrypt itself: see
[FIRST-INSTALL.md](FIRST-INSTALL.md) (staging with `--acme-directory`, back
with `--acme-directory letsencrypt`).

### Certificates beyond HTTP-01 (step 14)

- **DNS-01**: when a site's zone is hosted here, the agent publishes the
  `_acme-challenge` TXT records as managed records of the zone (in memory
  only, TTL 60), reloads it, waits until this server's BIND and every name
  server answer with them (glue addresses or their public addresses, port
  53), lets the CA check, and removes them again. Wildcards (`*.domain`,
  which also cover `www.` and `mail.`) and servers without an open port 80
  work this way; renewal uses the same method. The preview warns when the
  public NS records do not delegate the domain to this server's name
  servers.
- **DNS elsewhere (step 19)**: the `dnsprov` package routes each challenge
  name, the first match winning:
  1. a zone hosted here (as above);
  2. a CNAME from `_acme-challenge.DOMAIN` to a name in a zone hosted
     here whose first label is `_acme-challenge` (so a CNAME cannot add
     records beside arbitrary names); the TXT goes there;
  3. a stored provider account whose API holds the domain's zone (tried
     for the name and each parent): Cloudflare (API token, v4 API) or
     Route 53 (IAM access key, REST API 2013-04-01 signed with SigV4,
     public zones only).

  Every name is routed before anything is published, so an unroutable
  name publishes nothing. Provider records are TXT with TTL 60, replaced
  (stale challenge values removed) and deleted after the CA's check; the
  agent then waits until each of the zone's public name servers answers.
  Accounts live in `/var/lib/mycpanel/dns-providers.json` (0600). The
  provider must accept the credentials before they are stored, and
  listings and the audit log never carry secrets (access keys are shown
  masked). The HTTPS preview notes which route a name takes; aliases
  without a route are left out of the certificate with the reason. This
  works without `--dns` too (providers only). Tested against fake
  Cloudflare and Route 53 APIs (signatures checked) and fake lookups:
  routing, wildcards sharing a record, stale-record cleanup, cleanup after
  issue, refusal before any write.
- **Uploads**: certificate (with intermediates, in any order) and key in
  PEM. The key must match, be unencrypted, RSA of 2048 bits or more or
  ECDSA (Ed25519 refused: browsers do not support it); the certificate
  must be valid now and cover the domain; the chain is put in order and the
  root left out. Notes, not refusals: no publicly trusted chain, under 30
  days left, `www.`/`mail.` not covered. Uploaded certificates are never
  renewed by the agent; the panel warns 30 days ahead instead of 14.
  Laravel installs uploads directly (no queue), so the key is stored only
  in the agent's certificate directory.
- **Mail host names per domain (SNI)**: when a site's certificate covers
  `mail.DOMAIN`, Postfix (`tls_server_sni_maps`, an indexed table built with
  `postmap -F`: it holds copies of keys and certificates, mode 0600, and is
  rebuilt when one changes) and Dovecot (`local_name` blocks) present it,
  and the mail page tells that domain's users to connect to `mail.DOMAIN`.
  Mail domains get a managed `mail` A/AAAA record. Obtaining, uploading,
  removing or renewing a site's certificate updates mail.

Verified: a wildcard certificate issued through a real `named` (started
unprivileged on spare ports, reloaded with `rndc`) and the test CA, which
looks the TXT record up there; the record is gone afterwards; the preview
issues wildcard certificates through the sandbox's zone files. Upload
checks against generated PKI (chain order, mismatched, encrypted, expired,
small, CA keys, self-signed). `postmap -F` stores key plus chain and
`postmap -q` returns them; `doveconf` 2.3 and 2.4 accept the `local_name`
blocks. Not exercised here: Let's Encrypt itself over DNS-01 (needs a
delegated domain), and a TLS handshake against running Postfix/Dovecot
with SNI.

### Domain aliases (step 16)

A site's `aliases` (in its record) are other domains it serves, each with
its `www.`, as `server_name` (nginx) or `ServerAlias` (Apache) entries.
Bare domains like a site's own; at most 40. A name is served by one site
only: an alias may not be another site's domain or alias, and a site
cannot be created for a name that is an alias (both 409).

**Certificates.** Enabling HTTPS covers the aliases too: over HTTP-01
those that resolve, over DNS-01 those in a zone hosted here, each with its
`www.` when the site's `www.` is covered and it resolves as well (an
alias's `www.` never without the alias). Changing aliases on an HTTPS site
requests a certificate for the new set of names; if the CA refuses, the
previous certificate is restored, the aliases are still added and a note
says so. Uploaded certificates are never replaced: aliases they do not
cover are reported. When a renewal fails because of an alias (its DNS
moved away), the certificate is renewed for the site's own names, the
aliases drop out of the TLS server (config tested first) and the site
shows "renewed without the aliases" until HTTPS is set up again. With
HTTPS, aliases the certificate does not cover
are left out of the TLS server, and over HTTP they redirect to
`https://DOMAIN` (a separate nginx server block that still serves ACME
challenges; on Apache, HTTP already redirects to the site's own name).

**DNS.** An alias's own zone can be hosted here and belongs to the site's
account (`/dns` lists aliases under their site). A zone that contains an
alias gets A/AAAA records for it and its `www.`. Removing an alias whose
zone is hosted is refused until the zone is removed; deleting the site
removes the zones of its aliases with its own.

**Panel.** "Aliases" on `/admin/domains` (admins): one per line, checked
like the agent does, previewed (steps, notes, generated config), then
queued as `UpdateAliases` (a certificate request may take a while). The
table lists each alias and flags those the certificate lacks; owners see
them on "My sites". Audit: `domain.aliases_requested/changed/failed`.

Tested against Apache's own parser (aliases in the HTTP and TLS hosts,
uncovered aliases), with renders and rollbacks for both servers, and the
certificate paths (extended, refused by the CA, shrunk, re-enabled).

**Mail for aliases (step 18).** A mail domain can receive mail at its
site's aliases (`alias_mail`, off by default: an alias whose mail is
handled elsewhere is not taken over). Each mailbox and forwarder is
listed on its own in Postfix's alias table (`info@ALIAS info@DOMAIN`),
with no `@ALIAS` wildcard, so mail to addresses that do not exist is
still refused during the SMTP conversation instead of bouncing later;
only a catch-all extends to the aliases (`@ALIAS @DOMAIN`). The alias is
added to the mail domains table. Mail is sent from the domain's own
addresses: nothing is signed for an alias. Its hosted zone gets MX and
SPF records; otherwise the mail page lists them. When a site's aliases
change (`/v1/domains/aliases`), the tables and the zones of aliases that
came or went follow. Tested with real `postmap` lookups: alias addresses
resolve to the domain's, the wildcard only with a catch-all, tables
follow the site's aliases, and turning it off removes the alias.

### Backups and restore (step 10)

- **What a backup is** (`internal/backup`): one directory per backup,
  `DOMAIN/ID/` with `files.tar.gz` (the site directory, `logs/`
  excluded), one dump per database (`db-mysql-NAME.sql.gz`, pg_dump
  custom format `db-postgresql-NAME.dump`) and `manifest.json` (sizes,
  SHA-256, the site's owner, PHP version and web directory). The manifest
  is written last, so a backup without one is incomplete and is removed by
  the next run. Local backups live in `/var/lib/mycpanel/backups/sites`;
  S3 backups are staged there and uploaded (multipart above 32 MiB, so
  memory stays bounded whatever the size), then removed locally.
- **Files as the owner**: `tar` runs via `runuser -u OWNER`, for both
  backup and restore. The owner cannot plant a symlink to make root read
  or write anything outside their own permissions. Files the owner cannot
  read become warnings on the backup, not a failure, and the archive is
  read back in full before the backup counts as good.
- **Restore** verifies every chosen file against its checksum first (S3:
  downloads it, then keeps the copy for the real run), then checks the
  archive (no absolute names, `..`, devices; it says if the site's web
  directory is missing). Files unpack beside the site as the owner, then
  the directories are swapped; the live `logs/` moves into the restored
  tree, so the web server's open log files keep working. The previous
  files stay as `.DOMAIN.pre-restore-TIME` until the next restore.
  Databases get a safety dump, then drop, re-create and load; if the load
  fails, the database is rebuilt from the safety dump and the file swap is
  undone too (one rollback for the whole restore). Logins, passwords and
  remote access survive; PostgreSQL's database-level grants for extra
  logins are applied again, and objects end up owned by the database's
  login (`pg_restore --no-owner --role`).
- **Mail and DNS (step 18)**: with mail enabled, a backup holds the
  domain's mail settings (`mail.json`, 0600: mailboxes with their
  password hashes, quotas, forwarders, filters, vacation answers and the
  DKIM key with its selector) and `mail.tar.gz`, the mailbox folders
  archived as the owner like the files. With DNS hosting, each hosted
  zone of the domain and its aliases (owned by the site's owner) is
  `zone-NAME.json`: its own records and DNSSEC setting (managed records
  are computed again; DNSSEC keys are not kept). Both are included unless
  `skip_mail`/`skip_dns`. Restoring mail (`mail`) unpacks the folders
  beside the current ones as the owner and swaps them in (the current
  mail stays as `~/mailboxes/.DOMAIN.pre-restore-TIME` until the next
  restore), then replaces the settings through the mail package, which
  checks them as if they were entered (local parts, quotas, crypt hashes
  that cannot break Dovecot's passwd file, filters, aliases, an RSA key
  of 1024-4096 bits, a valid selector), rewrites each mailbox's Sieve
  script and refreshes the zone. A domain without mail (a rebuilt server)
  gets it back with the same DKIM key, so the published record still
  matches. Restoring DNS (`dns`) replaces a hosted zone's records or
  hosts the zone again (with DNSSEC, new keys: the DS record changes).
  Neither is chosen by default in the panel: they replace everything. All
  of it is one plan with one rollback. Tested end to end with the real
  mail and DNS managers (services stood in): backup, changes, restore
  (mail, passwords, forwarders, records back; the replaced mail kept
  aside), and a restore onto a server without the mail domain or zone.
- **One at a time**: the agent runs one backup or restore at a time (409
  otherwise); the queued job waits its turn.
- **S3**: a dependency-free SigV4 client (PUT, multipart with abort on
  failure, GET, ListObjectsV2, DELETE) for AWS and S3-compatible storage
  (path-style option, optional SSE). Saving a destination writes, reads,
  lists and deletes a test object first. The secret is stored 0600 and
  never returned.
- **Retention** is per site and destination: the newest `keep` complete
  backups. Schedules (daily/weekly at an hour, one site or all, keep N,
  with or without databases) live in Laravel; `mycpanel:run-backup-schedules`
  queues due ones every five minutes, once per slot.
- **Laravel**: jobs on their own `backups` queue connection
  (`retry_after` longer than the 6 h job timeout, own worker), so a long
  backup never holds up site changes. Restore checks are jobs too (an S3
  download can take minutes); the restore applies exactly what was checked,
  after the domain name is typed. Downloads stream from the agent to the
  browser through curl's write callback, never buffered.
- **Who**: owners back up, download and restore their own sites (keep at
  most `mycpanel.backups.max_keep`); admins also delete backups, set the
  S3 destination and schedules.

Verified: backup/restore unit tests with real `tar` (symlinks, logs left
in place, unreadable files, tampered archives refused, failed database
load undoing the file swap, retention, interrupted backups cleaned up);
database restores against real MySQL 8.4 and PostgreSQL 18 (data back,
later tables gone, extra and read-only logins still working, a broken dump
rolled back to the safety dump); the S3 signer against AWS's published
signatures and the AWS CLI (an independent implementation) talking to our
fake S3; and an end-to-end backup, damage, preview and restore of a site
with a MySQL database through the Laravel jobs and the sandboxed agent,
with streamed downloads matching their checksums. Not run here: `runuser`
(needs root) and a real S3 provider.

### Service control and live updates (step 9)

- **Policies** (`internal/services/control.go`): the web server, PHP-FPMs
  and databases may be started, stopped, restarted and reloaded, and are
  *critical* (the panel asks for the name before a stop). SSH may only be
  reloaded, after `sshd -t`: stopping or restarting it is how admins lock
  themselves out. The agent is never on the allowlist, so it cannot stop
  itself. The installed PHP-FPM units and the web server are allowlisted
  automatically. One action at a time.
- **Safety**: start/restart/reload run the unit's config test first and
  stop there if it fails (a restart with a broken config would take the
  service down); afterwards the agent waits up to 15 s for the expected
  state and returns the journal if the unit failed. The dry run shows the
  steps and the impact (how many sites or databases go offline).
- **Live updates**: Laravel Reverb. `mycpanel:broadcast-monitoring` reads
  the agent once per interval and pushes one sample (metrics, top
  processes, services; under Reverb's 10 KB request limit) to the private
  `monitoring` channel, admins only, but only while a monitoring page has
  sent a heartbeat in the last 30 s, so an idle panel costs nothing.
  Livewire listens through Echo (`echo-private:monitoring,.snapshot`).
  Without Reverb the page polls every 3 s, as before; with it, a page that
  has received nothing for 9 s says why (not published, or not reaching
  the browser) and refreshes every 10 s by itself.
- Sandbox mode simulates systemctl and journalctl for services, so the dev
  preview never touches real units.

Verified: unit tests for every policy, the config-test gate, failed
restarts (journal returned) and the dry run; `systemctl show` parsing
against this machine's real systemd; and a real Reverb server delivering
pushed samples (about 4.9 KB each) to a subscribed WebSocket client over
the private channel.

### Per-site PHP limits, database access and cron (step 8)

- **PHP limits**: see "What a site gets". Shown with the installed versions
  and the extensions each PHP-FPM loads (`php-fpmX.Y -m`, i.e. FPM's own
  ini). Installing extensions stays a package-manager action for the admin.
- **Extra database logins**: names carry the owner prefix like databases.
  Read-only on MySQL is `SELECT, SHOW VIEW`; on PostgreSQL `SELECT` on the
  `public` schema plus default privileges, so tables the main login creates
  later are readable too. Full-access logins on PostgreSQL are members of
  the main login. Deleting a login hands anything it created to the main
  login (`REASSIGN OWNED`); deleting the database drops its logins.
- **Remote access** is an allowlist of IP addresses or IPv4 networks (/8 or
  narrower; never "anywhere"; no host names, which depend on DNS). MySQL:
  an account per address (`ip/netmask` form, understood by MySQL and
  MariaDB), all sharing one password, so changing the list sets a new one.
  PostgreSQL 16+: rules in `mycpanel_hba.conf`, included once from the top
  of `pg_hba.conf`; each line matches only its own database, login and
  address. The server parses the files (`pg_hba_file_rules`) before the
  reload; an error restores both files. The result notes when the server
  listens locally only (`bind_address` / `listen_addresses`) and reminds
  that the firewall must allow the addresses: changing the listener needs
  a database restart, which is left to the administrator on purpose.
- **Cron** (`--cron`): the agent's record is the truth. Since step 11 the
  jobs are in `/etc/cron.d/mycpanel-USER`, each line starting
  `systemd-run --uid=USER --gid=USER --slice=mycpanel-USER.slice
  --property=RuntimeMaxSec=<timeout>` (default 60 min) on a script
  `/var/lib/mycpanel/cron-jobs/USER/ID.sh` (root-owned, the account's
  group, 0640): cron's root shell only sees validated text, the owner's
  command lives in the script. The script runs from the home directory,
  under `flock -n` so a slow run is skipped rather than piling up (unless
  overlap is allowed), with output appended to `~/logs/cron.log` (rotated
  with the other logs). Schedules are validated field by field (ranges,
  steps, names, macros). Jobs from agents before 0.11 (the owners'
  crontabs, recognised by their marker) move to cron.d at agent start. The
  cron file and scripts are removed before the account is deleted.

Verified against real servers (`scripts/test-db-servers.sh`, which now also
opens loopback TCP ports): read-only logins can read, including later
tables, and cannot write; remote logins connect over TCP only from allowed
addresses and only to their database; password resets cover every host
entry; deleting logins or the database leaves no accounts or rules behind.
Real `php-fpm -t` accepts the per-site pool with limits; the generated job
script runs the command unchanged through the real `sh`.

### Web file manager (step 15)

`--files`. Owners (and admins, for any account) browse, upload, edit,
download, rename/move, copy, delete, chmod, extract and compress files in
the account's home on **Files**.

- **As the account**: every operation runs the agent binary as a helper
  (`mycpanel-agent file-helper HOME`) through `systemd-run --uid=USER
  --gid=USER --slice=mycpanel-USER.slice --pipe --wait`: the kernel applies
  the account's permissions (a jailed SFTP home's root-owned top level is
  read-only here too), its quota and its resource limits, and new files
  are its own. The request is the first line on the helper's stdin, so
  file names never appear in the process list; file data follows it or
  comes back on stdout, streamed both ways.
- **Inside the home, like the SFTP jail**: paths are resolved with
  `openat2(RESOLVE_IN_ROOT | RESOLVE_NO_MAGICLINKS)` anchored at the home:
  `..` stops at it and absolute symlinks resolve inside it, exactly as
  inside the chroot. Operations then work on the resolved parent directory
  through `/proc/self/fd`, never following the last component where that
  matters (delete removes a link, not its target; chmod refuses links).
- **Writes** go to a temporary file in the same folder, then a rename: a
  half-finished upload or save never replaces a file. The editor (text
  files up to 2 MB; binary content is refused) saves with the mtime it
  opened, so a change made meanwhile by SFTP, the site or another tab is
  reported instead of overwritten.
- **Archives**: extraction refuses names leading out of the destination
  (zip-slip), and symlinks that are absolute or climb out of it (the web
  server, outside the jail, would follow them); devices and hard links are
  skipped; setuid/setgid bits are dropped; dates are kept. Without
  "replace", any existing file stops it before anything is written.
  Limits: 200,000 entries, 50 GB. Compression writes .zip or .tar.gz
  (links stored as links) to a new file.
- **Long operations** (extract, compress, copy, delete) run as a queued
  `RunFileOperation` job, so proxies' request timeouts do not cut them;
  the page polls for the outcome. Uploads go through Livewire's temporary
  storage (limit `FILES_MAX_UPLOAD_MB`, default 512; PHP's
  `upload_max_filesize`/`post_max_size` must allow it) and are streamed to
  the agent; downloads are streamed from the agent, any size.
- **Audit**: edits, uploads, creations and every operation are recorded
  with the account and paths (never content); admins' downloads from
  accounts they do not own are recorded.

Verified: escape attempts (`..`, absolute and relative symlinks out of the
home, writes through links) fail against the real kernel; zip-slip and
unsafe links in archives are refused; the real `systemd-run --pipe --wait`
carries 3 MB of random data both ways unchanged and passes the helper's
exit code and error; in the preview, an upload, its download (same
SHA-256), compress and extract round-trip. Not exercised here (needs
root): `--uid` to another account.

### DNS hosting (step 13)

`--dns` (`--dns-service`, default `named`). Only BIND, as primary: zone
files in `/var/lib/bind/mycpanel/DOMAIN.zone`, the zone list in
`/etc/bind/named.conf.mycpanel`, included once from `named.conf.local`.
Zones exist only for site domains, owned like the site; deleting a site
deletes its zone (the step is part of the site deletion plan).

Every change writes the files, runs `named-checkzone -k fail` on each
zone and `named-checkconf` on the whole configuration, then
`rndc reconfig` / `rndc reload ZONE` when BIND is running; any failure
restores the previous files. Serials are `YYYYMMDDnn`. The panel keeps
some records itself: NS records for the configured name servers, glue
addresses for name servers inside the zone, and mail's MX, SPF, DKIM and
DMARC. A custom record with the same name and type replaces a managed one
(for TXT: the same `v=` tag), as does a CNAME at that name. DNSSEC uses
BIND's `dnssec-policy default` with inline signing; DS records are
computed from the public keys (retiring keys skipped); turning it off
moves the zone to `dnssec-policy insecure` so resolvers are not left
with a dangling DS. Secondary servers get `allow-transfer` and
`also-notify`.

Verified against the real `named-checkzone`, `named-checkconf`,
`named-compilezone` (records round-trip) and `dnssec-keygen` /
`dnssec-dsfromkey` (DS records match).

### Mail (step 13)

`--mail`. Postfix receives for virtual domains (texthash tables in
`/etc/postfix/mycpanel`: domains, mailboxes, aliases, sender logins) and
delivers over LMTP to Dovecot; submission on 587 (STARTTLS) and 465
(TLS) needs a login (SASL through Dovecot) and the sender must be one of
the login's addresses. Dovecot reads `/etc/dovecot/mycpanel/passwd`
(SHA512-CRYPT, computed in the agent) through our drop-ins
`05-mycpanel-auth.conf` and `99-mycpanel.conf`, written for the
installed 2.3 or 2.4. Mail is stored in
`/home/USER/mailboxes/DOMAIN/LOCAL/Maildir`, owned by the account, so it
counts toward the account's disk quota and goes with it; mailbox quotas
are Dovecot's. `name+tag@` arrives in `name@`. OpenDKIM runs as our own
unit `mycpanel-opendkim` (port 8891) with one RSA-2048 key per domain
(selector `mcYYYYMM`).

Setup records the original `main.cf` values and teardown restores them;
setup refuses Dovecot files or master.cf services that are not ours. The
certificate is the HTTPS certificate of a site that covers the mail host
name (self-signed otherwise): renewing it reloads Postfix and Dovecot,
and that site cannot drop HTTPS or be deleted while mail uses it. A site
cannot be deleted while it has mail. When the domain's zone is hosted
here, its records are published automatically; otherwise the mail page
lists them. Every mailbox also gets an alias entry for itself, so a
catch-all never swallows real mailboxes. Passwords are returned once and
redacted from the audit log; Laravel requires a recently confirmed
account password before a reset.

Verified: `postconf -c` on a copy of the configuration accepts the
settings and master entries and teardown restores `main.cf` byte for
byte; `postmap -q` resolves the tables; `doveconf` 2.3 and 2.4 accept the
drop-ins; real Dovecot 2.3.21 and 2.4 (sandboxed with bwrap) log in with
the agent's hash, deliver over LMTP into the account home, report and
enforce quotas; `opendkim -n` accepts the configuration. Not exercised
here (needs root and port 25): mail between servers.

### Mail hygiene (step 17)

**Spam filtering.** rspamd runs as a milter (`127.0.0.1:11332`) ahead
of OpenDKIM in `smtpd_milters`; mail it marks (score at or above the
Junk score, default 6) gets `X-Spam: Yes`, and from the refusal score
(default 15) it is refused during the SMTP session. Greylisting (on by
default) applies between those, a little below the Junk score. Bayes
statistics learn automatically. Our files in `/etc/rspamd/local.d`
(redis, actions, greylist, classifier-bayes, milter_headers,
dkim_signing: OpenDKIM keeps signing) carry the mycpanel marker; a file
there that is not ours is never overwritten (409). `rspamadm configtest`
runs before rspamd is restarted, and rspamd starts before Postfix uses
the milter. Redis (127.0.0.1:6379) must answer, or spam filtering is
refused with the reason; the settings page shows why it is unavailable.
Turning it off removes our files and the milter and stops rspamd;
teardown does the same.

**Sieve.** With Dovecot's Sieve plugin installed (`dovecot-sieve`,
detected by its module), the Dovecot drop-in enables Sieve on LMTP
delivery: a global script `/etc/mycpanel/sieve/before.sieve` (compiled
by root with `sievec`) files `X-Spam: Yes` mail into Junk and stops, so
filters and vacation answers never act on spam; then the mailbox's own
script, `~/.dovecot.sieve` in its home. The panel generates that script
from the mailbox's filters and vacation answer (kept in the agent's
domain state), compiles it in a private directory first, and writes it
as the account with `openat`/`O_NOFOLLOW` from `/home` down, so a link
planted in the account's tree is never followed; Dovecot compiles it
again as the account. Vacation answers use the Sieve vacation extension
(once per sender every 1-30 days, optional dates, never to lists or
automatic mail) and answer the mailbox's address and every forwarder
that reaches it; changing forwarders rewrites those scripts.
ManageSieve is not enabled: the panel is the only editor.

**SRS.** Mail forwarded to another provider keeps its sender, whose SPF
does not list this server. With `srs` on (the default in the panel when
postsrsd 2 is installed), our own unit `mycpanel-postsrsd` runs postsrsd
with `/etc/mycpanel/postsrsd/postsrsd.conf`: it rewrites envelope senders
from other domains to `SRS0=...@MAILHOST` and bounces to such addresses
back, through a socketmap at `/var/spool/postfix/mycpanel-srs`
(`sender_canonical_maps`/`recipient_canonical_maps`, original values
recorded and restored like every `main.cf` setting). Senders from the
mail domains and the host name (listed in a domains file rewritten as
domains come and go) are left alone. The signing secret is generated
once (mode 0600) and kept while the settings change, so addresses in
flight stay valid. It runs as `postsrsd` in `/var/lib/postsrsd`, next to
any packaged instance (which uses another socket).

**Sending limits.** A rule in `/etc/rspamd/rspamd.local.lua` (ours,
with the marker; one of the admin's own there is refused) counts the
recipients each hosting account sends to per hour in Redis
(`mycpanel:sent:UID:HOUR`, expiring after two hours) and defers mail
beyond the account's limit (`soft reject`: clients and Postfix's pickup
retry later); an account limited to 0 is refused outright. The account
is the owner of the logged-in mailbox's domain or, for mail without a
client address (PHP's `mail()`, sendmail, through `non_smtpd_milters`),
the user id Postfix's pickup writes into the first Received header;
user ids below 1000 (system mail) are not counted. Counting by user id
means new accounts get the default without a rewrite; the script lists
only the mail domains and accounts with limits of their own, and is
rewritten (and rspamd reloaded) when those change. PHP pools set
`mail.add_x_header`, so each message names the script that sent it.

**Signing mail sent on the server.** `myorigin` becomes `$myhostname`,
so mail without a From comes from `ACCOUNT@HOSTNAME`; setup creates a
DKIM key for the host name (replaced when it changes) and OpenDKIM signs
`*@HOSTNAME` with it. Its SPF (`v=spf1 a mx ~all`) and DKIM records are
published when the host name's zone is hosted here, and listed on the
settings page otherwise. Mail with a From of a mail domain was already
signed with that domain's key; a site domain without mail is not signed.

Verified: real `rspamadm configtest` (rspamd 3.8, sandboxed with bwrap)
accepts the local.d files and rejects a broken one; `doveconf` and
`sievec` of Dovecot 2.3.21 (Pigeonhole 0.5.21) and 2.4.2 accept the
settings and scripts; `sieve-test` runs a generated script against a
message (vacation sent, message stored in the filter's folder); real
postsrsd 2.0.11 started from the generated configuration answers
Postfix's `postmap -q` over the socketmap (forward to `SRS0=...`, reverse
back, our domains left alone), and turning SRS off and tearing down
restore `main.cf`; a real rspamd with the generated configuration and
its own Redis, checked with `rspamc`: a mailbox over its account's limit
is deferred, mail with a pickup Received header for the account's user
id counts and is deferred, a system user id is not limited, and after a
reload a suspended account is refused; the agent reads the counters
back.

**Webmail.** With the distribution's Roundcube (`roundcube-core`,
`roundcube-sqlite3`), setup can serve it on its own port of the mail
host name (default 2096; not 8080/8443, which the panel uses) with the
mail certificate: a vhost `mycpanel-webmail.conf` for the sites' web
server (nginx or Apache; only `index.php` runs, the package's internals
and `.htaccess` files are not used) and a pool of the newest PHP-FPM run
as the web server's user (the distribution master is enabled for it).
Our settings in `/etc/mycpanel/roundcube` are loaded after the package's
(`RCUBE_CONFIG_PATH`): a SQLite database in `/var/lib/mycpanel/roundcube`
created from the package's schema, IMAP on localhost:143, sending
through the submission port with the user's own login, so mail sent
from webmail is authenticated, limited and signed like any client's,
and a session key made once (mode 0600). Turning it off removes the
vhost and pool and keeps the database. Setup notes the port to open in
the firewall; owners see the link on `/mail`.

Verified: Roundcube 1.6.11 (Debian's package, unpacked) served by a real
Apache 2.4 and PHP-FPM 8.2 started from the generated vhost and pool
(bwrap): the login page is served over TLS, internals are refused, skin
assets load, and a login attempt reaches IMAP.

### Virtualmin import (step 12)

`--imports` (`--import-dir`, default `STATE/imports/incoming`, must be on
the same filesystem as the state directory). Each import is a folder in
`/var/lib/mycpanel/imports/ID/` holding the backup (`source`, mode 0600)
and `meta.json` (status, analysis, journal, result). One import runs at a
time (a second gets 409).

**Reading.** Format by magic bytes: gzip, bzip2, zstd (`zstd -dc`), zip,
tar; GPG-encrypted backups are refused with the command to decrypt them.
Both Virtualmin layouts: "one file per domain" (the home with the feature
files in `.backup/DOMAIN_FEATURE`) and the single-file form (feature files
at the top, each home a nested `DOMAIN_dir.tar`), also a tarball of
per-domain archives. Names leaving the archive are ignored.

**Analysis** (a dry run; queued, it reads the whole file). From
`DOMAIN_virtualmin` (key=value): the domain, its Virtualmin user and home,
whether it is a server, sub-server (`parent`), subdomain (`subdom`) or
alias (`alias`), PHP mode and listed databases. From `DOMAIN_web`: the
DocumentRoot (a web directory inside `public_html`), extra ServerAliases
(without their `www.`) and custom directives (reported, not carried
over). Certificates (`_ssl_cert/_key/_ca`; the key may sit in the
certificate file) are read for names and expiry and given the checks of
an uploaded certificate: `installable` if they pass, `trusted` if they
chain to a public root (Virtualmin's default self-signed ones do not). Database dumps
`DOMAIN_mysql_DB` (SQL) and `DOMAIN_postgres_DB` (pg_dump custom format),
cron from `DOMAIN_cron`, presence of mail and DNS. A server and its
sub-servers and subdomains become one new account: the system user is the
Virtualmin user made valid and unused (never an existing user or a
reserved name); databases become `USER_OLDNAME` (the old account prefix
dropped, at most 32 characters, unused). Sites that already exist are
not imported. Alias domains become aliases of the site they point at,
together with that site's extra ServerAliases (names already served here
are left out with a note).

**Apply.** Database dumps are staged; each site is created through the
normal site manager (the placeholder page removed when files come);
databases are created and loaded (MySQL: `CREATE DATABASE`/`USE` lines
dropped; PostgreSQL: role, ownership, grant and `\connect` statements
dropped and the rest run as the owner in one transaction; custom format
through `pg_restore --no-owner`; then privileges are granted again). The
home data is streamed per account into `tar -x` running as the account
(`runuser`), into `~USER/domains/`: the site's home becomes its folder
(`public_html` and everything beside it), a sub-server's files come from
`domains/SUB/` of the parent's home, a subdomain's from
`public_html/LABEL/`; logs, mail (`homes/`, `Maildir`), Virtualmin's
`etc/`, `fcgi-bin/`, `.backup` and `.ssh` are left out, as are links
pointing outside the site, devices and setuid bits. `wp-config.php` and
`.env` that name an imported database are rewritten in the stream to its
new name, login and password. Cron jobs are added **disabled** (paths to
the old home rewritten) so they do not run on both servers during the
move. Then each site's aliases are set and, when chosen, its existing
certificate is installed as an uploaded one (HTTPS on; never renewed
here, so the panel warns 30 days ahead); either one failing leaves a note
and a working site rather than undoing the import, and HTTPS being off on
the agent skips certificates with a note. Every change is journaled; any failure undoes everything (newest
first) and the import returns to "analyzed" with the error, ready for
other choices. A rollback later undoes it from the same journal (the
account is removed with its last site).

**Panel.** `/admin/import`: upload (limit `FILES_MAX_UPLOAD_MB`) or pick a
backup from the incoming folder; analysis, preview, apply and rollback run
as `RunImport` jobs on the backups queue. The admin chooses each
account's system user and panel owner, and per site whether to import
it, its PHP version and web directory, whether to serve its aliases
(default yes) and whether to install its existing certificate (offered
when installable, ticked when trusted). A successful apply adds the sites
and databases to the panel; a rollback removes them. Audit:
`import.started/applied/apply_failed/rolled_back/rollback_failed/removed`.

Tested with synthetic backups in both layouts against real `tar` (files,
sub-server and subdomain mapping, unsafe entries, config rewrites, cron,
failure undo, rollback, choices, conflicts) and with real MySQL and
PostgreSQL servers (foreign dumps: plain SQL, a failing script, custom
format); in the dev preview end to end through the wizard (import, the
site's config reaching the imported database with the new password,
rollback leaving nothing behind).

**Mail and zones (step 18).** The analysis reads Virtualmin's mail
feature files: `_mail_users` (two lines per user:
`user:hash:uid:gid:real:home:shell:email:quota:...`, then its
destinations, `\LOGIN` meaning its own mailbox), `_mail_aliases`
(`from: to,...`, `@DOMAIN` = catch-all), `_mail_plainpass` (Webmin
`login=password`) and `_mail_domdkim` (the domain's own DKIM key). It
also reads `_dns`, the zone in BIND's text format, through
`dns.ParseZone`. That parser handles `$ORIGIN`, owners carried over from
the previous line, multi-line parentheses, quoted TXT strings and TTL
units. It keeps the types served here and lists the rest. Each domain
shows the mailboxes, forwarders and zone records that would come along,
with a choice for each (default on when mail or DNS hosting is enabled).

On apply, a domain's mail becomes the same `mail.Export` a backup holds
and goes through `RestoreSteps`, so it gets every check a restore gets:
- A mailbox is the user's address before @ (web-only logins without an
  address are skipped). The domain owner's mailbox comes with its server
  domain only.
- crypt hashes are kept, so passwords keep working. A locked or
  unreadable hash uses the kept plain password if there is one;
  otherwise the mailbox gets a random password and a note to set a new
  one.
- Forwarding to programs, files, autoreplies, bounces and alias-domain
  rewrites is left out with a note. So is a destination in the domain
  that does not exist.
- The domain's own DKIM key is kept when the zone's `SEL._domainkey`
  record carries its public key, so the published record still matches.
  Otherwise a new key is made.
- Mail for the site's aliases is turned on when its Virtualmin alias
  domains had mail.

The Maildirs are copied from the home data (`homes/LOGIN/Maildir`, the
owner's `Maildir`) into `~/mailboxes/DOMAIN/LOCAL/Maildir`. tar runs as
the account and receives only directories and files, never links. A mail
problem is a note, not a failure: the site works without its mail.

The zone is hosted with the old zone's records, with these changes:
- SOA and the zone's NS records come from the settings.
- A/AAAA records holding the old server's addresses (`ip`, `ip6` in its
  settings) point to this server's.
- When mail moves too, the old MX, SPF, DMARC and DKIM records give way
  to the panel's.
- When mail stays behind, the MX host keeps its old address.

Rollback removes the mail domain (its mailboxes, mail and key) before
the site, and the site takes its zone. Tested against Virtualmin's own
formats (read from its `backup_mail`/`backup_dns` code) with the real
mail and DNS managers: passwords, forwarders, catch-all, DKIM key and
selector, Maildirs copied with links refused, address rewriting, the
panel's mail records, rollback leaving no mail behind, and an import
without mail keeping the old mail host.

### Resource limits (step 11)

`--limits`. Every hosting account has CPU (100% = one core), memory,
process-count and disk limits, its own or the defaults (0 = no limit;
built-in defaults are unlimited, so upgrading changes nothing until an
admin sets limits).

- **Where they apply**: the systemd slice `mycpanel-USER.slice` (a child
  of `mycpanel.slice`) holds the account's PHP and cron jobs; the same
  values go in a drop-in for its login slice `user-UID.slice`
  (`50-mycpanel.conf`), which holds SSH/SFTP sessions. Settings:
  `CPUQuota`, `MemoryMax` with `MemoryHigh` at 90% (the kernel reclaims
  and throttles before the hard limit kills anything), `TasksMax`. Files
  are written, `daemon-reload` run, then `set-property --runtime` applies
  them to slices already running; a failure restores the old files.
  Accounts made before limits existed get their slice at agent start.
- **PHP in the slice**: each account runs its own PHP-FPM master per
  version, the template unit `mycpanel-phpX.Y@USER.service`
  (`Slice=mycpanel-%i.slice`, the distribution unit's hardening), config
  `/etc/mycpanel/php-fpm/X.Y/USER.conf` including `USER.d/*.conf`. One
  account's PHP restarting or crashing does not touch another's. The
  master starts with the account's first PHP site and stops with its last.
  Sockets keep their paths, so vhosts do not change. Pools of agents
  0.8-0.10 (in the distribution's `pool.d`) move at agent start: new pool
  written, old one removed, the shared master reloaded to free the socket,
  then the account's master tested and started; a failure puts the old
  pool back. The account masters are listed and controllable on the
  monitoring page (config test before every action), and the impact
  preview counts their sites.
- **Cron in the slice**: see step 8's cron (systemd-run).
- **Disk**: when `/home`'s filesystem has user quotas on (`quotaon -p`),
  `setquota` sets the hard limit and a soft limit at 95% (the grace period
  warns the owner before writes fail); usage comes from one `repquota`.
  Without quotas, limits are shown and NOT enforced: the admin page says
  so with the commands to enable them, and usage comes from a scan of the
  homes every 15 minutes (allocated blocks, hard links once, symlinks not
  followed), or on demand.
- **Usage**: memory, processes and CPU time are read from both slices'
  cgroup files; the panel turns CPU time into a percentage between two
  looks. Admins see every account on **Resource limits** (edit with a
  preview); owners see their accounts' usage against their limits on "My
  sites", with bars turning amber at 75% and red at 90%.

Verified: the real `systemd-analyze verify` accepts the generated slices
and the FPM template (and flags a broken one); the real `php-fpm -t -y`
accepts an account master with its pools; the exact `systemd-run` options
used by cron run a job script in a `mycpanel-*.slice` (under the user
manager here); repquota parsing uses real `repquota -u -p` output. Not
exercised here (needs root): `setquota`, slices of other users, `--uid`.

### SFTP for owners (step 7)

- One sshd drop-in, `/etc/ssh/sshd_config.d/mycpanel-sftp.conf`, with a
  `Match Group mycpanel-sftp` block: `ChrootDirectory %h`,
  `ForceCommand internal-sftp -u 0022`, no tty, forwarding, X11, tunnels or
  agent. Membership is the switch, so enabling an account never edits sshd
  config again. The drop-in is tested with `sshd -t` before a reload; a
  failed test restores the previous file and sshd is never reloaded
  (a broken sshd config could lock the administrator out). A drop-in not
  written by mycpanel is never overwritten.
- `sshd -T` against an Ubuntu-style main config (the `Include` comes first)
  shows the settings apply to members only and leave root and other users
  untouched: tested with the real sshd in `internal/sftp`.
- **Chroot layout**: sshd requires the jail to be root-owned and not
  writable by others, so the home becomes `root:<user>` 0751. Everything
  inside (`domains/`, `logs/`, `tmp/`) stays the owner's, so uploads go into
  `/domains/<domain>/...`. `userdel --remove` gets the home handed back
  first.
- **Keys** live in root-owned `/etc/ssh/mycpanel-keys/<user>` (not in the
  home, which the owner could otherwise edit to add options): only
  `type base64 [comment]` lines; no DSA, RSA of at least 2048 bits, at most
  20 keys, fingerprints as `ssh-keygen -l`.
- **Passwords** (optional, `--sftp-passwords`): generated, piped to
  `chpasswd`, shown once, owner must have recently confirmed their panel
  password. The `!` lock that `useradd` leaves is replaced by `*` so key
  logins work even with `UsePAM no`.
- Disabling ends open sessions (`loginctl terminate-user`) and keeps keys
  and password so access can be restored; deleting the account deletes its
  key file.

Verified: unit tests, real `sshd -t`/`sshd -T` evaluation of the drop-in,
and the API flow in sandbox mode (which runs the real `sshd -t` against a
sandbox `sshd_config`). **Not exercised here**: an actual login into the
jail, which needs root and real accounts; try it on a test server first.

### What a database gets (step 5)

- **One database, one login of the same name**, named `<system user>_<name>`
  (32 characters max), so names never collide between owners and ownership
  is visible in the name. Databases belong to hosting accounts: the owner
  must be the system user of a mycpanel site, and deleting a site's account
  is refused while it still owns databases.
- **Scoped privileges**: MySQL `GRANT ALL ON \`shop\_wp\`.*` with `_`
  escaped (unescaped, `_` is a wildcard and `shop_wp` would also grant
  `shopXwp`; verified against a real server). PostgreSQL: the login owns its
  database, `CONNECT` is revoked from `PUBLIC`, no superuser/createdb/
  createrole. Logins are local only (`'name'@'localhost'`, socket).
- **Connection cap** per login (`--db-max-connections`, default 30:
  `MAX_USER_CONNECTIONS` / `CONNECTION LIMIT`) so one site cannot exhaust the
  server. UTF-8 everywhere (`utf8mb4`; `ENCODING 'UTF8'` from `template0`).
- **Passwords**: 24 random characters (~140 bits) unless one is given;
  returned once, never stored by the agent or Laravel, removed from the
  agent's audit log and from any server error text. SQL goes to the clients
  on stdin, never in arguments. PostgreSQL receives a SCRAM-SHA-256 verifier
  computed by the agent, so the plaintext never reaches the server or its
  logs. Resetting a password in the panel requires a recently confirmed
  account password.
- **Delete** dumps first (`mysqldump --single-transaction` gzipped,
  `pg_dump -Fc`) to `/var/lib/mycpanel/backups/databases`, newest 3 kept per
  database; nothing is dropped if the dump fails. PostgreSQL drops `WITH
  (FORCE)` so a connected site does not block it. Drops are `IF EXISTS`, so
  a retry after a partial failure completes.
- The agent connects as MySQL/MariaDB `root` through socket authentication
  (the Debian/Ubuntu default) and to PostgreSQL as `postgres` via `runuser`
  (peer authentication): no stored server credentials.

`agent/scripts/test-db-servers.sh` starts throwaway MySQL and PostgreSQL
instances as the current user and runs the real-server tests: site logins
with the issued passwords, wrong passwords refused, no access to another
owner's database, the GRANT wildcard, connection caps, SCRAM storage,
password reset, deletion with an open connection, restorable dumps.

For development, `--sandbox DIR` roots every path under `DIR` and simulates
the privileged commands (useradd, config test, reload), so the full flow runs
without root and without touching the real host.

### Alerts (after step 19)

Laravel's `alerts` table holds one open alert per key (`agent`,
`disk:MOUNT`, `service:UNIT`, `quota:USER`, `cert:DOMAIN`,
`backup:DOMAIN`). `App\Services\Alerts\Alerts::raise` opens or
refreshes it, and `resolve`/`resolveOthers` close the ones a check no
longer sees. People are told when an alert opens, when it turns from
warning to critical, as a reminder every `remind_hours` and when it
closes, never on every check. Mail goes to active admins plus the
alert's owner; an optional webhook gets the same events, signed with
HMAC-SHA256. `mycpanel:check-health` (every 5 minutes) reads
`/v1/health`, `/v1/system/info` (the agent now reports each distinct
filesystem holding `/`, `--home-base` and `--state-dir`),
`/v1/services/details` and `/v1/limits`. `CertificateSync` (hourly)
and `RunBackup` raise their own. Opening, closing and resolving are in
the audit log (`alert.raised`, `alert.resolved`). Tested with a faked
agent and mailer: thresholds, a single mail per change, escalation,
reminders, resolution, the owner's share, the webhook signature, agent
misses.

### Telegram alerts and the outside heartbeat (step 29)

- **Settings admins change in the panel** live in `panel_settings` (key,
  value encrypted with the app key), read through `PanelSetting::get`
  (cached for a minute): `telegram.token`, `telegram.bot`, `telegram.chat`
  and `heartbeat.url`.
- **Telegram** (`App\Services\Alerts\Telegram`, Bot API over HTTPS): the
  token is checked with `getMe` before it is saved. It is never shown again
  or audited, and it is removed from error texts, since it is part of every
  request's URL. `Alerts::send` sends each event (raised, escalated,
  reminder, resolved) as HTML (escaped) to the group chat, every active
  admin who connected and the alert's owner if they connected. Errors are
  reported and never stop the mail or the webhook.
- **Connecting** (*Settings > Notifications*, anyone): the panel shows
  `t.me/BOT?start=CODE` (24 random characters, valid for 15 minutes) and
  polls `getUpdates` for `/start CODE`. It confirms the updates it reads
  (offset kept in the cache). A code read for someone else is kept 15
  minutes for them, so two people connecting at once both succeed. The
  chat id is stored on the user (`telegram_chat_id`). The bot uses no
  webhook, so the panel needs no address reachable from Telegram.
- **Heartbeat**: `mycpanel:heartbeat` runs every minute in the background
  and GETs the URL (10 s timeout, 2 retries). The result is kept for the
  Alerts page. Ten failures in a row raise the warning alert `heartbeat`,
  and a success resolves it. Saving the URL pings it first. The outside
  service raises the alarm when the pings stop, so the outage itself is
  reported from outside the server.

Tested (Telegram faked over HTTP): saving a checked token (refused and bad
ones, encrypted at rest, not audited), the test message per chat, who gets
an alert (inactive admins and other customers do not), escaping, no message
on a mere refresh, a failing Telegram not breaking alerts or leaking the
token, connecting with a code that arrives among someone else's, the
heartbeat's failure count, alert and recovery, and turning it off.

### App processes (step 23)

Laravel queue workers, Horizon, Reverb and Octane, and apps in any language
that serve HTTP themselves (Go with Goravel or plain net/http, Rust with Loco
or Axum, Node…). Agent flag `--apps` (needs `--webserver`).

- **One systemd service per app**, `mycpanel-app-DOMAIN_NAME.service`:
  `User=`/`Group=` the site's account, `Slice=mycpanel-USER.slice` (so the
  account's CPU, memory and process limits cover it, plus an optional
  per-app `MemoryMax=`), `Restart=always` after 3 s, given up after 10
  starts in 5 minutes (state "failed"), output in the journal, and the
  hardening of the PHP-FPM units (`NoNewPrivileges`, `PrivateTmp`,
  `ProtectSystem=full`…). The working directory is a folder inside
  `~/domains/DOMAIN` (`public_html` by default).
- **Commands**: a custom app's command line runs with `/bin/sh -c "exec …"`
  as the account. Laravel kinds run `/usr/bin/phpX.Y artisan` with the
  site's PHP version (`queue:work --sleep=3 --tries=3 --max-time=3600`,
  `horizon`, `reverb:start --host=127.0.0.1 --port=PORT`,
  `octane:start --host=127.0.0.1 --port=PORT`) plus extra arguments from a
  safe character set; a Laravel kind needs `artisan` in its folder.
  Every argument is written quoted, with `%` and `$` escaped, so nothing
  from the panel becomes a systemd specifier or variable; one-line values
  only, so nothing adds a directive.
- **Ports and paths**: apps that serve (custom, Reverb, Octane) get a free
  port from 20000-29999, passed as `$PORT` (and `HOST=127.0.0.1`). A path
  of the site (`/` for all of it, `/app` for Reverb, `/api`…) is proxied
  to it: nginx `location = /p` plus `location ^~ /p/` (so `/apix` stays
  with the site), Apache `ProxyPassMatch "^(/p(?:/.*)?)$"`; both pass
  WebSocket upgrades (`upgrade=websocket` needs `mod_proxy_http`, checked
  first) and `X-Forwarded-For/Proto/Host`. The scheme is the visitor's:
  behind a tunnel on the same server (cloudflared), which ends HTTPS itself,
  its `X-Forwarded-Proto: https` is passed on, but only for connections from
  loopback, so a visitor cannot claim it. A site whose config an older agent
  wrote gets the current one when one of its apps is saved again. With `/` the app replaces the
  site's files and PHP-FPM; `/.well-known/acme-challenge/` keeps working.
  The paths are stored in the site record (`proxies`), so every later
  rewrite of the vhost keeps them.
- **Environment**: `NAME=value` pairs in a root-only (0600) environment
  file under `/etc/mycpanel/apps`; `PORT`, `HOST`, `HOME`, `USER` are
  reserved.
- **One change**: the env file, unit, `daemon-reload`, enable and restart,
  the vhost rewrite with its config test and reload, and the app list are
  applied together under the site's lock and rolled back together. After
  starting, the agent waits 3 seconds: if the app is not running or has
  restarted, the change is rolled back and the error carries its last 15
  lines of output.
- **Site changes**: a new PHP version restarts the site's Laravel
  processes with it (part of the same update); turning PHP off is refused
  while they exist; deleting the site removes its apps.
- **Alerts**: `mycpanel:check-health` raises `app:DOMAIN:NAME` for the
  owner when an app that should run has failed (critical) or keeps
  restarting (warning).
- Not yet: app definitions are not in site backups (the code is, in the
  site's folder). A Git deploy (step 27) restarts the site's apps after
  switching releases.

Tested: unit tests with a real domains manager on a fake host (both web
servers), the generated vhost with app paths parsed by real Apache 2.4.66
and nginx 1.27, real traffic through both (`APPS_LIVE=apache|nginx`: path
boundaries, forwarded headers, WebSocket echo, whole-site app), and the
unit checked by `systemd-analyze verify`, which caught a quoted
`WorkingDirectory=` systemd does not accept.

### Installer and releases (step 24)

- **Releases** (`scripts/build-release.sh`, CI on a `v*` tag): static agent
  binaries (amd64, arm64), the panel with `vendor/` and built assets, the
  installer, `SHA256SUMS` and its Ed25519 signature (`SHA256SUMS.sig`,
  checked with plain `openssl pkeyutl`). The public key is in
  `scripts/release-pubkey.pem` and is copied into the released `install.sh`;
  a release whose signature or checksums do not match is refused. The
  browser reads Reverb's key from a `<meta>` tag, so one build of the assets
  serves every host.
- **Supported**: Debian 13+ and Ubuntu 26.04+, because the locked
  dependencies (Symfony 8) need PHP 8.4.1.
- **Layout**: `/usr/local/bin/mycpanel-agent`; the panel in
  `/var/www/mycpanel/releases/VERSION/web` with `current` pointing at the
  live one (switched in one rename), and what outlives releases in
  `/var/www/mycpanel/shared` (`.env`, `storage/`, the SQLite database).
  **The panel has its own account**, `mycpanel`: its PHP
  (`mycpanel-panel-php`, an FPM run entirely as that account, 10-40 workers
  by memory), its nginx (`mycpanel-web`) and its workers. The agent's socket
  answers root and that account only, and `/var/www/mycpanel` is closed to
  everybody else. `www-data`, the user of the web server that serves
  customers' sites, reaches neither. Before 0.3 the panel ran as `www-data`;
  an update moves it, a rollback moves it back. `/etc/mycpanel/install.conf` keeps the
  choices of the first run, so running the installer again upgrades with
  them (and repairs what is missing).
- **The agent serves the panel** (`--panel-root`, `--panel-host`,
  `--panel-port` 8443): it writes the configuration of the panel's own nginx
  (`/var/lib/mycpanel/panel-web/nginx.conf`; also on servers whose sites use
  Apache), with `/app/` passed to the panel's Reverb, compression and
  year-long caching of the built assets. The sites' web server only gets a
  port-80 server for the hostname that answers
  Let's Encrypt's checks and redirects to the panel. Self-signed until a
  certificate can be had, then Let's Encrypt's, retried every 6 hours and
  renewed with the sites'.
- **Database and queues**: SQLite in WAL mode with a 10 s busy timeout, so
  pages, workers and the scheduler do not fail on each other's writes. Three
  queues: `default` (site changes, in order, one worker), `long` (file
  operations, WordPress installs, database removal, error explanations; two
  workers) and `backups` (backups, restores, imports, staging).
- **Units**: the agent's unit is generated with the flags of the chosen
  features and `ReadWritePaths` for what they write (`/etc`, `/home`,
  `/var/www`, `/var/mail`, plus `/var/lib/bind`, Postfix/rspamd/postsrsd
  state for mail); the panel's queue workers, scheduler, Reverb and
  monitoring broadcaster run as `mycpanel`.
- **First admin**: `mycpanel:make-admin EMAIL --setup-link` creates the
  account with an unknown password and prints a one-time password link;
  two-factor is set up at the first login.
- **Setup page** (`/admin/setup`): agent reachable and of the same release,
  panel certificate (with "Get certificate now"), scheduler and the queue
  workers (heartbeats the scheduler writes and queues every minute), Reverb,
  mail for alerts, two-factor, firewall, disk quotas, outgoing port 25 and
  reverse DNS when mail is on, off-site backups.

### Redirects, protected folders and error pages (step 26a)

A site's own web rules (`Record.Rules`, `POST /v1/domains/rules`, the page
**Redirects & access**), saved as one change that the web server tests
before it is reloaded:

- **Preferred address**: both, `DOMAIN` or `www.DOMAIN`; the other form is
  redirected with 301 (nginx `if ($host …)` at server level, Apache
  mod_rewrite), Let's Encrypt's checks excepted. With HTTPS the preferred
  name must be on the certificate.
- **Redirects**: a path to a path of the site or to an http(s) address, 301
  or 302, optionally with everything below it (`/old/x` → `TARGET/x`). The
  query string is kept. Exact paths become `location =` / `RedirectMatch
  ^/old$`; a redirected path an app serves is refused, and on Apache the
  path is excluded from the app proxy so the redirect wins.
- **Protected folders**: HTTP Basic authentication for a path and everything
  below it (`/` protects the site, except `/.well-known/acme-challenge/`).
  nginx sets `auth_basic` and its user file from variables chosen by
  server-level `if` blocks (the most specific folder wins); Apache uses one
  `<LocationMatch>` per folder. Passwords reach the agent once, are hashed
  with bcrypt (`$2y$`, read by Apache and by nginx through libxcrypt) into
  `/var/lib/mycpanel/htpasswd/DOMAIN/` (0640, group www-data), and are never
  stored or logged in plain text; the record keeps user names only, and an
  empty password keeps a user's hash.
- **Error pages**: a file of the site for 400/401/403/404/405/410/429/500/
  502/503/504 (`error_page`, `ErrorDocument`).
- Every value is checked against a strict pattern (no spaces, quotes,
  `;`, `{}`, `$`, `//`, `..`, nothing under `/.well-known`) before it
  reaches a template; tests feed every combination to real Apache and nginx
  and check the answers live (`RULES_LIVE=apache|nginx`).

### Site logs and statistics (step 26b)

The page **Logs & statistics** shows a site's owner its logs and visitor
numbers, both read by the agent from the site's log folder
(`/var/log/mycpanel/sites/DOMAIN`, rotated daily and kept 14 days). A report
is reused for a minute; sites never wait for each other's:

- `GET /v1/sites/logs?domain=&file=access|error|php-error|php-slow&lines=&grep=`
  returns the last lines (at most 2000, searched in the last 8 MiB),
  optionally only those containing a text.
- `GET /v1/sites/stats?domain=&days=` (1-90) works out per day: requests,
  visitors (different address + browser pairs that are not bots), page
  views by people (not images, scripts or bots), data sent, answers by class
  and the top pages, referring sites and missing (404) paths. It parses the
  "combined" format both web servers write, including the compressed
  rotated logs. Finished days are kept as summaries in
  `/var/lib/mycpanel/stats/DOMAIN/DATE.json` (no address is kept, only
  counts), so history outlives rotation and older days are not parsed
  again; they are removed with the site.
- The log folder belongs to the site's account, so its owner could swap a
  log for a link to a file only root may read. Every log is opened with
  `openat2(RESOLVE_NO_SYMLINKS)`, must be a regular file (not a FIFO that
  would block the agent) and must have a single name (no hard link).
- No tracking script is involved: numbers come only from the web server's
  logs.

### Hosting plans (step 26c)

A plan (`plans` table, page **Hosting plans**) says what a customer may
create; admins assign one per customer on the Users page (`users.plan_id`,
not mass-assignable). Customers without a plan have no limits.

- **Maximums** (empty = no limit): sites, databases, mailboxes, cron jobs,
  apps, and the largest mailbox. They are checked in the panel where each
  is created (`App\Hosting\PlanLimits`): sites and databases on preview and
  again on create, mailboxes and their size, new cron jobs and new apps
  (editing existing ones is always allowed). Counts the panel keeps (sites,
  databases) come from its database; mailboxes, cron jobs and apps are
  asked from the agent, only when the plan limits them. A failed site does
  not count.
- **Resource limits** (optional): CPU, memory, processes and disk for every
  system account of the plan's customers, through the existing
  `POST /v1/limits` (`ApplyPlanLimits` job, idempotent, retried while the
  agent is down). They are applied when a plan is assigned, when a plan's
  limits change, and when a customer's new site is created. A plan without
  resource limits leaves accounts as they are.
- A plan in use cannot be deleted. Customers see their plan and usage on
  the dashboard (cached for a minute).
- Assigning, creating, changing and deleting plans, and applying limits,
  are recorded in the audit log.

### One-click WordPress (step 26d)

The page **WordPress** installs WordPress into one of the customer's PHP
sites whose web folder is empty (the welcome page a new site gets is
allowed and replaced):

1. The `InstallWordPress` job (long-job queue, run once) checks the
   owner's plan allows another database, creates a MySQL database
   `SYSUSER_wp` (`_wp2`, ... when taken) and records it.
2. `POST /v1/wordpress/install` (agent package `wordpress`):
   - asks wordpress.org's version API for the current release and
     downloads it over HTTPS from wordpress.org only, checked against the
     SHA-1 published beside it; kept in `/var/lib/mycpanel/wordpress/`
     for the next install;
   - as the site's account (the file manager's helper): writes and
     extracts the archive next to the site, moves WordPress into the web
     folder and writes `wp-config.php` (mode 0600, fresh random keys,
     `FS_METHOD direct` since PHP runs as the account);
   - runs WordPress's own installer in the site's command-line PHP as the
     account (`systemd-run`), with the details on stdin and a random admin
     password. `install.php` is never left open for someone else to reach
     first.
   - Any failure after the files arrive takes the web folder back to its
     welcome page; the panel then drops the database it created.
3. The admin password is kept encrypted in `wordpress_installs` only until
   the owner shows it once; neither password is logged.

`scripts/test/wordpress-test.sh` installs the real release into MariaDB
with PHP 8.4 on Debian 13, then signs in with the returned password.

### Database web UI (step 26e)

**Open** on a database (My sites, or Databases for admins) lists its tables,
pages through a table's rows and columns, and runs SQL (several statements
at once, at most 500 rows per result shown, 60 seconds per request).

- `POST /v1/databases/query` never runs SQL with the agent's administrative
  login. Each request creates a temporary login (`mcq_` + random) with
  exactly the rights of the database's own login, connects as it, and
  drops it afterwards:
  - MySQL/MariaDB: `GRANT ALL` on that one database (as the site's login),
    over the server socket; no FILE privilege, `LOAD DATA LOCAL` off in
    the driver.
  - PostgreSQL: a login that is a member of the database's own role and
    switches to it (`SET ROLE`), so new tables belong to the site; anything
    it still comes to own is reassigned before the login is dropped. It
    connects with a password over `--pg-addr` (default 127.0.0.1:5432,
    allowed by Debian's default `pg_hba.conf`).
  - Requests run one at a time, and each first removes temporary logins
    an interrupted one left behind.
- Results are typed rows from the Go drivers (go-sql-driver/mysql, pgx's
  pgconn): NULL stays NULL, binary values are shown as hex, cells are cut
  at 4 KB.
- The panel builds its browsing queries only from table names the database
  reported, quoting identifiers for the engine. Statements typed by people
  are audited (first 200 characters).
- `scripts/test/databases-test.sh` runs these and the other database tests
  against real MariaDB and PostgreSQL on Debian 13: the temporary login can
  use the database like the site, and cannot read another database, the
  server's files or its password tables, create databases or logins, or
  become another role.

### API tokens and REST API (step 26f)

Settings > API tokens (behind password confirmation) creates personal
access tokens (Laravel Sanctum) for scripts: a name, **read only** or
**read and change**, and an expiry (30/90/365 days or never). The token is
shown once (`ID|mycp_…`, a prefix secret scanners can match); only its
hash is stored. Revoking it stops it at once.

The API lives at `/api/v1`, answers JSON, takes `Authorization: Bearer
TOKEN`, and is limited to 120 requests a minute per token.

| Method and path | Ability | Does |
|---|---|---|
| `GET /me` | read | the account, the token, plan usage |
| `GET /sites`, `GET /sites/{domain}` | read | the account's sites |
| `GET /sites/{domain}/stats?days=` | read | visitor statistics (as 26b) |
| `GET /sites/{domain}/logs?file=&lines=&grep=` | read | log tail (access, error, php-error, php-slow) |
| `GET /sites/{domain}/status`, `GET /sites/{domain}/errors?lines=`, `GET /alerts` | read | site overview, error log tails, open alerts (step 31) |
| `GET /sites/{domain}/backups?destination=`, `POST /sites/{domain}/backups` | read, write | backups, runs and the newest restore test; back up now (step 31) |
| `GET /sites/{domain}/mailboxes` | read | mailboxes and usage |
| `GET /databases` | read | the account's databases |
| `GET /wordpress/{id}` | read | an install's progress; the admin password once, to a write token |
| `POST /sites/{domain}/mailboxes` | write | a mailbox (`local`, `quota_mb`); its password in the answer, once |
| `DELETE /sites/{domain}/mailboxes/{local}` | write | removes a mailbox |
| `POST /sites/{domain}/wordpress` | write | starts a one-click install (`title`, `admin`, `email`) |

- A token acts only on its owner's own sites, also for admins: no token can
  administer the server, and other accounts' sites answer 404.
- Browser sessions never authenticate API calls (Sanctum's stateful mode
  is off), so the API needs no CSRF exemptions.
- Disabled or unverified accounts get 403; their tokens stay but do
  nothing. Plan limits apply as in the panel.
- Audit entries of API changes carry `via: api token "NAME"`; creating and
  revoking tokens is audited.

### Explain this error (step 32)

Off until an admin picks a provider in **admin → AI assistance**
(`panel_settings`, encrypted: `ai.provider`, `ai.anthropic_key`,
`ai.model`, `ai.claude_web_url`, `ai.claude_web_key`, `ai.monthly_cap`).

- **Sources** (`App\Services\Ai\ErrorSources`, all checked on the
  server):
  - a site's error, PHP error or slow log: the last 60 lines with the
    page's search, for the owner or an admin;
  - a failed or interrupted deploy: its error and the last 80 lines of its
    log;
  - an alert: title and message, admins only.
  Text is capped at 12,000 characters (the end is kept). The facts sent
  with it: domain, PHP version, web folder, WordPress, Git deploys and the
  build script.
- **Redaction** (`Redactor`): PEM blocks, credentials in URLs,
  Authorization and bearer values, WordPress `define(...KEY/PASSWORD/SALT)`
  values, `NAME=value` lines (.env), values of secret-looking names
  (password, token, key, secret, auth, session, cookie...; not "using
  password: YES"), and letter-and-digit strings of 32+ characters. The
  redacted text is stored and shown to the user ("What was sent").
- **Reuse and limits**: an explanation of the same text and facts (sha256)
  within 30 days is answered from the earlier one, at no cost, and does
  not count. Otherwise each user has `ai.monthly_cap` explanations a
  calendar month (default 30; failed ones do not count).
- **Anthropic** (official PHP SDK `anthropic-ai/sdk`): one beta Messages
  call with structured output (`output_config.format` json_schema),
  effort `medium`, `fallbacks: "default"` (beta
  `server-side-fallback-2026-07-01`), model Opus 5.5, Sonnet 5.5 or Haiku
  5.5, 120 s timeout and 2 SDK retries. A refusal or a cut-off answer is a
  failed explanation. Rate limits, 5xx and connection errors are retried
  by the job; a refused key is not.
- **claude-web** (the user's own server, `docs/JOBS-API.md` there):
  `POST /api/v1/jobs` with `profile: "error_explain"`, `idempotency_key:
  "mycpanel-explain-ID"`, `input: {source, text, context}`, then `GET
  /api/v1/jobs/{id}` every 5 s until `succeeded`, `failed` or
  `cancelled`, giving up after 15 minutes. The profile must answer the
  same JSON as `Ai::SCHEMA`: `summary`, `likely_cause`, `fix_steps[]`,
  `who_can_fix` (site_owner, server_admin, either, unknown),
  `confidence` (low, medium, high), `notes`. Only those fields are kept,
  and from `usage` only cost, tokens, duration and model. **Check the key**
  calls `GET /api/v1/profiles` and needs `error_explain` in it.
- Job `ExplainError` (`long` queue); the page polls every 2 s. Table
  `error_explanations` (pruned after 90 days). It never changes anything:
  the model gets no tools.

Tested: the redactor (each kind of secret, plain errors unchanged); with
a fake Anthropic API through the real SDK: the request (model, structured
output, effort, fallbacks, beta header, no secret in the body), the
answer, reuse, the cap, a refusal; with a fake claude-web: submit, polling
to the answer, kept fields; who may explain what (other owners' sites,
access logs, alerts for admins only, succeeded deploys refused); the
admin page (validation, keys encrypted and never shown, the profile
check, removing keys, admins only).

### MCP server (step 31)

`mycpanel-mcp` (`agent/cmd/mycpanel-mcp`, package `agent/internal/mcp`,
standard library only) gives AI assistants a mycpanel account through the
REST API. It holds no power of its own: every panel call carries the
user's API token, so the token's abilities, the owner-only rule, plan
limits and the audit log (`via: api token "NAME"`) all apply.

- **Transports.** stdio, one JSON-RPC message per line, with the token in
  `MYCPANEL_TOKEN`; this is the usual way, started by the assistant on the
  user's own computer. Streamable HTTP with `--http ADDR` at `/mcp`: POST
  only, plain JSON answers (no SSE, no sessions), and `202` for
  notifications. Each request brings its own panel token as
  `Authorization: Bearer`, and the program stores none. A browser `Origin`
  other than localhost or `--allowed-origins` gets `403`, which stops DNS
  rebinding. Protocol versions 2025-06-18, 2025-03-26 and 2024-11-05;
  batches are answered.
- **Tools** are a table of REST calls with typed parameters (path, query or
  body). Arguments are checked before the panel is asked: types, ranges,
  enums, unknown names, and no `/` or `..` in path parts.
  - Read tools: whoami, list_sites, get_site_status, get_recent_errors,
    get_site_logs, get_site_stats, list_alerts, list_mailboxes,
    list_databases, list_deployments, list_backups.
  - Write tools: back_up_site, deploy_site, create_mailbox, and
    delete_mailbox (destructive).
  - Write tools are listed only for a token with `write`, which the program
    learns from `GET /me` and caches for a minute. Calling one with a read
    token is refused without asking the panel; the panel refuses it anyway.
  - Panel errors (401, 404, 422 with the field errors) come back as tool
    errors the assistant can read. The panel's address must be https unless
    it is localhost; `--ca-file` trusts a self-signed panel.
- **Panel endpoints added** (read): `GET /alerts`, `GET
  /sites/{domain}/status`, `GET /sites/{domain}/errors` (the error and PHP
  error logs together; a missing log is reported per file),
  `GET /sites/{domain}/backups`. Write: `POST /sites/{domain}/backups`
  (409 while one is queued).
- **Release**: `mycpanel-mcp-{linux,darwin}-{amd64,arm64}` and
  `mycpanel-mcp-windows-amd64.exe` are in the release and its signed
  checksums. The server installer does not install it.

Tested: the protocol (initialize and version negotiation, notifications,
batches, unknown methods, stdio framing with a bad line), the tool list by
token ability, argument checks and the exact panel requests, refused
writes, panel errors, HTTP (no token, a foreign Origin, allowed origins,
202, GET refused); the new endpoints, including owner-only checks.
End to end against a dev panel: a stdio session with a read token, and
HTTP with a write token.

### Git deploys (step 27)

Agent flag `--deploy` (needs `--webserver`; the installer's `deploy`
feature adds `git`, `openssh-client`, `composer` and `unzip`).

- **Everything in the site's folder is done as the account**: the agent
  runs itself as `deploy-helper HOME SITE_DIR` through `systemd-run --uid
  --slice --pipe` (like the file manager's helper), with the request as
  the first line of stdin and the result as the last line of stderr;
  stdout is the log, where the build writes too. The agent (root) writes
  only its own state: `STATE/deploys/DOMAIN/ID.json` and `ID.log` (capped
  at 4 MiB, the newest 50 runs kept).
- **Layout** in `~/domains/DOMAIN`: `public_html` becomes a relative link
  to `deploy/releases/NAME` (switched with one rename of a new link);
  `deploy/repo.git` is a bare cache of the branch; `deploy/shared/` holds
  what survives releases (linked in after unpacking, seeded from the
  first release); `deploy/meta/NAME.json` the commit and message;
  `deploy/.ssh/` the ed25519 deploy key and `known_hosts`. A real
  `public_html` from before the first deploy becomes the release
  `before-deploy`. The vhost, the web folder setting, apps and cron need
  no change: nginx already passes `$realpath_root` to PHP; PHP-FPM is
  reloaded after every switch so no worker keeps the old release's paths.
- **A run** (`POST /v1/deploy/start`, answered at once; followed with
  `GET /v1/deploy/status?offset=`): flock on `deploy/.lock`; host keys
  pinned with `ssh-keyscan` on first contact (TOFU, fingerprints shown in
  the panel, "forget" to re-pin); `git fetch` of the one branch with
  `GIT_SSH_COMMAND` (the key, `StrictHostKeyChecking=yes`, `BatchMode`),
  `GIT_ALLOW_PROTOCOL=https:ssh`, no system config; `git archive | tar`
  into `releases/.new-NAME`; shared links; the build with `sh -e -x` in
  its own process group (killed at the time limit), `PATH` with
  `deploy/bin/php` linked to the site's PHP version; rename into place;
  switch; prune. Then the agent reloads the account's PHP-FPM master,
  restarts the site's enabled apps and, with a health path, asks the
  local web server (HTTPS with SNI when the site has a certificate) up
  to 3 times: a connection error or a 5xx switches back to the previous
  release and fails the run. One run per site; a run interrupted by an
  agent restart is marked so at the next start (the switch is atomic, so
  the site is on one release or the other).
- **Addresses** accepted: `user@host:path`, `ssh://` (no password) and
  `https://` (a token in it is hidden in the panel and the audit log);
  nothing starting with `-`, no `ext::`/`file://` or shell characters.
  Branches as git's rules (no `..`, `-` first, `.lock`…). Build commands
  are never in the agent's audit log.
- **Panel**: `site_deploys` (settings, `hook_id` in the webhook address,
  encrypted secret, public key, pinned fingerprints) and `deployments`
  (one per run: trigger, state, commit, release, error). `RunDeployment`
  starts the run on the default queue and re-queues itself every 5 s
  until it ends (no worker is held during a build; `retryUntil` 4 h, a
  job that gives up marks the run interrupted). A failed run raises the
  alert `deploy:DOMAIN` for the owner; a good one resolves it. A deploy
  that is still queued takes later requests for the branch.
- **Webhook** `POST /api/hooks/deploy/{hook_id}` (no login, 30/min):
  `X-Hub-Signature-256` (GitHub, also Gitea/Forgejo), `X-Gitea-Signature`/
  `X-Forgejo-Signature`/`X-Gogs-Signature` (HMAC-SHA256 of the body) or
  `X-Gitlab-Token` (the secret), compared in constant time; an unknown
  address and a bad signature get the same 403. `ping` answers pong; only
  pushes to the deployed branch, when automatic deploys are on, queue a run.
- **API**: `POST /api/v1/sites/{domain}/deploy` (write) and
  `GET /api/v1/sites/{domain}/deployments` (read).
- **Off**: the live release is renamed to `public_html` with the shared
  files moved back in, then `deploy/` goes (preview first, typed
  confirmation). WordPress installs are refused on a site deployed from Git.

Tested: the helper against real git repositories (`file://`, allowed in
tests only): first deploy keeping the old site, shared files across
deploys, failing builds leaving the site alone, the build time limit
killing the process group, pruning, redeploying an older commit, health
check rollback, rollback, turning off, one run at a time, recovery after
a restart, key creation and rotation, and the address and branch rules;
the routes (validation, nothing secret in the audit log); the panel
(settings, webhook signatures and branches, the job's states, alerts,
rollback, turning off, the API, the WordPress guard).

### Staging copies (step 28)

**Staging** (owners: their sites) copies a site to `LABEL.DOMAIN`
(`staging` by default), a second site of the same account, behind a
password, and pushes it back after a preview.

- **Agent** `POST /v1/backups/copy` (package `backup`, under its
  one-at-a-time lock): both sites must belong to the same account. Files
  are archived as the account (logs excluded), unpacked as the account
  beside the target and swapped in by the restore's own steps (the
  target's logs stay, its previous files stay as
  `.DOMAIN.pre-restore-TIME` until the next restore or copy).
  `keep_files` (relative paths, never `logs/` or outside the folder) keep
  the target's own copies, put in as the account (`cp -a` via `runuser`);
  a file the target lacks is left out. Databases are dumped
  (`DumpTo`) and loaded with `RestoreSteps` (safety dump, drop, re-create,
  load). One plan, one rollback: a failed load also undoes the file swap.
  Sites deployed from Git (a `public_html` link) are refused for files.
- **Addresses in MySQL dumps** are rewritten while streaming the gzipped
  dump (`RewriteMySQLDump`): each single-quoted literal is unescaped,
  changed and escaped again the way mysqldump writes it. A host is
  replaced only where it starts an address (`//HOST`, JSON's `\/\/HOST`,
  URL-encoded `%2F%2FHOST`) and is not followed by more host characters,
  so e-mail addresses and longer names (`HOST.evil.example`) stay. PHP
  serialized values (WordPress options, widgets, meta) are parsed and
  written back with the new string lengths, also inside serialized
  strings. Values that do not parse are changed as text. Backquoted names
  are renamed only where they name the database or a login
  (`` `db`.`t` ``, `USE`, `DEFINER=`), never tables or columns.
  `-- ` comment lines are copied as they are. PostgreSQL dumps are copied
  unchanged (with a warning when hosts were asked for).
- **Panel**: `site_stagings` (one per live site: host, status, database
  pairs, config files changed, whether a DNS record was added, the copy's
  password encrypted until shown once, the last push). `CreateStaging`
  (long queue, runs once) checks the plan (one more site, the databases),
  creates the site through the agent and `SYSUSER_NAME_stg` databases
  (agent-generated passwords: letters and digits, safe in any config
  quote), copies with hosts `www.DOMAIN` and `DOMAIN` to the copy's host,
  then rewrites `wp-config.php` (`DB_NAME`/`DB_USER`/`DB_PASSWORD`) and
  `.env` (`DB_DATABASE`/`DB_USERNAME`/`DB_PASSWORD`) in the web folder,
  `public_html` and the site folder through the file helper, but only
  when they use a copied database. It changes the addresses in them too,
  and warns when a config still uses a database that was not copied.
  Then it protects `/` (the ACME path stays open), adds A/AAAA records
  like the apex's to the hosted zone (unless the name or `*` exists) and,
  when the live site has HTTPS, queues a certificate. Any failure deletes
  what the run made. `PushStaging` backs up the live site locally first
  (a `BackupRun` row; `keep` raised so no older backup is pruned; made
  once even when it has to wait for the agent's lock), then copies the
  chosen parts back with the changed config files as `keep_files` and
  the copy's host back to the live host (`DOMAIN` or `www.DOMAIN`, the
  site's preferred address by default). A failed push leaves the copy
  ready and says the live site is unchanged. `DeleteStaging` deletes the
  databases (dumped first), the site (the account stays) and the DNS
  record it added.
- Copies of a copy are not offered: staging sites are left out of the
  page's site list.

Tested: the rewriter (addresses, boundaries, serialized data checked by
PHP's own `unserialize`, escapes, names, comments, a cut dump refused);
copying to a copy and back with real `tar` (files, links, logs left in
place, live config kept, safety copies and dumps), a failed load undoing
the file swap, the refusals (other account, itself, foreign or doubled
databases, paths outside the folder, Git sites); the route; the panel
(config rewriting, the page's rules, plan limits, the job end to end with
DNS and HTTPS, undo on failure, Git sites, the preview and typed
confirmation, the backup before the push, a failed push, deletion).

### Backup restore tests (step 30)

- **Agent** `POST /v1/backups/verify` `{"domain","destination","id"}` (the
  newest complete backup when `id` is empty; 404 when there is none) takes
  the backups lock like a restore. It downloads (S3) and checks every file
  against the manifest with the restore's own code. It then unpacks the
  files archive as the site's account into `~/domains/.DOMAIN.verify-ID`
  (its web folder must be in it) and removes it. Each database dump is
  loaded by `databases.CheckDump` into a throwaway database
  (`mcv_` + 12 hex). MySQL: created without any grant and loaded as root.
  PostgreSQL: owned by the dump's own login so `pg_restore --role` works,
  refused if that login is gone. Its tables are counted and the database
  dropped; leftovers of an interrupted test are dropped by the next one.
  `mail.json` and the zone files are parsed, and the mail archive is read
  in full. A failed check is a result (`status: failed` with the checks),
  not an error, so the panel can show which part failed.
- **Panel**: `restore_tests` (one row per test: destination, backup id,
  status, checks). `mycpanel:test-restores` runs daily at 04:30. For each
  active site whose last test is older than `restore_test.days`
  (`panel_settings`, default 7, 0 off), it queues `RunRestoreTest` on the
  backups queue, at the destination of the site's last good backup. Sites
  never backed up are skipped. The job waits while the agent is busy
  (409). "Nothing to test" is not a failure. A failed test raises
  `restore-test:DOMAIN` (warning, for the owner too), and a pass resolves
  it. The Backups page shows the latest test with its checks and a "Test
  the newest backup now" button. Backup settings has the interval and each
  site's latest result.

Tested: verify with real `tar` (the newest picked, checks, nothing left
behind, the site untouched, a failed load and a damaged archive reported
as failed checks); `CheckDump` against real MySQL 8 and PostgreSQL 18 via
`scripts/test-db-servers.sh` (tables counted, no scratch database or grant
left, a broken dump refused); the route; the panel (due sites and their
destination, the interval and turning it off, alerts and resolution, a
busy agent, nothing to test, the page and its permissions).

### Kept accounts and deleting panel accounts

Deleting a site without its system user used to leave an account nobody
managed when it was the account's last site: the agent forgot it with the
site's record and refused to give it a new site. Now the agent remembers
it (`state/domains/kept-accounts/USER.json`), lists it
(`GET /v1/accounts/kept`), lets a new site reuse it, and deletes it on
request (`POST /v1/accounts/delete`: cron jobs, SFTP keys and limits go
through the usual removal hooks, then `userdel --remove`). Only accounts it
recorded this way can be deleted through that call.

The panel keeps the owner of each kept account (`kept_accounts`, a foreign
key that refuses deleting the owner) and lists them on the Domains page
with **Delete with its files**. A customer deletes their own panel account
only when they own nothing on the server (`App\Hosting\AccountDeletion`):
no sites (other than failed ones, which left nothing), databases or kept
accounts. Deleting it also removes failed site entries, API tokens and
sessions; passkeys go by their foreign key.

### Self-update (step 25)

- **Finding releases**: with `--updates` the agent lists GitHub's releases
  (`--update-api`) on the chosen channel (stable: releases; beta:
  pre-releases too), 10 minutes after starting and then daily, and on
  "Check now". The answer is kept in `update-check.json`; the choices
  (automatic or not, channel) in `update.json`, both in the state dir.
- **Trust**: the Ed25519 release key is built into the agent at release
  time (`-X main.releasePubKey`, the same key `install.sh` carries). The
  agent downloads `SHA256SUMS` and its signature, refuses the release unless
  the key signed it, then downloads `install.sh`, its agent binary and the
  panel archive and refuses any file whose checksum differs. An agent built
  without a key lists updates but installs none.
- **Installing**: the agent starts the checked `install.sh --update
  --from-dir DIR --pubkey KEY` as the transient unit `mycpanel-update`
  (`systemd-run`): outside the agent's sandbox, and unaffected when the
  installer restarts the agent. The installer reuses the saved settings,
  checks the files again, and before changing anything backs up the agent
  binary, the panel's units, `.env`, the SQLite database (`.backup`, consistent
  while the panel runs), `/etc/mycpanel` and which release was current, to
  `/var/lib/mycpanel/update-backups/` (newest 3 kept). It then installs as on
  any rerun: packages a new version needs, agent, panel release, migrations,
  workers, and checks the result (the agent reports the new version, the
  panel answers `/up`).
- **Rolling back**: any failure after the backup puts all of it back
  (binary, units, `/etc/mycpanel`, `.env`, database, `current`), restarts
  the services and reports `rolled-back` with the reason. Sites are never
  touched by an update. Progress goes to `update-run` (state, from, to,
  times, message), which the panel shows; a run whose unit disappeared
  without reporting is shown as failed. Automatic updates do not retry a
  version that failed.
- **Panel**: Admin → Updates (installed/available version, release notes,
  "Update now", automatic updates, channel, the last run; polls while an
  update runs since the panel itself restarts); the Setup page shows an
  available or failed update.

### Firewall and fail2ban (step 21)

The `firewall` package keeps its rules in one nftables table,
`inet mycpanel`, with an input chain whose policy is drop:
- addresses in the `blocked4`/`blocked6` interval sets are dropped first,
  even on established connections;
- then established and related traffic, loopback, ICMP/ICMPv6 and DHCP
  replies are let through;
- then each opening: the SSH ports from `sshd_config` and its drop-ins
  (always), the ports of the enabled features (sites 80/443, `--panel-port`,
  DNS 53/udp+tcp, mail 25/465/587/993/995 once set up, webmail's port), and
  the administrator's rules (port or range, TCP/UDP, optional source
  addresses, a note).

Each change replaces the table in one transaction (`table …; delete table
…; table … { … }` through `nft -f`). It is checked with `nft -c` first,
then applied live. A timer then puts the previous rules back after 2
minutes unless the panel confirms with the change's token. The panel
confirms from a second browser request, so a change that cuts the
administrator off undoes itself. Only confirmed rules are written to
`/etc/mycpanel/firewall.nft` and loaded at boot by
`mycpanel-firewall.service`, so a reboot also restores the last good set.
Turning the firewall off removes the table and the unit at once. The
agent refuses to filter while ufw (`ENABLED=yes`) or firewalld is active.

fail2ban gets `jail.d/mycpanel.conf` with one section per jail:
- `sshd` (the SSH ports);
- `postfix-sasl` and `dovecot`, when mail is set up (backend systemd,
  since Debian 12 has no auth.log);
- `mycpanel-panel`, which reads the panel's `auth-failures.log`. Laravel
  appends `TIME±HH:MM mycpanel login failed from IP` on every failed login
  or two-factor code, and the filter's `datepattern` reads the offset, so
  the age of a failure is right whatever the server's timezone.

Each jail bans with `nftables-multiport`, and repeat offenders can get
longer bans (`bantime.increment`, at most a week). The configuration is
tested with `fail2ban-client -t` before fail2ban reloads, and restored if
the test fails. The page lists each jail's banned addresses and can unban
them.

Laravel requires admins to have two-factor authentication or a passkey
(`EnsureAdminHasTwoFactor`, `REQUIRE_ADMIN_2FA`). Until they do, every
page except the security settings redirects there.

Tested:
- with real nftables 1.1.3 as root in a container: check mode, apply,
  rollback after the deadline, confirm, the boot file reloading over live
  rules, disabling;
- with real traffic between containers: SSH and web ports open to all, a
  custom port only from its allowed address, everything else dropped, a
  blocked address cut off entirely;
- with real fail2ban 1.1: `fail2ban-client -t` accepts the jails, and
  `fail2ban-regex` matches the panel's lines with UTC and +02:00 offsets
  at the same instant;
- in the browser: an apply was confirmed by the page's follow-up request.

## Roadmap

| Step | Laravel | Agent |
|---|---|---|
| 0 (done) | — | skeleton, sysinfo, service status, audit, tests |
| 1 (done) | `web/` scaffolded, `AgentClient`, dashboard showing `system/info` | — |
| 2 (done) | auth/RBAC ported from Node, plus an append-only audit log of auth, security and account events; see `web/README.md` | — |
| 3 (done, polling) | monitoring page (`wire:poll` every 3 s), log viewer with filters, auto-refresh and download | metrics, process list, service list, log tail (read-only). Reverb push and start/stop/restart came in step 9 |
| 4 (done) | domains page: preview (dry run) then create, live status, retry/discard, delete with typed confirmation and optional account removal; "My sites" for owners; queued jobs; audit entries | per-site system users, nginx and Apache vhosts, config test before reload, rollback, ownership records, sandbox mode |
| 4b (done) | PHP version (default newest) and web directory on create; Settings dialog to switch PHP version / turn PHP on or off with its own preview; `UpdateDomain` job | per-owner PHP-FPM pools, update operation, gzip/caching/dotfile rules, log rotation, backup pruning. See "What a site gets" |
| 5 (done) | databases page: preview then create, password shown once, reset (with password confirmation), delete with typed confirmation (queued dump + drop), sizes; "My sites" lists own databases with connection details and self-service password reset | MySQL/MariaDB and PostgreSQL engines, scoped grants, connection caps, SCRAM verifiers, dump before drop, ownership records, account-deletion guard. **One login per database**: extra logins or read-only users per database are part of step 8 |
| 6 (done) | HTTPS dialog with preview (redirect, www, HSTS with a warning), queued `ConfigureHttps` job, certificate badge (days left, renewal errors) on domains and "My sites", hourly sync + attention audit | ACME client, challenge webroot alias in every vhost, DNS preflight, TLS/HTTP2/HSTS vhosts, rollback, renewal loop, certificate cleanup on delete, `mycpanel-devca` for local HTTPS. **Not covered**: DNS-01 (wildcards), uploading your own certificate: see step 14 |
| 7 (done) | admin "SFTP access" page (enable/disable with preview); "My sites": connection command, add/remove keys, set password shown once (with password confirmation); audit entries | `Match Group` drop-in tested before reload, chroot-ready homes, root-owned key files with validation, `chpasswd` via stdin, session termination on disable, key cleanup on account deletion |
| 8 (done) | PHP limits and extensions list in the Settings dialog; "Logins & remote access" page per database (admins and owners: add/delete logins, remote addresses with preview, password resets shown once after password confirmation); "Cron jobs" page (owners for their accounts, admins for all); audit entries | per-site pools with limits (body limit and timeouts follow), legacy pool migration, extra logins, remote allowlists (MySQL accounts, PostgreSQL hba include validated before reload), cron with timeout/flock/logging |
| 9 (done) | service table on the monitoring page with previewed actions (typed name for critical stops, test output or journal on failure), audit entries; live monitoring over Reverb with a publisher that works only while someone watches, polling fallback | per-unit policies (SSH reload-only, agent never), config test before start/restart/reload, state confirmation, impact preview, auto-allowlisted PHP-FPM and web server units, sandboxed systemd |
| 10 (done) | Backups page for owners and admins: back up now, list, streamed downloads, restore after a verified check and typed confirmation; admin backup settings: S3 destination (tested on save), schedules, recent runs; separate backups queue | per-site archives (as the owner) plus database dumps, manifest with checksums, local and S3 (SigV4, multipart), retention, verified restore with safety copies and full rollback |
| 11 (done) | admin "Resource limits" page (defaults and per-account limits with preview, usage, quota status, rescan); usage on "My sites"; audit entries | per-account slices and login-slice drop-ins (CPU, memory, processes), disk quotas with a scan fallback, per-account PHP-FPM masters in the slice (with migration), cron through `systemd-run` in the slice (with migration), dynamic service allowlist |
| 12 (done) | admin "Import from Virtualmin" wizard: upload or incoming folder, analysis, choices (system users, owners, sites, PHP, web directory), preview, apply, rollback; imported sites and databases in the panel; audit entries | backup reader (both layouts, gzip/bzip2/zstd/zip), analysis, journaled apply through the site/database/cron managers with automatic undo, foreign-dump filtering, in-stream config rewrites, rollback |
| 13 (done) | DNS page (owners and admins: host a zone, records editor, DNSSEC with DS records, typed deletion); Mail page (turn mail on, mailboxes with passwords shown once, quotas and usage, forwarders and catch-all, records to publish, public DNS check, client settings); admin "Mail & DNS settings" (name servers and glue, server addresses, secondaries, mail host name, certificate, size limit, teardown); audit entries | BIND primary zones checked before reload, managed records, DNSSEC, secondaries; Postfix virtual domains with LMTP to Dovecot 2.3/2.4, authenticated submission, OpenDKIM, quotas, aliases; site deletion and certificate hooks. **BIND only** (see Decisions) |
| 14 (done) | HTTPS dialog: Let's Encrypt over HTTP or DNS (wildcards), or an uploaded certificate (checked in the preview, installed directly); "also cover mail.domain"; badges for wildcard and uploaded certificates, 30-day warnings for uploads; mail page shows mail.domain when covered | DNS-01 through hosted zones (records published, served by every name server, removed), delegation check, uploads with chain ordering and key checks, previous certificate restored on failure, SNI in Postfix (postmap -F) and Dovecot, rebuilt on renewal |
| 15 (done) | Files page (owners: their accounts; admins: all): browse, editor with change detection, uploads, downloads, rename/move, copy, delete, permissions, extract, compress; long operations queued; audit entries | file helper run as the account in its slice (`systemd-run --pipe`), paths resolved with `openat2(RESOLVE_IN_ROOT)` like the SFTP chroot, atomic writes, safe archive extraction, streaming read/write routes |
| 16 (done) | "Aliases" dialog on the domains page (checked, previewed, queued `UpdateAliases`), aliases with certificate coverage in the table and on "My sites", alias zones on the DNS page; import wizard: aliases and existing certificates per site; audit entries | aliases in nginx/Apache vhosts (uncovered ones redirect to the site over HTTP), one site per name, certificates extended to aliases (HTTP-01: resolving; DNS-01: hosted zones) with the old one kept if the CA refuses, alias zones in DNS hosting; import of Virtualmin alias domains and ServerAliases, and of existing certificates (upload checks; trusted ones by default) |
| 17 (done) | mail hygiene and comfort | spam filtering (rspamd: scoring, greylisting, per-mailbox Junk), Sieve filters and vacation replies, webmail (Roundcube), outbound limits and abuse controls (per-account send rates, signing mail sent by local PHP/sendmail), SRS for forwarders so forwarded mail passes SPF |
| 18 (done) | mail and DNS in backups and imports | mailboxes, forwarders, DKIM keys and zones in site backups and restores; Virtualmin mail users, aliases and zones carried over by the import; mail for alias domains (mail to an alias reaching the site's mailboxes) |
| 19 (done) | DNS-01 for domains whose DNS is elsewhere | DNS provider APIs (Cloudflare, Route 53, ...) with stored credentials, or a CNAME from `_acme-challenge` into a zone hosted here, so wildcards work without moving the DNS |
| 20 (done) | alerts | `/admin/alerts`, mail to admins and owners, webhook, sidebar count | disk space per filesystem (homes, state) |
| 21 (done) | firewall, brute-force protection, two-factor for admins | firewall page (ports per feature), fail2ban jails, admins must set up two-factor | nftables/ufw rules, fail2ban jails for SSH, mail and the panel |
| 22 (done) | remove the Node/React prototype | README around the current setup | — |
| 23 (done) | app processes | Apps page (owners: their sites): add, edit, start/stop/restart, output, delete; alert when an app crashes for good or keeps restarting | `--apps`: systemd service per app in the account's slice, port on 127.0.0.1, path or whole site proxied by nginx/Apache with WebSockets, Laravel presets, restart on PHP version change |
| 24 (done) | installer | Setup page (what is left to do: certificate, workers, mail, reverse DNS, port 25, quotas, off-site backups) | `install.sh` for Debian 13+ / Ubuntu 26.04+ from signed releases; the agent serves the panel on 8443 (`--panel-root`) with its own certificate |
| 25 (done) | self-update | "update available" on the Setup page; one-click update | the agent downloads a release, checks its signature, backs up, switches panel and agent, migrates, checks health, rolls back on failure; optional automatic updates, stable/beta channel |
| 26 (done) | features for hosting customers | redirects, protected folders, error pages (26a, done), per-site logs and statistics (26b, done), hosting plans (26c, done), one-click WordPress (26d, done), database web UI (26e, done), API tokens and REST API (26f, done) | matching agent operations |
| 27 (done) | Git deploy | "Git deploy" page (owners: their sites): repository, branch, presets (Laravel, Node, static), build commands, shared files, releases to keep, health check; deploy key and pinned host keys; webhook (GitHub, GitLab, Gitea/Forgejo) and API; live log; rollback to any kept release; turn off | `--deploy`: fetch with a per-site key, build as the account in its slice, atomic switch of `public_html`, PHP-FPM reload and app restart, health check with automatic rollback |
| 28 (done) | staging copy of a site | "Staging" on My sites: clone a site (files, its databases with names rewritten in its config, PHP settings) to `staging.DOMAIN` or another subdomain, protected by a password; push files and/or databases back to the live site after a preview, with a backup of the live site first; delete the copy | copy a site's folder and databases into a new site of the same account, search-and-replace of the host name in WordPress databases (serialized data safe), push-back through the backup/restore path |
| 29 (done) | Telegram alerts and an outside heartbeat | Telegram as an alert channel next to mail and the webhook (bot token and chat id, a test message), per-owner opt-in; a heartbeat URL (healthchecks.io or a self-hosted Healthchecks) pinged every minute by the scheduler, so a server that is down is noticed outside it: the heartbeat service sends that alert, to Telegram too | — |
| 30 (done) | backup restore test | weekly (configurable) restore of the newest backup of each site into a scratch folder and scratch databases, checked (manifest checksums, archive lists, database import) and removed; alert when it fails; result on the backups pages | restore into a scratch location without touching the site; scratch databases dropped after the check |
| 31 (done) | MCP server | `mycpanel-mcp`: a small separate program speaking MCP (stdio and HTTP) that exposes the REST API as tools for AI assistants (sites, logs, statistics, mailboxes, deploys, backups); acts with an API token, so the token's read/write ability and the audit log apply; read endpoints added where the API lacks them (site status, recent errors, alerts) | — |
| 32 (done) | "Explain this error" | optional, off until an admin enters an Anthropic API key or a claude-web Jobs API key (profile error_explain): a button on site logs, failed deploys and alerts sends the error lines and the site's settings (never secrets: passwords, keys and `.env` values are removed first) and shows a likely cause and fix; read-only, never changes anything; usage counted per user with a monthly cap; the docs list exactly what is sent | — |

Every step ships with the operational pieces it needs to run well (tests
against the real tool's parser, log rotation, cleanup, limits); anything
that affects functionality or performance is listed here as a step, never
left as a footnote.

## Decisions

- **JSON over a Unix socket instead of gRPC for now.** Stdlib only, trivially
  callable from PHP, `curl`-debuggable. Streaming (Phase 3) can use SSE or
  upgrade to gRPC when needed.
- **Polling instead of WebSockets for now.** One agent call per 3 s per open monitoring page is cheap and needs no extra daemon. Revisit with SSE from the agent plus Reverb when many admins watch at once.
- **Go 1.21 compatible** (no 1.22 routing features) so it builds with the
  toolchain tarball already on this machine.
- **BIND only for DNS.** PowerDNS adds a database or its own backend and API to run; BIND reads plain zone files we can check with its own tools before every reload, and is packaged everywhere. Supporting a second server would double the tests for no feature users see.
- **Allowlists over blocklists** for services, paths and operations.
