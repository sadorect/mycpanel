#!/bin/bash
# Runs the agent's database tests against real MariaDB and PostgreSQL on
# Debian 13 (throwaway servers in a container).
# Run from the repository root: scripts/test/databases-test.sh [-run REGEX]
set -euo pipefail
cd "$(dirname "$0")/../.."
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
(cd agent && CGO_ENABLED=0 go test -c -o "$out/db.test" ./internal/databases)
docker run --rm -v "$out:/t:ro" -e RUN="${2:-ForReal}" debian:trixie bash -c '
set -e
# a UTF-8 client, as on a configured server (POSIX makes mysql use latin1)
export LANG=C.UTF-8
apt-get update -qq >/dev/null
DEBIAN_FRONTEND=noninteractive apt-get install -y -qq mariadb-server mariadb-client postgresql >/dev/null 2>&1
mysqld_safe >/dev/null 2>&1 & for i in $(seq 30); do mariadb -e "select 1" >/dev/null 2>&1 && break; sleep 1; done
V=$(ls /etc/postgresql); HBA=/etc/postgresql/$V/main/pg_hba.conf
# socket only: TCP access is what the tests grant themselves
printf "local all postgres trust\nlocal all all scram-sha-256\n" > $HBA
pg_ctlcluster $V main start
cp /t/db.test /tmp/ && cd /tmp
MYCPANEL_TEST_MYSQL_SOCKET=/run/mysqld/mysqld.sock MYCPANEL_TEST_PG_HOST=/var/run/postgresql MYCPANEL_TEST_PG_PORT=5432 ./db.test -test.run "$RUN" -test.v 2>&1 | grep -E "^(=== RUN|--- |PASS|FAIL|ok)|_test.go"
'
