#!/usr/bin/env bash
# Starts throwaway MySQL and PostgreSQL instances as the current user (no
# root; sockets, plus TCP on 127.0.0.1 at free ports for the remote-access
# tests) and runs the agent's real-server tests against them. Never touches
# a system database server.
#   scripts/test-db-servers.sh [go test args...]
set -euo pipefail
DIR=$(mktemp -d "${TMPDIR:-/tmp}/mycpanel-dbtest.XXXXXX")
PGBIN=$(ls -d /usr/lib/postgresql/*/bin 2>/dev/null | sort -V | tail -1)
cleanup() {
  [ -f "$DIR/my/pid" ] && kill "$(cat "$DIR/my/pid")" 2>/dev/null || true
  [ -n "$PGBIN" ] && "$PGBIN/pg_ctl" -D "$DIR/pg/data" -m fast stop >/dev/null 2>&1 || true
  sleep 1; rm -rf "$DIR"
}
trap cleanup EXIT
mkdir -p "$DIR/my" "$DIR/pg"
freeport() { python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])'; }

if command -v mysqld >/dev/null; then
  mysqld --no-defaults --initialize-insecure --datadir="$DIR/my/data" --log-error="$DIR/my/init.log"
  MYPORT=$(freeport)
  mysqld --no-defaults --datadir="$DIR/my/data" --socket="$DIR/my/mysql.sock" --bind-address=127.0.0.1 --port="$MYPORT" --skip-name-resolve \
    --pid-file="$DIR/my/pid" --log-error="$DIR/my/err.log" --mysqlx=OFF &
  for _ in $(seq 30); do [ -S "$DIR/my/mysql.sock" ] && break; sleep 1; done
  export MYCPANEL_TEST_MYSQL_SOCKET="$DIR/my/mysql.sock" MYCPANEL_TEST_MYSQL_PORT="$MYPORT"
fi
if [ -n "$PGBIN" ]; then
  "$PGBIN/initdb" -D "$DIR/pg/data" -U postgres --auth=trust -E UTF8 --locale=C.UTF-8 >/dev/null
  # superuser trusted on the socket; every site login must present its password
  # TCP from 127.0.0.1 is allowed only by rules the agent adds (mycpanel_hba.conf)
  printf "local all postgres trust\nlocal all all scram-sha-256\n" > "$DIR/pg/data/pg_hba.conf"
  PGPORT_=$(freeport)
  "$PGBIN/pg_ctl" -D "$DIR/pg/data" -o "-k $DIR/pg -c listen_addresses=127.0.0.1 -p $PGPORT_" -l "$DIR/pg/log" -w start >/dev/null
  export MYCPANEL_TEST_PG_HOST="$DIR/pg" MYCPANEL_TEST_PG_PORT="$PGPORT_"
fi
cd "$(dirname "$0")/.."
go test -count=1 -run ForReal -v "$@" ./internal/databases
