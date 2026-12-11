#!/bin/bash
# Installs the real WordPress (from wordpress.org) with the agent's
# installer into MariaDB and PHP 8.4 on Debian 13, then signs in.
# Run from the repository root: scripts/test/wordpress-test.sh
set -euo pipefail
cd "$(dirname "$0")/../.."
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
(cd agent && CGO_ENABLED=0 go test -c -o "$out/wp.test" ./internal/wordpress)
docker run --rm -v "$out:/t:ro" debian:trixie bash -c '
set -e
apt-get update -qq >/dev/null
DEBIAN_FRONTEND=noninteractive apt-get install -y -qq mariadb-server php8.4-cli php8.4-mysql ca-certificates >/dev/null 2>&1
mysqld_safe >/dev/null 2>&1 & for i in $(seq 30); do mariadb -e "select 1" >/dev/null 2>&1 && break; sleep 1; done
mariadb -e "CREATE DATABASE shop_wp; CREATE USER shop_wp@localhost IDENTIFIED BY '\''Db-Pass-1'\''; GRANT ALL ON shop_wp.* TO shop_wp@localhost;"
cp /t/wp.test /tmp/ && cd /tmp
WP_LIVE=1 WP_DB_NAME=shop_wp WP_DB_USER=shop_wp WP_DB_PASSWORD=Db-Pass-1 ./wp.test -test.run TestLive -test.v
'
