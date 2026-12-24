#!/usr/bin/env bash
# Installs a release into a fresh systemd container and checks the result:
#
#   scripts/test/install-test.sh debian13   dist/0.22.0-dev  pubkey.pem  
#   WEB=apache FEATURES=files,apps scripts/test/install-test.sh ubuntu2604 dist/0.22.0-dev  pubkey.pem
#
# Images: docker build -f scripts/test/Dockerfile.systemd --build-arg BASE=debian:trixie -t mycpanel-test:debian13 scripts/test
# The container is privileged (nftables, quotas, systemd) but on Docker's own
# network: its firewall rules do not touch the host. KEEP=1 leaves it running.
set -euo pipefail
TAG=${1:?image tag}
DIST=$(cd "${2:?release dir}" && pwd)
PUB=${3:?release public key}
WEB=${WEB:-nginx} # or apache
FEATURES=${FEATURES:-sftp,cron,files,limits,backups,imports,apps,firewall,databases=mysql+postgresql,mail,dns}
D="docker --context ${DOCKER_CONTEXT:-default}"
C=mycpanel-it-$TAG-$WEB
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

echo "== install ($TAG, $WEB: $FEATURES)"
# the ACME directory is unreachable: the panel keeps its self-signed certificate
if x "bash /root/release/install.sh --from-dir /root/release --pubkey /root/release/pub.pem --hostname panel.test \
        --admin-email admin@example.test --webserver $WEB --features '$FEATURES' --acme-directory https://127.0.0.1:9/dir --yes" > "/tmp/$C.install.log" 2>&1; then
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
x "curl -sk --http1.1 --max-time 5 -o /dev/null -w '%{http_code}' -H 'Connection: Upgrade' -H 'Upgrade: websocket' -H 'Sec-WebSocket-Version: 13' -H 'Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==' https://panel.test:8443/app/\$(grep ^REVERB_APP_KEY= /var/www/mycpanel/shared/.env | cut -d= -f2) || true" | grep -q 101 && pass "Reverb WebSocket through /app" || fail "Reverb WebSocket"
# the panel's own pages that start with "app" must not go to Reverb (a "location /app" did that)
code=$(x "curl -sk -o /dev/null -w '%{http_code}' https://panel.test:8443/apps")
[[ $code == 302 ]] && pass "/apps is the panel's page (sign-in redirect), not Reverb's" || fail "/apps: HTTP $code (302 expected; 404 means it went to Reverb)"
code=$(x "curl -sk -o /dev/null -w '%{http_code}' https://panel.test:8443/apple-touch-icon.png")
[[ $code == 200 ]] && pass "/apple-touch-icon.png is served by the panel" || fail "/apple-touch-icon.png: HTTP $code"
for u in mycpanel-agent mycpanel-web mycpanel-panel-php mycpanel-queue mycpanel-queue-long-1 mycpanel-queue-long-2 mycpanel-queue-backups mycpanel-scheduler mycpanel-reverb mycpanel-broadcast; do
    x "systemctl is-active --quiet $u" && pass "$u" || fail "$u: $(x "systemctl is-active $u; journalctl -u $u -n 5 --no-pager" || true)"
done

echo "== agent"
A="curl -s --unix-socket /run/mycpanel/agent.sock"
x "$A http://agent/v1/health" | grep -q '"version"' && pass "agent health" || fail "agent health"
# the panel's own account must get through /run/mycpanel; the sites' web server must not
W="runuser -u mycpanel -- curl -s --max-time 10 --unix-socket /run/mycpanel/agent.sock"
x "$W http://agent/v1/health" | grep -q '"version"' && pass "agent reachable as mycpanel (the panel's account)" || fail "agent NOT reachable as mycpanel: $(x 'ls -ld /run/mycpanel /run/mycpanel/agent.sock')"
PHPV=$(x "php -r 'echo PHP_MAJOR_VERSION.\".\".PHP_MINOR_VERSION;'")
res=$(x "$A -X POST -H 'Content-Type: application/json' -d '{\"domain\":\"shop.test\",\"user\":\"shop\",\"php\":\"$PHPV\"}' http://agent/v1/domains")
[[ $res == *'"status":"created"'* ]] && pass "site shop.test (PHP $PHPV)" || fail "create site: $res"
x "echo '<?php echo \"php-fpm ok \", get_current_user();' > /home/shop/domains/shop.test/public_html/index.php"
x "curl -s -H 'Host: shop.test' http://127.0.0.1/" | grep -q 'php-fpm ok shop' && pass "site serves PHP as its account" || fail "site PHP: $(x "curl -s -H 'Host: shop.test' http://127.0.0.1/" | head -c 300)"

echo "== the panel is apart from the sites"
# refused LABEL COMMAND: the command must fail as the sites' web server and as a customer
refused() {
    local u
    for u in www-data shop; do
        x "runuser -u $u -- $2 >/dev/null 2>&1" && fail "$1 is open to $u" || pass "$1 is closed to $u"
    done
}
refused "the agent's socket" "curl -sf --max-time 5 --unix-socket /run/mycpanel/agent.sock http://agent/v1/health"
refused "the panel's .env" "cat /var/www/mycpanel/shared/.env"
refused "the panel's database" "cat /var/www/mycpanel/shared/database/database.sqlite"
refused "the panel's folder" "ls /var/www/mycpanel/current/web"
refused "the panel's PHP socket" "test -e /run/mycpanel-panel/php-fpm.sock"

who=$(x "ps -o user= -C php-fpm$PHPV -C nginx | sort | uniq -c | tr -s ' ' | tr '\n' ';'")
x "ps -eo user:20,args | grep 'pool pane[l]' | grep -vq '^mycpanel '" && fail "the panel's PHP runs as another user: $who" || pass "the panel's PHP and web server have their own account ($who)"
x "sqlite3 /var/www/mycpanel/shared/database/database.sqlite 'pragma journal_mode'" | grep -q wal && pass "the panel's database uses WAL" || fail "journal mode"
asset=$(x "curl -sk https://panel.test:8443/login" | grep -o 'build/assets/[^"]*\.css' | head -1)
x "curl -sk -o /dev/null -D - -H 'Accept-Encoding: gzip' https://panel.test:8443/$asset" > "/tmp/$C.asset"
grep -qi 'content-encoding: gzip' "/tmp/$C.asset" && grep -qi 'immutable' "/tmp/$C.asset" && pass "panel assets are compressed and cached" || fail "asset headers: $(cat "/tmp/$C.asset")"

echo "== sites are apart from each other"
x "$A -X POST -H 'Content-Type: application/json' -d '{\"domain\":\"other.test\",\"user\":\"other\",\"php\":\"$PHPV\"}' http://agent/v1/domains" | grep -q created && pass "site other.test" || fail "second site"
S=/home/shop/domains/shop.test/public_html
status() { x "curl -s -o /dev/null -w '%{http_code}' -H 'Host: shop.test' http://127.0.0.1$1"; }
x "cd $S && mkdir -p .git .well-known sub && echo x > .git/config && echo x > .git/a.css && echo x > .env && echo own > sub/own.txt && echo wk > .well-known/x.txt && ln -s sub/own.txt own-link.txt && chown -Rh shop:shop $S"
x "echo theirs > /home/other/domains/other.test/public_html/their.txt && chown other:other /home/other/domains/other.test/public_html/their.txt && chmod 644 /home/other/domains/other.test/public_html/their.txt && ln -s /home/other/domains/other.test/public_html/their.txt $S/their-link.txt && ln -s /etc/hostname $S/host-link.txt && chown -h shop:shop $S/*-link.txt"
for p in /.git/config /.git/a.css /.env; do
    code=$(status $p)
    [[ $code == 403 || $code == 404 ]] && pass "$p is refused ($code)" || fail "$p: HTTP $code"
done
# (nginx may answer with the site's own index.php instead: what counts is whose content it is)
for p in their-link.txt host-link.txt; do
    body=$(x "curl -s -H 'Host: shop.test' http://127.0.0.1/$p")
    [[ $body != *"$(x "cat $S/$p")"* ]] && pass "$p, a link to another account's file, is not followed ($(status /$p))" || fail "$p was followed: $body"
done
for p in /sub/own.txt /own-link.txt /.well-known/x.txt; do [[ $(status $p) == 200 ]] && pass "$p is served" || fail "$p: HTTP $(status $p)"; done
# as a Git deploy leaves it: public_html is a link to a release
x "cd /home/shop/domains/shop.test && mkdir -p deploy/releases && cp -a public_html deploy/releases/1 && mv public_html old && ln -s deploy/releases/1 public_html && chown -h shop:shop public_html"
[[ $(status /sub/own.txt) == 200 ]] && x "curl -s -H 'Host: shop.test' http://127.0.0.1/" | grep -q 'php-fpm ok shop' && pass "a deployed release (public_html is a link) is served" || fail "deployed release: $(status /sub/own.txt)"
x "curl -s -H 'Host: shop.test' http://127.0.0.1/some/pretty/link" | grep -q 'php-fpm ok shop' && pass "unknown paths reach index.php" || fail "front controller"
x "rm /home/shop/domains/shop.test/public_html && mv /home/shop/domains/shop.test/old /home/shop/domains/shop.test/public_html"
L=/var/log/mycpanel/sites/shop.test
x "test -s $L/access.log && test \"\$(stat -c '%U %a' $L)\" = 'root 750'" && pass "logs in $L, root's folder" || fail "logs: $(x "ls -la $L /home/shop/domains/shop.test" 2>&1)"
x "runuser -u other -- cat $L/access.log >/dev/null 2>&1" && fail "another customer reads the logs" || pass "another customer cannot read the logs"
x "$A 'http://agent/v1/sites/logs?domain=shop.test&file=access&lines=200&grep=own.txt'" | grep -q 'own.txt' && pass "the panel shows the access log" || fail "log view"
x "$A 'http://agent/v1/sites/stats?domain=shop.test&days=7'" | grep -q '"requests":[1-9]' && pass "the panel shows visitor statistics" || fail "statistics"
if [[ $FEATURES == *files* ]]; then
    x "$A 'http://agent/v1/files?user=shop&path=/domains/shop.test/public_html'" | grep -q 'index.php' && pass "the file manager lists the site" || fail "file manager: $(x "$A 'http://agent/v1/files?user=shop&path=/domains/shop.test/public_html'" | head -c 300)"
fi
if [[ $FEATURES == *mail* ]]; then
    # alerts and password links go out from these services with sendmail
    for u in mycpanel-queue mycpanel-queue-long-1 mycpanel-scheduler mycpanel-panel-php; do
        x "grep -q '^NoNewPrivs:.0' /proc/\$(systemctl show -p MainPID --value $u)/status" && pass "$u may run sendmail" || fail "$u cannot send mail (NoNewPrivs)"
    done
    x "cd /var/www/mycpanel/current/web && printf '%s' 'Illuminate\\Support\\Facades\\Mail::raw(\"hello\", fn (\$m) => \$m->to(\"root@localhost\")->subject(\"mycpanel-mail-test\"));' > /tmp/m.php && timeout 30 runuser -u mycpanel -- env HOME=/tmp php artisan tinker --execute=\"\$(cat /tmp/m.php)\"" >"/tmp/$C.mail" 2>&1 && x "sleep 1; journalctl --no-pager | grep -q 'postfix/pickup.*from=<mycpanel@'" && pass "the panel's mail reaches Postfix" || fail "panel mail: $(tail -3 "/tmp/$C.mail")"
fi
x "echo '<?php error_log(\"noted here\");' > $S/err.php && curl -s -H 'Host: shop.test' http://127.0.0.1/err.php && grep -q 'noted here' $L/php-error.log" && pass "PHP errors are logged" || fail "php-error.log"
x "logrotate -d /etc/logrotate.d/mycpanel-site.logs >/tmp/lr 2>&1 && ! grep -q '^error:' /tmp/lr && grep -q shop.test/access.log /tmp/lr" && pass "log rotation accepted" || fail "logrotate: $(x "grep '^error:' /tmp/lr")"

echo "== .htaccess for one site"
ht() { x "$A -X POST -H 'Content-Type: application/json' -d '{\"domain\":\"$1\",\"on\":$2}' http://agent/v1/domains/htaccess"; }
rule() { x "curl -s -o /dev/null -w '%{redirect_url}' -H 'Host: $1' http://127.0.0.1/ht-old"; }
for d in shop.test other.test; do
    x "cd /home/\$(echo $d | cut -d. -f1)/domains/$d/public_html && printf 'RewriteEngine On\nRewriteRule ^ht-old\$ /ht-new [R=302,L]\n' > .htaccess && chown --reference=. .htaccess"
done
[[ $(rule shop.test) != *ht-new ]] && pass "not read unless turned on" || fail "read by default"
if [[ $WEB == apache ]]; then
    [[ $(ht shop.test true) == *'"status":"updated"'* ]] && sleep 1 && [[ $(rule shop.test) == *ht-new ]] && pass "read once turned on" || fail "not read after turning on: $(rule shop.test)"
    [[ $(rule other.test) != *ht-new ]] && pass "still off for the other site" || fail "turned on for another site"
    [[ $(status /.htaccess) == 403 || $(status /.htaccess) == 404 ]] && x "curl -s -H 'Host: shop.test' http://127.0.0.1/some/pretty/link" | grep -q 'php-fpm ok shop' && pass "hidden files stay refused, links still work" || fail "site with .htaccess: $(status /.htaccess)"
else
    [[ $(ht shop.test true) == *'only Apache does'* ]] && pass "refused on nginx" || fail "nginx: $(ht shop.test true)"
fi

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
if [[ $WEB == apache ]]; then
    [[ $(rule shop.test) == *ht-new ]] && pass ".htaccess stays on after the rerun" || fail ".htaccess lost by the rerun"
    ht shop.test false >/dev/null; sleep 1
    [[ $(rule shop.test) != *ht-new ]] && pass "and can be turned off" || fail ".htaccess still read"
fi
x "$W http://agent/v1/health" | grep -q '"version"' && pass "agent reachable as mycpanel after the rerun" || fail "agent NOT reachable as mycpanel after the rerun"

if [[ $FEATURES == *databases* ]]; then
    echo "== databases"
    q() { x "$A -X POST -H 'Content-Type: application/json' -d '{\"engine\":\"$1\",\"name\":\"$2\",\"sql\":\"$3\"}' http://agent/v1/databases/query"; }
    for e in mysql postgresql; do
        [[ $FEATURES == *$e* ]] || continue
        for n in shop:shop_t1 other:other_t2; do
            x "$A -X POST -H 'Content-Type: application/json' -d '{\"engine\":\"$e\",\"owner\":\"${n%:*}\",\"name\":\"${n#*:}\"}' http://agent/v1/databases" | grep -q created && pass "$e database ${n#*:}" || fail "$e database ${n#*:}"
        done
        slow="SELECT SLEEP(8)"; [[ $e == mysql ]] || slow="SELECT pg_sleep(8)"
        q $e shop_t1 "$slow" > "/tmp/$C.slow" & slowpid=$!
        sleep 2
        t=$(date +%s%N); out=$(q $e other_t2 "SELECT 42 AS n"); ms=$((($(date +%s%N) - t) / 1000000))
        [[ $out == *'"42"'* && $ms -lt 4000 ]] && pass "$e: a slow statement does not hold up another customer ($ms ms)" || fail "$e: $ms ms, $out"
        wait $slowpid || true
        grep -q '"results"' "/tmp/$C.slow" && pass "$e: the slow statement finished" || fail "$e slow statement: $(cat "/tmp/$C.slow")"
    done
fi

echo "== tampered release"
x "cp -a /root/release /root/bad && echo x >> /root/bad/mycpanel-agent-linux-amd64 && sed -i 's/^\(.\{8\}\)./\10/' /root/bad/SHA256SUMS"
x "bash /root/bad/install.sh --from-dir /root/bad --pubkey /root/release/pub.pem --yes" > "/tmp/$C.bad.log" 2>&1 && fail "a tampered release was installed" ||
    { grep -q 'signature does not match' "/tmp/$C.bad.log" && pass "tampered release refused" || fail "tampered release: $(tail -2 /tmp/$C.bad.log)"; }

echo "== uninstall"
x "bash /root/release/install.sh --uninstall --yes" > "/tmp/$C.uninstall.log" 2>&1 && pass "uninstalled" || fail "uninstall: $(tail -3 "/tmp/$C.uninstall.log")"
x "test ! -e /var/www/mycpanel && ! id mycpanel >/dev/null 2>&1 && ! systemctl is-active --quiet mycpanel-web mycpanel-agent" && pass "the panel, its account and services are gone" || fail "left behind"
x "curl -s -H 'Host: shop.test' http://127.0.0.1/" | grep -q 'php-fpm ok shop' && pass "sites keep running PHP" || fail "sites after the uninstall"

echo
if [[ $FAILS -eq 0 ]]; then echo "ALL PASSED ($TAG, $WEB)"; else echo "$FAILS FAILED ($TAG, $WEB)"; exit 1; fi
