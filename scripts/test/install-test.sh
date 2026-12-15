#!/usr/bin/env bash
# Installs a release into a fresh systemd container and checks the result:
#
#   scripts/test/install-test.sh debian13   dist/0.22.0-dev  pubkey.pem  [features]
#   scripts/test/install-test.sh ubuntu2604 dist/0.22.0-dev  pubkey.pem
#
# Images: docker build -f scripts/test/Dockerfile.systemd --build-arg BASE=debian:trixie -t mycpanel-test:debian13 scripts/test
# The container is privileged (nftables, quotas, systemd) but on Docker's own
# network: its firewall rules do not touch the host. KEEP=1 leaves it running.
set -euo pipefail
TAG=${1:?image tag}
DIST=$(cd "${2:?release dir}" && pwd)
PUB=${3:?release public key}
FEATURES=${4:-sftp,cron,files,limits,backups,imports,apps,firewall,databases=mysql+postgresql,mail,dns}
D="docker --context ${DOCKER_CONTEXT:-default}"
C=mycpanel-it-$TAG
FAILS=0
pass() { echo "  PASS $*"; }
fail() { echo "  FAIL $*"; FAILS=$((FAILS + 1)); }
x() { $D exec "$C" bash -c "$*"; }

$D rm -f "$C" >/dev/null 2>&1 || true
$D run -d --name "$C" --hostname panel.test --privileged --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw \
    --tmpfs /run --tmpfs /run/lock "mycpanel-test:$TAG" >/dev/null
[[ -n "${KEEP:-}" ]] || trap '$D rm -f "$C" >/dev/null' EXIT
for _ in $(seq 1 60); do x 'systemctl is-system-running 2>/dev/null' | grep -qE 'running|degraded' && break; sleep 1; done
$D cp "$DIST" "$C:/root/release"
$D cp "$PUB" "$C:/root/release/pub.pem"

echo "== install ($TAG: $FEATURES)"
# the ACME directory is unreachable: the panel keeps its self-signed certificate
if x "bash /root/release/install.sh --from-dir /root/release --pubkey /root/release/pub.pem --hostname panel.test \
        --admin-email admin@example.test --features '$FEATURES' --acme-directory https://127.0.0.1:9/dir --yes" > "/tmp/$C.install.log" 2>&1; then
    pass "install.sh"
else
    fail "install.sh (log: /tmp/$C.install.log)"
    tail -30 "/tmp/$C.install.log"
    x 'journalctl -u mycpanel-agent -n 30 --no-pager' || true
    exit 1
fi
grep -q 'reset-password/' "/tmp/$C.install.log" && pass "printed the admin's setup link" || fail "no setup link"

echo "== panel"
code=$(x "curl -sk -o /dev/null -w '%{http_code}' https://panel.test:8443/up")
[[ $code == 200 ]] && pass "https://panel.test:8443/up" || fail "/up: $code"
login=$(x "curl -sk https://panel.test:8443/login")
[[ $login == *'name="reverb"'* ]] && pass "login page, with Reverb's key in the page" || fail "login page"
x "curl -s -o /dev/null -w '%{redirect_url}' http://panel.test/" | grep -q 'https://panel.test:8443/' && pass "port 80 redirects to the panel" || fail "port 80 redirect"
x "curl -sk --http1.1 -o /dev/null -w '%{http_code}' -H 'Connection: Upgrade' -H 'Upgrade: websocket' -H 'Sec-WebSocket-Version: 13' -H 'Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==' https://panel.test:8443/app/\$(grep ^REVERB_APP_KEY= /var/www/mycpanel/shared/.env | cut -d= -f2)" | grep -q 101 && pass "Reverb WebSocket through /app" || fail "Reverb WebSocket"
# the panel's own pages that start with "app" must not go to Reverb (a "location /app" did that)
code=$(x "curl -sk -o /dev/null -w '%{http_code}' https://panel.test:8443/apps")
[[ $code == 302 ]] && pass "/apps is the panel's page (sign-in redirect), not Reverb's" || fail "/apps: HTTP $code (302 expected; 404 means it went to Reverb)"
code=$(x "curl -sk -o /dev/null -w '%{http_code}' https://panel.test:8443/apple-touch-icon.png")
[[ $code == 200 ]] && pass "/apple-touch-icon.png is served by the panel" || fail "/apple-touch-icon.png: HTTP $code"
for u in mycpanel-agent mycpanel-queue mycpanel-queue-backups mycpanel-scheduler mycpanel-reverb mycpanel-broadcast; do
    x "systemctl is-active --quiet $u" && pass "$u" || fail "$u: $(x "systemctl is-active $u; journalctl -u $u -n 5 --no-pager" || true)"
done

echo "== agent"
A="curl -s --unix-socket /run/mycpanel/agent.sock"
x "$A http://agent/v1/health" | grep -q '"version"' && pass "agent health" || fail "agent health"
# the panel runs as www-data, not root: it must get through /run/mycpanel too
W="runuser -u www-data -- curl -s --max-time 10 --unix-socket /run/mycpanel/agent.sock"
x "$W http://agent/v1/health" | grep -q '"version"' && pass "agent reachable as www-data (the panel's user)" || fail "agent NOT reachable as www-data: $(x 'ls -ld /run/mycpanel /run/mycpanel/agent.sock')"
PHPV=$(x "php -r 'echo PHP_MAJOR_VERSION.\".\".PHP_MINOR_VERSION;'")
res=$(x "$A -X POST -H 'Content-Type: application/json' -d '{\"domain\":\"shop.test\",\"user\":\"shop\",\"php\":\"$PHPV\"}' http://agent/v1/domains")
[[ $res == *'"status":"created"'* ]] && pass "site shop.test (PHP $PHPV)" || fail "create site: $res"
x "echo '<?php echo \"php-fpm ok \", get_current_user();' > /home/shop/domains/shop.test/public_html/index.php"
x "curl -s -H 'Host: shop.test' http://127.0.0.1/" | grep -q 'php-fpm ok shop' && pass "site serves PHP as its account" || fail "site PHP: $(x "curl -s -H 'Host: shop.test' http://127.0.0.1/" | head -c 300)"

echo "== app under real systemd"
x "mkdir -p /home/shop/domains/shop.test/app && echo '<?php echo \"app says hi from \", get_current_user(), \" on \", getenv(\"PORT\");' > /home/shop/domains/shop.test/app/index.php && chown -R shop:shop /home/shop/domains/shop.test/app"
res=$(x "$A -X POST -H 'Content-Type: application/json' -d '{\"domain\":\"shop.test\",\"name\":\"web\",\"command\":\"php -S 127.0.0.1:\$PORT -t .\",\"dir\":\"app\",\"path\":\"/api\"}' http://agent/v1/apps")
[[ $res == *'"status":"created"'* ]] && pass "app created and stayed up" || fail "create app: $res"
out=$(x "curl -s -H 'Host: shop.test' http://127.0.0.1/api/")
[[ $out == *"app says hi from shop on 2"* ]] && pass "app serves /api as its account: $out" || fail "app through the site: $out"
x "systemctl show mycpanel-app-shop.test_web.service -p ControlGroup --value" | grep -q 'mycpanel-shop.slice' && pass "app runs in the account's slice" || fail "slice"
res=$(x "$A -X POST -H 'Content-Type: application/json' -d '{\"domain\":\"shop.test\",\"name\":\"broken\",\"command\":\"echo no database; exit 1\",\"dir\":\"app\"}' http://agent/v1/apps")
[[ $res == *"did not stay running"* && $res == *"no database"* ]] && pass "a crashing app is refused with its output" || fail "crashing app: $res"
x "test ! -e /etc/systemd/system/mycpanel-app-shop.test_broken.service" && pass "crashing app rolled back" || fail "crashing app left behind"

if [[ $FEATURES == *firewall* ]]; then
    echo "== firewall"
    x "nft list table inet mycpanel" > "/tmp/$C.nft" 2>&1 && pass "nftables table loaded" || fail "no nft table"
    grep -q 8443 "/tmp/$C.nft" && pass "panel port open" || fail "8443 not in rules"
    x "systemctl is-enabled --quiet mycpanel-firewall" && pass "firewall loaded at boot" || fail "mycpanel-firewall not enabled"
    x "fail2ban-client status" | grep -q mycpanel-panel && pass "fail2ban panel jail" || fail "fail2ban jails: $(x 'fail2ban-client status' 2>&1 | tail -2)"
fi

echo "== rerun (upgrade path)"
if x "bash /root/release/install.sh --from-dir /root/release --pubkey /root/release/pub.pem --yes" > "/tmp/$C.rerun.log" 2>&1; then
    grep -q 'is upgraded' "/tmp/$C.rerun.log" && pass "second run upgrades in place" || fail "second run: $(tail -3 /tmp/$C.rerun.log)"
else
    fail "second run failed (/tmp/$C.rerun.log)"
    tail -20 "/tmp/$C.rerun.log"
fi
x "curl -s -H 'Host: shop.test' http://127.0.0.1/api/" | grep -q 'app says hi' && pass "the app survived the rerun" || fail "app after rerun"
code=$(x "curl -sk -o /dev/null -w '%{http_code}' https://panel.test:8443/up")
[[ $code == 200 ]] && pass "panel after rerun" || fail "panel after rerun: $code"
x "$W http://agent/v1/health" | grep -q '"version"' && pass "agent reachable as www-data after the rerun" || fail "agent NOT reachable as www-data after the rerun"

echo "== tampered release"
x "cp -a /root/release /root/bad && echo x >> /root/bad/mycpanel-agent-linux-amd64 && sed -i 's/^\(.\{8\}\)./\10/' /root/bad/SHA256SUMS"
x "bash /root/bad/install.sh --from-dir /root/bad --pubkey /root/release/pub.pem --yes" > "/tmp/$C.bad.log" 2>&1 && fail "a tampered release was installed" ||
    { grep -q 'signature does not match' "/tmp/$C.bad.log" && pass "tampered release refused" || fail "tampered release: $(tail -2 /tmp/$C.bad.log)"; }

echo
if [[ $FAILS -eq 0 ]]; then echo "ALL PASSED ($TAG)"; else echo "$FAILS FAILED ($TAG)"; exit 1; fi
