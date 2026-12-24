#!/usr/bin/env bash
# Self-update end to end in a systemd container: installs release A, then
# updates to B through the agent's API (as the panel's "Update now" does),
# then to C, which must fail its health check and be rolled back to B.
#
#   scripts/test/update-test.sh debian13 DIST_A DIST_B DIST_C pubkey.pem
#
# The releases must be built with PUBKEY=pubkey.pem (the agent checks them
# with the key built into it). A fake GitHub releases API runs in the
# container on 127.0.0.1:9999.
set -euo pipefail
TAG=${1:?image tag}
A=$(cd "${2:?release A}" && pwd)
B=$(cd "${3:?release B}" && pwd)
C=$(cd "${4:?release C (broken)}" && pwd)
PUB=${5:?release public key}
D="docker --context ${DOCKER_CONTEXT:-default}"
WEB=${WEB:-nginx} # or apache
CT=mycpanel-ut-$TAG-$WEB
FAILS=0
pass() { echo "  PASS $*"; }
fail() { echo "  FAIL $*"; FAILS=$((FAILS + 1)); }
x() { $D exec "$CT" bash -c "$*"; }
ver() { basename "$1"; }
A_V=$(ver "$A") B_V=$(ver "$B") C_V=$(ver "$C")
AG="curl -s --unix-socket /run/mycpanel/agent.sock"
# the panel's account (www-data before 0.3, its own since) must get through
# /run/mycpanel; since 0.3 the sites' web server must not
reach() { # reach WHEN
    local user
    user=$(x "sed -n 's/^User=//p' /etc/systemd/system/mycpanel-queue.service")
    x "runuser -u $user -- curl -s --max-time 10 --unix-socket /run/mycpanel/agent.sock http://agent/v1/health" | grep -q '"version"' &&
        pass "agent reachable as $user after $1" || fail "agent NOT reachable as $user after $1: $(x 'ls -ld /run/mycpanel')"
    if [[ $user != www-data ]]; then
        x "runuser -u www-data -- curl -sf --max-time 5 --unix-socket /run/mycpanel/agent.sock http://agent/v1/health >/dev/null 2>&1" &&
            fail "agent open to www-data after $1" || pass "agent closed to www-data after $1"
        x "runuser -u www-data -- cat /var/www/mycpanel/shared/.env >/dev/null 2>&1" && fail ".env open to www-data after $1" || pass ".env closed to www-data after $1"
    fi
    # the login page works end to end: PHP, .env, sessions in the database
    [[ $(x "curl -sk -o /dev/null -w '%{http_code}' https://panel.test:8443/login") == 200 ]] && pass "login page after $1" || fail "login page after $1"
    x "curl -s -H 'Host: shop.test' http://127.0.0.1/" | grep -q 'site ok' && pass "site after $1" || fail "site after $1"
}

$D rm -f "$CT" >/dev/null 2>&1 || true
$D run -d --name "$CT" --hostname panel.test --privileged --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw \
    --tmpfs /run --tmpfs /run/lock "mycpanel-test:$TAG" >/dev/null
[[ -n "${KEEP:-}" ]] || trap '$D rm -f "$CT" >/dev/null' EXIT
for _ in $(seq 1 60); do x 'systemctl is-system-running 2>/dev/null' | grep -qE 'running|degraded' && break; sleep 1; done
x "mkdir -p /srv/gh/repos/o/r /srv/gh/dl"
for d in "$A" "$B" "$C"; do $D cp "$d" "$CT:/srv/gh/dl/v$(ver "$d")"; done
$D cp "$PUB" "$CT:/root/pub.pem"

# publish VERSIONS...: the fake API lists these releases
publish() {
    local json="[" first=1 v f
    for v in "$@"; do
        [[ $first ]] || json+=","
        first=""
        json+="{\"tag_name\":\"v$v\",\"draft\":false,\"prerelease\":false,\"published_at\":\"2026-12-11T00:00:00Z\",\"body\":\"release $v\",\"html_url\":\"http://127.0.0.1:9999/rel/$v\",\"assets\":["
        local fa=""
        for f in SHA256SUMS SHA256SUMS.sig install.sh mycpanel-agent-linux-amd64 "mycpanel-web-$v.tar.gz"; do
            json+="$fa{\"name\":\"$f\",\"browser_download_url\":\"http://127.0.0.1:9999/dl/v$v/$f\"}"
            fa=","
        done
        json+="]}"
    done
    json+="]"
    printf '%s' "$json" | $D exec -i "$CT" tee /srv/gh/repos/o/r/releases >/dev/null
}

# wait_update: until the installer reports how it ended
wait_update() {
    local st=""
    for _ in $(seq 1 300); do
        st=$(x "$AG http://agent/v1/update 2>/dev/null" || true)
        if [[ $st == *'"state":"done"'* || $st == *'"state":"failed"'* || $st == *'"state":"rolled-back"'* ]]; then break; fi
        sleep 3
    done
    echo "$st"
}

echo "== install $A_V"
x "bash /srv/gh/dl/v$A_V/install.sh --from-dir /srv/gh/dl/v$A_V --pubkey /root/pub.pem --hostname panel.test --admin-email admin@example.test \
    --webserver $WEB --features files,apps,backups --acme-directory https://127.0.0.1:9/dir --update-api http://127.0.0.1:9999/repos/o/r --yes" > "/tmp/$CT.install.log" 2>&1 \
    && pass "installed $A_V" || { fail "install (/tmp/$CT.install.log)"; tail -20 "/tmp/$CT.install.log"; exit 1; }
x "systemd-run --unit=fakegh php -S 127.0.0.1:9999 -t /srv/gh >/dev/null 2>&1"
x "$AG -X POST -H 'Content-Type: application/json' -d '{\"domain\":\"shop.test\",\"user\":\"shop\"}' http://agent/v1/domains" | grep -q created && pass "site shop.test" || fail "site"
x "echo 'site ok' > /home/shop/domains/shop.test/public_html/index.html"
x "sqlite3 -cmd \".timeout 15000\" /var/www/mycpanel/shared/database/database.sqlite 'select email from users'" | grep -q admin@example.test && pass "admin in the database" || fail "admin missing"

reach "the install"

echo "== update $A_V -> $C_V (broken: must roll back)"
publish "$A_V" "$C_V"
x "$AG -X POST -H 'Content-Type: application/json' -d '{}' http://agent/v1/update/check" >/dev/null
x "$AG -X POST -H 'Content-Type: application/json' -d '{\"version\":\"$C_V\"}' http://agent/v1/update/apply" | grep -q started && pass "update started" || fail "apply C on A"
st=$(wait_update)
[[ $st == *'"state":"rolled-back"'* ]] && pass "rolled back: $(echo "$st" | grep -o '"message":"[^"]*"')" || { fail "expected a rollback: $st"; x "tail -60 /var/log/mycpanel/install.log"; }
x "$AG http://agent/v1/health" | grep -q "\"version\":\"$A_V\"" && pass "agent $A_V running again" || fail "agent after rollback"
reach "rollback to $A_V"

echo "== update $A_V -> $B_V through the agent"
publish "$A_V" "$B_V"
st=$(x "$AG -X POST -H 'Content-Type: application/json' -d '{}' http://agent/v1/update/check")
[[ $st == *'"available":true'* && $st == *"\"version\":\"$B_V\""* ]] && pass "$B_V is available" || fail "check: $st"
res=$(x "$AG -X POST -H 'Content-Type: application/json' -d '{\"version\":\"$B_V\"}' http://agent/v1/update/apply")
[[ $res == *'"state":"started"'* ]] && pass "update started" || fail "apply: $res"
st=$(wait_update)
[[ $st == *'"state":"done"'* ]] && pass "update finished: $(echo "$st" | grep -o '"message":"[^"]*"')" || { fail "update: $st"; x "tail -30 /var/log/mycpanel/install.log"; }
reach "the update"
x "$AG http://agent/v1/health" | grep -q "\"version\":\"$B_V\"" && pass "agent $B_V running" || fail "agent version: $(x "$AG http://agent/v1/health")"
x "readlink /var/www/mycpanel/current" | grep -q "releases/$B_V" && pass "panel $B_V is current" || fail "current: $(x 'readlink /var/www/mycpanel/current')"
[[ $(x "curl -sk -o /dev/null -w '%{http_code}' https://panel.test:8443/up") == 200 ]] && pass "panel answers" || fail "panel after update"
x "cat /var/www/mycpanel/current/web/VERSION" | grep -qx "$B_V" && pass "panel reports $B_V" || fail "VERSION file"
x "sqlite3 -cmd \".timeout 15000\" /var/www/mycpanel/shared/database/database.sqlite 'select email from users'" | grep -q admin@example.test && pass "the database was kept" || fail "database after update"
x "curl -s -H 'Host: shop.test' http://127.0.0.1/" | grep -q 'site ok' && pass "sites kept working" || fail "site after update"
x "ls /var/lib/mycpanel/update-backups/" | grep -q "$A_V" && pass "backup of $A_V kept" || fail "no backup"
x "grep -q -- '--update-api http://127.0.0.1:9999' /etc/systemd/system/mycpanel-agent.service" && pass "settings carried over" || fail "agent unit lost --update-api"

echo "== update $B_V -> $C_V (broken: must roll back)"
publish "$A_V" "$B_V" "$C_V"
x "$AG -X POST -H 'Content-Type: application/json' -d '{}' http://agent/v1/update/check" | grep -q "\"version\":\"$C_V\"" && pass "$C_V is available" || fail "check C"
res=$(x "$AG -X POST -H 'Content-Type: application/json' -d '{}' http://agent/v1/update/apply")
[[ $res == *'"state":"started"'* && $res == *"\"to\":\"$C_V\""* ]] && pass "update to the channel's latest started" || fail "apply C: $res"
st=$(wait_update)
[[ $st == *'"state":"rolled-back"'* ]] && pass "rolled back: $(echo "$st" | grep -o '"message":"[^"]*"')" || { fail "expected a rollback: $st"; x "tail -40 /var/log/mycpanel/install.log"; }
reach "the rollback"
x "$AG http://agent/v1/health" | grep -q "\"version\":\"$B_V\"" && pass "agent $B_V running again" || fail "agent after rollback: $(x "$AG http://agent/v1/health")"
x "readlink /var/www/mycpanel/current" | grep -q "releases/$B_V" && pass "panel $B_V is current again" || fail "current after rollback: $(x 'readlink /var/www/mycpanel/current')"
[[ $(x "curl -sk -o /dev/null -w '%{http_code}' https://panel.test:8443/up") == 200 ]] && pass "panel answers after the rollback" || fail "panel after rollback"
x "sqlite3 -cmd \".timeout 15000\" /var/www/mycpanel/shared/database/database.sqlite 'select email from users'" | grep -q admin@example.test && pass "the database survived" || fail "database after rollback"
x "curl -s -H 'Host: shop.test' http://127.0.0.1/" | grep -q 'site ok' && pass "sites kept working" || fail "site after rollback"
for u in mycpanel-queue mycpanel-scheduler mycpanel-reverb; do
    x "systemctl is-active --quiet $u" && pass "$u" || fail "$u after rollback"
done
# not retried, and not offered as done
st=$(x "$AG http://agent/v1/update")
[[ $st == *'"available":true'* ]] && pass "$C_V is still offered (the admin decides)" || fail "status: $st"

echo
if [[ $FAILS -eq 0 ]]; then echo "ALL PASSED (update, $TAG)"; else echo "$FAILS FAILED (update, $TAG)"; exit 1; fi
