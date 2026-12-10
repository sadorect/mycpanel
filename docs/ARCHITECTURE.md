# mycpanel Architecture (Laravel control plane + Go host agent)

Status: Go agent v0.3.0: monitoring, processes, logs and domain management (first write operations). Laravel 13 control plane done through auth/RBAC: Livewire starter kit (Fortify), admin user management, captcha, agent-backed dashboard, live monitoring page, log viewer, auth/account audit log and domain management (admin only), plus a "My sites" page for owners.
The existing Node/React code (`backend/`, `frontend/`) is the legacy prototype
and will be retired once auth and files are ported.

## Two halves

```
 Browser ──HTTPS──▶ Laravel (web/)  ──Unix socket, JSON──▶ mycpanel-agent (agent/)
                    unprivileged       peer-uid checked      root / narrow caps
                    UI, auth, RBAC,    closed op set         OS: users, vhosts,
                    queues, audit,     audit log             services, DBs, backups
                    billing
                      │
                   Postgres/MySQL + Redis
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
| `POST /v1/domains` `{"domain","user","dry_run"}` | create a site: system user (no shell), docroot, vhost, config test, reload. Dry run returns the plan and rendered config. Repeating a satisfied request returns `unchanged` |
| `POST /v1/domains/delete` `{"domain","remove_user","dry_run"}` | back up and remove the vhost, test, reload; files kept unless `remove_user` and no other site uses that account (then the account and home go, as the last, irreversible step) |

Domain management is enabled with `--webserver nginx|apache` (`--home-base`, `--state-dir` adjust paths; `--sandbox DIR` for development). Write requests must be `application/json`, at most 64 KiB, with no unknown fields; 409 means a conflict with something mycpanel did not create, 422 means the web server rejected the config (its own output is returned and the change was rolled back).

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

For development, `--sandbox DIR` roots every path under `DIR` and simulates
the privileged commands (useradd, config test, reload), so the full flow runs
without root and without touching the real host.

## Roadmap

| Step | Laravel | Agent |
|---|---|---|
| 0 (done) | — | skeleton, sysinfo, service status, audit, tests |
| 1 (done) | `web/` scaffolded, `AgentClient`, dashboard showing `system/info` | — |
| 2 (done) | auth/RBAC ported from Node, plus an append-only audit log of auth, security and account events; see `web/README.md` | — |
| 3 (done, polling) | monitoring page (`wire:poll` every 3 s), log viewer with filters, auto-refresh and download | metrics, process list, service list, log tail (read-only). **Deferred:** WebSocket/SSE push (Reverb) and start/stop/restart, which need per-unit action policy (never allow stopping `ssh` or the agent) and dry-run |
| 4 (done, HTTP only) | domains page: preview (dry run) then create, live status, retry/discard, delete with typed confirmation and optional account removal; "My sites" for owners; queued jobs; audit entries | per-site system users, nginx and Apache vhosts, config test before reload, rollback, ownership records, sandbox mode. **Next:** HTTPS (with step 7's certificates), PHP-FPM pool per user, backup pruning, SFTP for owners |
| 5 | databases UI | MySQL/Postgres create/drop/grant |
| 6 | Virtualmin import wizard | backup parser: dry-run analysis, apply, rollback log |
| 7 | mail/DNS/SSL UIs | wrap Postfix/Dovecot, BIND/PowerDNS, certbot/lego |
| 8 | file manager (port) | scoped file ops under account roots |

## Decisions

- **JSON over a Unix socket instead of gRPC for now.** Stdlib only, trivially
  callable from PHP, `curl`-debuggable. Streaming (Phase 3) can use SSE or
  upgrade to gRPC when needed.
- **Polling instead of WebSockets for now.** One agent call per 3 s per open monitoring page is cheap and needs no extra daemon. Revisit with SSE from the agent plus Reverb when many admins watch at once.
- **Go 1.21 compatible** (no 1.22 routing features) so it builds with the
  toolchain tarball already on this machine.
- **Allowlists over blocklists** for services, paths and operations.
