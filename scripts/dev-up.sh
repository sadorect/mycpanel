#!/usr/bin/env bash
# Local preview of the whole panel, without root and without touching the
# real system: the agent runs in --sandbox mode (configs written under
# $STATE/sb, privileged commands simulated), a dev ACME CA issues
# certificates, and throwaway MySQL/PostgreSQL servers run as your user.
#
#   scripts/dev-up.sh            start everything (Ctrl-C stops it all)
#   PORT=8100 scripts/dev-up.sh  web port (default 8100)
#
# Then open http://localhost:$PORT and log in with an admin created by
#   cd web && php8.5 artisan mycpanel:make-admin you@example.com
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
STATE=${STATE:-$HOME/.cache/mycpanel-dev}
PORT=${PORT:-8100}
GO=${GO:-go}
# mysqld's AppArmor profile only lets it write to a few places (e.g. /tmp):
# the throwaway database servers keep their data there (gone after a reboot)
DB=${DB:-/tmp/mycpanel-dev-$(id -u)}
mkdir -p "$STATE" "$DB"
for p in "$PORT" 14000 18080 8081; do
  if ss -ltn "sport = :$p" | grep -q LISTEN; then echo "port $p is already in use (set PORT=... for the web port)"; exit 1; fi
done
pids=()
cleanup() {
  echo; echo "stopping..."
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  [ -f "$DB/my/pid" ] && kill "$(cat "$DB/my/pid")" 2>/dev/null || true
  [ -n "${PGBIN:-}" ] && "$PGBIN/pg_ctl" -D "$DB/pg/data" -m fast stop >/dev/null 2>&1 || true
}
trap cleanup EXIT INT TERM

# --- agent binaries
if [ ! -x "$ROOT/agent/bin/mycpanel-agent" ] || [ -n "${REBUILD:-}" ]; then
  (cd "$ROOT/agent" && $GO build -o bin/mycpanel-agent ./cmd/mycpanel-agent && $GO build -o bin/mycpanel-devca ./cmd/mycpanel-devca)
fi

# --- throwaway database servers
DBFLAGS=()
if command -v mysqld >/dev/null; then
  mkdir -p "$DB/my"
  [ -d "$DB/my/data" ] || mysqld --no-defaults --initialize-insecure --datadir="$DB/my/data" --log-error="$DB/my/init.log"
  mysqld --no-defaults --datadir="$DB/my/data" --socket="$DB/my/mysql.sock" --skip-networking \
    --pid-file="$DB/my/pid" --log-error="$DB/my/err.log" --mysqlx=OFF &
  for _ in $(seq 30); do [ -S "$DB/my/mysql.sock" ] && break; sleep 1; done
  DBFLAGS+=(-mysql-socket "$DB/my/mysql.sock"); ENGINES=mysql
fi
PGBIN=$(ls -d /usr/lib/postgresql/*/bin 2>/dev/null | sort -V | tail -1 || true)
if [ -n "$PGBIN" ]; then
  mkdir -p "$DB/pg"
  if [ ! -d "$DB/pg/data" ]; then
    "$PGBIN/initdb" -D "$DB/pg/data" -U postgres --auth=trust -E UTF8 --locale=C.UTF-8 >/dev/null
    printf "local all postgres trust\nlocal all all scram-sha-256\n" > "$DB/pg/data/pg_hba.conf"
  fi
  "$PGBIN/pg_ctl" -D "$DB/pg/data" -o "-k $DB/pg -c listen_addresses=''" -l "$DB/pg/log" -w start >/dev/null
  DBFLAGS+=(-pg-host "$DB/pg" -pg-runas ""); ENGINES=${ENGINES:+$ENGINES,}postgresql
fi
[ -n "${ENGINES:-}" ] && DBFLAGS+=(-databases "$ENGINES")

# --- dev certificate authority; its HTTP-01 checks hit a tiny server that
# serves the agent's challenge folder (Apache would do this on a real host)
"$ROOT/agent/bin/mycpanel-devca" -listen 127.0.0.1:14000 -http-addr 127.0.0.1:18080 -zone-dir "$STATE/sb/var/lib/bind/mycpanel" -root-out "$STATE/devca-root.pem" > "$STATE/devca.log" 2>&1 &
pids+=($!)
mkdir -p "$STATE/sb/var/lib/mycpanel/acme-webroot"
python3 -m http.server 18080 --bind 127.0.0.1 -d "$STATE/sb/var/lib/mycpanel/acme-webroot" > "$STATE/challenge.log" 2>&1 &
pids+=($!)
sleep 1

# --- agent
rm -f "$STATE/agent.sock"
"$ROOT/agent/bin/mycpanel-agent" -socket "$STATE/agent.sock" -allowed-uids "$(id -u)" -audit-log "$STATE/agent-audit.log" \
  -webserver apache -sandbox "$STATE/sb" -sftp -cron -limits -files -backups -imports -dns -mail -deploy \
  -acme-email dev@example.test -acme-directory https://127.0.0.1:14000/dir -acme-ca-roots "$STATE/devca-root.pem" \
  "${DBFLAGS[@]}" > "$STATE/agent.log" 2>&1 &
pids+=($!)
for _ in $(seq 20); do [ -S "$STATE/agent.sock" ] && break; sleep 0.5; done

# --- Laravel: web server, queue worker (domain/HTTPS jobs), scheduler
cd "$ROOT/web"
export AGENT_SOCKET="$STATE/agent.sock" APP_URL="http://localhost:$PORT"
# PHP's own upload limits (2 MB by default) must allow FILES_MAX_UPLOAD_MB;
# artisan serve's child PHP inherits this extra ini directory
UPLOAD_MB="$(grep -E '^FILES_MAX_UPLOAD_MB=' .env | cut -d= -f2 || true)"; UPLOAD_MB="${UPLOAD_MB:-512}"
mkdir -p "$STATE/php"
printf 'upload_max_filesize = %sM\npost_max_size = %sM\nmax_file_uploads = 50\n' "$UPLOAD_MB" "$((UPLOAD_MB + 16))" > "$STATE/php/99-mycpanel-dev.ini"
export PHP_INI_SCAN_DIR=":$STATE/php"
php8.5 artisan serve --host=127.0.0.1 --port="$PORT" > "$STATE/web.log" 2>&1 & pids+=($!)
php8.5 artisan queue:work --tries=3 > "$STATE/queue.log" 2>&1 & pids+=($!)
# backups and restores: their own worker, so a long backup never holds up site changes
php8.5 artisan queue:work backups --queue=backups --timeout=22000 > "$STATE/queue-backups.log" 2>&1 & pids+=($!)
php8.5 artisan schedule:work > "$STATE/schedule.log" 2>&1 & pids+=($!)
# live monitoring: WebSocket server + the publisher that feeds it
if [ "$(grep -E '^BROADCAST_CONNECTION=' .env | cut -d= -f2)" = reverb ]; then
  php8.5 artisan reverb:start > "$STATE/reverb.log" 2>&1 & pids+=($!)
  php8.5 artisan mycpanel:broadcast-monitoring > "$STATE/broadcast.log" 2>&1 & pids+=($!)
fi

cat <<EOF

  mycpanel dev preview: http://localhost:$PORT
  sandbox files (generated vhosts, pools, sshd, certs): $STATE/sb
  logs: $STATE/*.log      Ctrl-C stops everything
EOF
wait
