# mycpanel Architecture (Laravel control plane + Go host agent)

Status: Go agent skeleton (v0.1.0, read-only) done. Laravel 13 control plane done through auth/RBAC: Livewire starter kit (Fortify), admin user management, captcha, agent-backed dashboard (admin only).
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
| `GET /v1/services/{name}` | `systemctl is-active` for allowlisted units |

Errors are `{"error": "..."}` with 403 (not allowed) or 500 (internal, detail only in the audit log).

Try it:
```
cd agent && make build
./bin/mycpanel-agent --socket /tmp/a.sock --allowed-uids $(id -u) --audit-log -
curl --unix-socket /tmp/a.sock http://a/v1/system/info
```

## Roadmap

| Step | Laravel | Agent |
|---|---|---|
| 0 (done) | — | skeleton, sysinfo, service status, audit, tests |
| 1 (done) | `web/` scaffolded, `AgentClient`, dashboard showing `system/info` | — |
| 2 (done) | auth/RBAC ported from Node, see `web/README.md` (auth audit log still to do) | — |
| 3 | monitoring page (Reverb) | metrics stream, process list, log tail (read-only) |
| 4 | domains UI | per-domain system users, Nginx/Apache vhost templates with `nginx -t` before reload |
| 5 | databases UI | MySQL/Postgres create/drop/grant |
| 6 | Virtualmin import wizard | backup parser: dry-run analysis, apply, rollback log |
| 7 | mail/DNS/SSL UIs | wrap Postfix/Dovecot, BIND/PowerDNS, certbot/lego |
| 8 | file manager (port) | scoped file ops under account roots |

## Decisions

- **JSON over a Unix socket instead of gRPC for now.** Stdlib only, trivially
  callable from PHP, `curl`-debuggable. Streaming (Phase 3) can use SSE or
  upgrade to gRPC when needed.
- **Go 1.21 compatible** (no 1.22 routing features) so it builds with the
  toolchain tarball already on this machine.
- **Allowlists over blocklists** for services, paths and operations.
