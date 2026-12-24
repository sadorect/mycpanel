#!/usr/bin/env bash
# mycpanel installer: turns a fresh Debian or Ubuntu server into
# a hosting server with the panel on https://HOSTNAME:8443/. Debian 13+ or
# Ubuntu 26.04+ (the panel needs PHP 8.4).
#
#   sudo bash install.sh                      asks for what it needs
#   sudo bash install.sh --hostname panel.example.com --admin-email you@example.com \
#        --features mail,dns,databases=mysql,backups,apps,firewall --yes
#
# Running it again upgrades to the release given (default: the newest) with
# the settings of the first run, and repairs what is missing; it can also add
# features (--add-feature mail). --uninstall removes the panel and the agent
# but keeps sites, databases, mail and /home.
#
# Nothing changes before the checks pass and the plan has been shown.
# Everything it does is logged to /var/log/mycpanel/install.log.
set -euo pipefail

DEFAULT_VERSION=latest
# the Ed25519 public key releases are signed with (filled in by build-release.sh)
RELEASE_PUBKEY=''
RELEASES=https://github.com/sadorect/mycpanel/releases

PREFIX=/var/www/mycpanel
STATE=/var/lib/mycpanel
CONF=/etc/mycpanel/install.conf
LOG=/var/log/mycpanel/install.log
SOCK=/run/mycpanel/agent.sock
# the panel's own account: its PHP, nginx and workers run as it, and it is the
# only one besides root that the agent answers. Never the sites' web server's.
PANEL_USER=mycpanel
PANEL_PHP_SOCK=/run/mycpanel-panel/php-fpm.sock
ALL_FEATURES="sftp cron files limits backups imports apps deploy firewall databases mail dns"
DEFAULT_FEATURES="sftp,cron,files,limits,backups,imports,apps,deploy,firewall,databases=mysql"

# ---- options -------------------------------------------------------------

HOSTNAME_=""
ADMIN_EMAIL=""
ACME_EMAIL=""
WEBSERVER=""
FEATURES=""
ADD_FEATURES=""
PANEL_PORT=8443
HTACCESS=""
VERSION="$DEFAULT_VERSION"
FROM_DIR=""
PUBKEY_FILE=""
ACME_DIRECTORY=""
ASSUME_YES=""
UNINSTALL=""
SKIP_CHECKS=""
UPDATE=""
UPDATE_API=""
# set by the agent when it runs this script to update (the panel shows it)
UPDATE_STATE=${MYCPANEL_UPDATE_STATE:-}

usage() {
    sed -n '2,15p' "$0" | sed 's/^# \{0,1\}//'
    cat <<EOF

Options:
  --hostname NAME        the panel's hostname (Let's Encrypt certificate); empty: by IP, self-signed
  --admin-email EMAIL    the first administrator (gets a link to set the password)
  --acme-email EMAIL     contact for Let's Encrypt (default: the admin's)
  --webserver nginx|apache          default nginx
  --features LIST        default $DEFAULT_FEATURES
                         (asked as questions when left out on a terminal)
                         (all: sftp cron files limits backups imports apps deploy firewall
                          databases=mysql|postgresql|mysql+postgresql mail dns)
  --add-feature LIST     on an installed server: turn these on as well
  --panel-port N         default 8443 (443 stays free for hosted sites)
  --apache-htaccess yes|no   let Apache sites use .htaccess files (default no: Apache applies
                         them as the user that serves every account, so only say yes when all
                         accounts of this server trust each other)
  --version V            release to install (default: $DEFAULT_VERSION)
  --from-dir DIR         install the release files in DIR instead of downloading
  --pubkey FILE          the release signing key, when this script has none
  --acme-directory URL   another ACME CA (testing: Let's Encrypt staging); kept on reruns
                         until --acme-directory letsencrypt
  --yes                  do not ask before changing the system
  --update               upgrade an installed server without questions (what the
                         panel's "Update now" runs); a failed upgrade is rolled back
  --uninstall            remove the panel and the agent (sites, data and /home stay)
EOF
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --hostname) HOSTNAME_=${2,,}; shift ;;
        --admin-email) ADMIN_EMAIL=${2,,}; shift ;;
        --acme-email) ACME_EMAIL=$2; shift ;;
        --webserver) WEBSERVER=$2; shift ;;
        --features) FEATURES=$2; shift ;;
        --add-feature|--add-features) ADD_FEATURES=$2; shift ;;
        --panel-port) PANEL_PORT=$2; shift ;;
        --apache-htaccess) HTACCESS=$2; shift ;;
        --version) VERSION=${2#v}; shift ;;
        --from-dir) FROM_DIR=$(cd "$2" && pwd); shift ;;
        --pubkey) PUBKEY_FILE=$2; shift ;;
        --acme-directory) ACME_DIRECTORY=$2; shift ;;
        --yes|-y) ASSUME_YES=1 ;;
        --uninstall) UNINSTALL=1 ;;
        --update) UPDATE=1; ASSUME_YES=1 ;;
        --update-api) UPDATE_API=$2; shift ;; # testing, mirrors: where the agent finds releases
        --skip-checks) SKIP_CHECKS=1 ;; # testing only
        -h|--help) usage; exit 0 ;;
        *) echo "unknown option $1 (see --help)" >&2; exit 2 ;;
    esac
    shift
done

# ---- output --------------------------------------------------------------

# On a terminal: colours, a spinner with the time taken, numbered steps.
# Otherwise (a log, or the panel's "Update now"): the same lines, plain.
TTY=""
if [[ -t 1 ]]; then
    TTY=1 B=$'\e[1m' D=$'\e[2m' C=$'\e[36m' G=$'\e[32m' Y=$'\e[33m' R=$'\e[31m' N=$'\e[0m'
else
    B="" D="" C="" G="" Y="" R="" N=""
fi
case "${LC_ALL:-${LC_CTYPE:-${LANG:-}}}" in
    *UTF-8*|*utf-8*|*UTF8*|*utf8*) TICK="✓" CROSS="✗" BANG="!" FRAMES=(⠋ ⠙ ⠹ ⠸ ⠼ ⠴ ⠦ ⠧ ⠇ ⠏) ;;
    *) TICK="ok" CROSS="x" BANG="!" FRAMES=('|' '/' '-' "\\") ;;
esac
WARNINGS=()
STEP_N=0 STEP_TOTAL=0
step() { # numbered once STEP_TOTAL is known (after the plan)
    local n=""
    if [[ $STEP_TOTAL -gt 0 ]]; then STEP_N=$((STEP_N + 1)); n="[$STEP_N/$STEP_TOTAL] "; fi
    echo; echo "${B}${C}${n}${N}${B}$*${N}"; log "== $n$*"
}
say() { echo "   $*"; log "$*"; }
ok() { echo "   ${G}${TICK}${N} $*"; log "ok $*"; }
warn() { echo "   ${Y}${BANG}${N} $*"; log "WARN $*"; WARNINGS+=("$*"); }
duration() { local t=$1; if [[ $t -ge 60 ]]; then echo "$((t / 60))m$((t % 60))s"; else echo "${t}s"; fi; }
# spin LABEL COMMAND...: runs COMMAND (a program or a function of this script)
# with a spinner on a terminal; its output is in SPIN_OUT, its time in
# SPIN_TIME, and its exit status is returned
SPIN_OUT="" SPIN_TIME=0
spin() {
    local label=$1
    shift
    local out rc=0 start=$SECONDS i=0 pid
    out=$(mktemp)
    log "\$ $*"
    if [[ -n "$TTY" ]]; then
        "$@" > "$out" 2>&1 &
        pid=$!
        while kill -0 "$pid" 2>/dev/null; do
            printf '\r\e[K   %s %s %s' "${C}${FRAMES[i % ${#FRAMES[@]}]}${N}" "$label" "${D}$(duration $((SECONDS - start)))${N}"
            i=$((i + 1))
            sleep 0.1
        done
        wait "$pid" || rc=$?
        printf '\r\e[K'
    else
        "$@" > "$out" 2>&1 || rc=$?
    fi
    SPIN_OUT=$(cat "$out")
    rm -f "$out"
    if [[ -n "$SPIN_OUT" ]]; then echo "$SPIN_OUT" >> "$LOG" 2>/dev/null || true; fi
    SPIN_TIME=$((SECONDS - start))
    return $rc
}
# task LABEL COMMAND...: spin, then a tick with the time taken, or the
# command's last output lines and stop
task() {
    local label=$1
    if spin "$@"; then
        echo "   ${G}${TICK}${N} $label ${D}$(duration "$SPIN_TIME")${N}"
        log "ok $label"
    else
        echo "   ${R}${CROSS}${N} $label" >&2
        if [[ -n "$SPIN_OUT" ]]; then echo "$SPIN_OUT" | tail -20 | sed 's/^/     /' >&2; fi
        die "failed: $label"
    fi
}
LAST_ERROR=""
die() { LAST_ERROR="$*"; echo "${R}error:${N} $*" >&2; log "ERROR $*"; exit 1; }
log() { if [[ -d $(dirname "$LOG") ]]; then echo "$(date -Is) $*" >> "$LOG"; fi; }
# run a command, its output to the log (shown on failure)
run() {
    log "\$ $*"
    local out
    if ! out=$("$@" 2>&1); then
        echo "$out" >> "$LOG" 2>/dev/null || true
        echo "$out" | tail -20 >&2
        die "failed: $*"
    fi
    if [[ -n "$out" ]]; then echo "$out" >> "$LOG" 2>/dev/null || true; fi
}
ask() {
    local prompt=$1 default=${2:-} answer
    if [[ -n "$ASSUME_YES" || ! -t 0 ]]; then echo "$default"; return; fi
    read -r -p "   $prompt${default:+ [$default]}: " answer
    echo "${answer:-$default}"
}
agent() { # agent METHOD PATH [JSON]
    local m=$1 p=$2 body=${3:-}
    if [[ -n "$body" ]]; then
        curl -sS --max-time 600 --unix-socket "$SOCK" -X "$m" -H 'Content-Type: application/json' -d "$body" "http://agent$p"
    else
        curl -sS --max-time 60 --unix-socket "$SOCK" -X "$m" "http://agent$p"
    fi
}
has_feature() { [[ ",$FEATURES," == *",$1,"* || ",$FEATURES," == *",$1="* ]]; }
# the questions behind --features, for an interactive first install
choose_features() {
    local f="sftp,cron,files,limits,backups,imports,apps,deploy,firewall" db yn
    while :; do
        db=$(ask "Database servers for sites: mysql (MariaDB), postgresql, both or none (SQLite needs no server)" mysql)
        case ${db,,} in
            mysql|mariadb) f="$f,databases=mysql"; break ;;
            postgresql|postgres|pgsql) f="$f,databases=postgresql"; break ;;
            both) f="$f,databases=mysql+postgresql"; break ;;
            none) break ;;
            *) echo "   answer mysql, postgresql, both or none" >&2 ;;
        esac
    done
    yn=$(ask "Host e-mail: mailboxes, webmail, spam filtering (yes/no)" no)
    [[ ${yn,,} == y* ]] && f="$f,mail"
    yn=$(ask "Host DNS zones on this server (yes/no)" no)
    [[ ${yn,,} == y* ]] && f="$f,dns"
    echo "$f"
}
db_engines() { # one list, mysql first: databases=mysql plus --add-feature databases=postgresql is both
    local f e out=""
    for f in ${FEATURES//,/ }; do
        if [[ $f == databases=* ]]; then out="$out+${f#databases=}"; fi
    done
    for e in mysql postgresql; do
        if [[ "+$out+" == *"+$e+"* ]]; then echo -n "${e},"; fi
    done | sed 's/,$//'
    return 0
}

# ---- 1. checks -----------------------------------------------------------

[[ $EUID -eq 0 ]] || die "run as root (sudo bash $0)"
mkdir -p "$(dirname "$LOG")" && chmod 0755 "$(dirname "$LOG")"
log "---- install.sh $* (pid $$)"

# progress for the panel (key=value lines, read by the agent)
STARTED=$(date -u +%Y-%m-%dT%H:%M:%SZ)
report() { # report STATE MESSAGE
    [[ -n "$UPDATE_STATE" ]] || return 0
    local fin=""
    if [[ $1 != running ]]; then fin="finished=$(date -u +%Y-%m-%dT%H:%M:%SZ)"; fi
    printf 'state=%s\nfrom=%s\nto=%s\nstarted=%s\n%s\nmessage=%s\n' "$1" "${PREV_VERSION:-}" "${VERSION:-}" "$STARTED" "$fin" "${2//$'\n'/ }" \
        > "$UPDATE_STATE.tmp" && mv -f "$UPDATE_STATE.tmp" "$UPDATE_STATE"
}
BACKUP=""
FINISHED=""
on_exit() {
    local code=$?
    [[ $code -ne 0 && -z "$FINISHED" ]] || return 0
    if [[ -n "$BACKUP" ]]; then
        echo "${R}the upgrade failed: going back to ${PREV_VERSION:-the previous version}${N}" >&2
        if (rollback) >> "$LOG" 2>&1; then
            report rolled-back "${LAST_ERROR:-the upgrade failed}; ${PREV_VERSION:-the previous version} is running again"
            echo "   rolled back to ${PREV_VERSION:-the previous version} (backup: $BACKUP)" >&2
        else
            report failed "${LAST_ERROR:-the upgrade failed}, and going back failed too: restore from $BACKUP (see $LOG)"
            echo "${R}going back failed too: restore from $BACKUP (see $LOG)${N}" >&2
        fi
    else
        report failed "${LAST_ERROR:-the installer stopped (exit $code)}"
    fi
}
trap on_exit EXIT

INSTALLED=""
if [[ -f "$CONF" ]]; then
    INSTALLED=1
    # shellcheck disable=SC1090
    PREV_VERSION=$(. "$CONF"; echo "${VERSION:-}")
    eval "$(. "$CONF"; declare -p HOSTNAME_ ADMIN_EMAIL ACME_EMAIL WEBSERVER FEATURES PANEL_PORT HTACCESS ACME_DIRECTORY UPDATE_API 2>/dev/null | sed 's/^declare -- /SAVED_/')"
    HOSTNAME_=${HOSTNAME_:-${SAVED_HOSTNAME_:-}}
    ADMIN_EMAIL=${ADMIN_EMAIL:-${SAVED_ADMIN_EMAIL:-}}
    ACME_EMAIL=${ACME_EMAIL:-${SAVED_ACME_EMAIL:-}}
    WEBSERVER=${WEBSERVER:-${SAVED_WEBSERVER:-}}
    FEATURES=${FEATURES:-${SAVED_FEATURES:-}}
    HTACCESS=${HTACCESS:-${SAVED_HTACCESS:-}}
    ACME_DIRECTORY=${ACME_DIRECTORY:-${SAVED_ACME_DIRECTORY:-}}
    UPDATE_API=${UPDATE_API:-${SAVED_UPDATE_API:-}}
    [[ $PANEL_PORT == 8443 && -n "${SAVED_PANEL_PORT:-}" ]] && PANEL_PORT=$SAVED_PANEL_PORT
fi
# back to Let's Encrypt itself after a test against its staging directory
[[ $ACME_DIRECTORY == letsencrypt ]] && ACME_DIRECTORY=""
if [[ -n "$UPDATE" && -z "$INSTALLED" ]]; then die "--update: mycpanel is not installed here ($CONF)"; fi
report running "checking the server"

uninstall() {
    step "Removing mycpanel (sites, databases, mail and /home are kept)"
    local units
    # (services only: stopping an account's slice would stop its sites' PHP and apps)
    units=$(systemctl list-unit-files 'mycpanel-*.service' --no-legend 2>/dev/null | awk '{print $1}' | grep -v '^mycpanel-app-\|^mycpanel-php' || true)
    for u in $units; do systemctl disable --now "$u" >/dev/null 2>&1 || true; done
    rm -f /etc/systemd/system/mycpanel-agent.service /etc/systemd/system/mycpanel-queue*.service \
        /etc/systemd/system/mycpanel-scheduler.service /etc/systemd/system/mycpanel-reverb.service \
        /etc/systemd/system/mycpanel-broadcast.service /etc/systemd/system/mycpanel-firewall.service \
        /etc/systemd/system/mycpanel-web.service /etc/systemd/system/mycpanel-panel-php.service
    nft delete table inet mycpanel 2>/dev/null || true
    rm -f /etc/nginx/sites-enabled/mycpanel-panel.conf /etc/nginx/sites-available/mycpanel-panel.conf \
        /etc/apache2/sites-enabled/mycpanel-panel.conf /etc/apache2/sites-available/mycpanel-panel.conf
    systemctl daemon-reload
    systemctl reload nginx apache2 2>/dev/null || true
    rm -f /usr/local/bin/mycpanel-agent "$CONF" /etc/mycpanel/panel-php.conf
    rm -rf "$PREFIX" "$STATE/panel-web"
    userdel "$PANEL_USER" 2>/dev/null || true
    say "Removed the panel ($PREFIX), the agent and their services."
    say "Kept: /home, the sites' web server configs and PHP services, databases, mail, DNS zones,"
    say "app services (mycpanel-app-*), and $STATE (backups, certificates, records)."
    exit 0
}
[[ -n "$UNINSTALL" ]] && uninstall

step "Checking this server"
# (in a subshell: os-release sets VERSION too)
eval "$(. /etc/os-release; printf 'OS_ID=%q OS_VERSION=%q OS_NAME=%q\n' "$ID" "$VERSION_ID" "$PRETTY_NAME")"
case "$OS_ID" in
    debian) [[ ${OS_VERSION%%.*} -ge 13 ]] || die "Debian $OS_VERSION ships an older PHP; the panel needs 8.4: use Debian 13+ or Ubuntu 26.04+" ;;
    ubuntu) [[ $(echo "$OS_VERSION" | tr -d .) -ge 2604 ]] || die "Ubuntu $OS_VERSION ships an older PHP; the panel needs 8.4: use Ubuntu 26.04+ or Debian 13+" ;;
    *) die "unsupported system ($OS_NAME): use Debian 13+ or Ubuntu 26.04+" ;;
esac
ok "$OS_NAME"
[[ -d /run/systemd/system ]] || die "systemd is not running (containers need systemd as PID 1)"
case "$(uname -m)" in
    x86_64) ARCH=amd64 ;;
    aarch64) ARCH=arm64 ;;
    *) die "unsupported CPU $(uname -m) (amd64 or arm64)" ;;
esac
ok "systemd, $ARCH"
panel_uid=$(id -u "$PANEL_USER" 2>/dev/null || echo 0)
[[ $panel_uid -lt 1000 ]] || die "an account named $PANEL_USER exists already: the panel needs that name for itself"

if [[ -z "$SKIP_CHECKS" ]]; then
    mem=$(awk '/MemTotal/ {print int($2/1024)}' /proc/meminfo)
    [[ $mem -ge 900 ]] || die "${mem} MB of memory: at least 1 GB is needed"
    disk=$(df -Pm / | awk 'NR==2 {print $4}')
    [[ $disk -ge 5000 ]] || die "${disk} MB free on /: at least 5 GB is needed"
    ok "${mem} MB memory, ${disk} MB free"
fi

for p in /usr/local/cpanel /usr/local/psa /etc/webmin /usr/local/directadmin /usr/local/hestia; do
    [[ -e $p ]] && die "another control panel is installed ($p): use a fresh server"
done

# ---- questions -----------------------------------------------------------

if [[ -z "$INSTALLED" ]]; then
    [[ -n "$HOSTNAME_" ]] || HOSTNAME_=$(ask "Panel hostname (empty: reach it by IP address)" "")
    while [[ -z "$ADMIN_EMAIL" ]]; do
        ADMIN_EMAIL=$(ask "Administrator's e-mail" "")
        [[ -n "$ADMIN_EMAIL" || -t 0 ]] || die "--admin-email is needed"
    done
    [[ -n "$WEBSERVER" ]] || WEBSERVER=$(ask "Web server (nginx or apache)" nginx)
    if [[ -z "$FEATURES" ]]; then
        FEATURES=$(choose_features)
        say "Features: $FEATURES (or choose exactly with --features)"
    fi
fi
[[ -n "$ADD_FEATURES" ]] && FEATURES="$FEATURES,$ADD_FEATURES"
ACME_EMAIL=${ACME_EMAIL:-$ADMIN_EMAIL}
[[ $WEBSERVER == nginx || $WEBSERVER == apache ]] || die "--webserver must be nginx or apache"
HTACCESS=${HTACCESS:-no}
[[ $HTACCESS == yes || $HTACCESS == no ]] || die "--apache-htaccess must be yes or no"
[[ $ADMIN_EMAIL =~ ^[^@[:space:]]+@[^@[:space:]]+\.[^@[:space:]]+$ ]] || die "\"$ADMIN_EMAIL\" is not an e-mail address"
[[ -z "$HOSTNAME_" || $HOSTNAME_ =~ ^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$ ]] || die "\"$HOSTNAME_\" is not a hostname"
[[ $PANEL_PORT =~ ^[0-9]+$ && $PANEL_PORT -ge 1 && $PANEL_PORT -le 65535 && $PANEL_PORT -ne 80 ]] || die "--panel-port $PANEL_PORT is not usable"
[[ $PANEL_PORT -ne 443 ]] || die "--panel-port 443: the hosted sites use that port, and the panel has a web server of its own (use --panel-port 8443)"
for f in ${FEATURES//,/ }; do
    [[ " $ALL_FEATURES " == *" ${f%%=*} "* ]] || die "unknown feature \"$f\" (known: $ALL_FEATURES)"
    if [[ $f == databases* ]]; then
        [[ $f =~ ^databases=(mysql|postgresql|mysql\+postgresql|postgresql\+mysql)$ ]] || die "databases=mysql, postgresql or mysql+postgresql"
    fi
done
FEATURES=$(echo "$FEATURES" | tr ',' '\n' | awk 'NF && !seen[$0]++' | paste -sd, -)
if has_feature firewall; then
    if command -v ufw >/dev/null && ufw status 2>/dev/null | grep -q "Status: active"; then
        die "ufw is active: turn it off (ufw disable) to let mycpanel manage the firewall, or leave out the firewall feature"
    fi
    if systemctl is-active --quiet firewalld 2>/dev/null; then
        die "firewalld is active: stop it (systemctl disable --now firewalld) or leave out the firewall feature"
    fi
fi

# a first run that stopped half-way already started our own servers on them
MY_PORTS=1
if [[ -n "$INSTALLED" || -f $STATE/.install-started ]]; then MY_PORTS=""; fi
if [[ -n "$MY_PORTS" && -z "$SKIP_CHECKS" ]]; then
    busy=""
    want="80 443 $PANEL_PORT"
    has_feature mail && want="$want 25 465 587 993 995"
    has_feature dns && want="$want 53"
    for p in $want; do
        if ss -Hltn "sport = :$p" 2>/dev/null | grep -q .; then busy="$busy $p"; fi
    done
    [[ -z "$busy" ]] || die "ports already in use:$busy (another web, mail or DNS server?): use a fresh server"
    ok "ports free: $want"
fi

PUBLIC_IP=$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{for (i=1;i<NF;i++) if ($i=="src") print $(i+1)}' | head -1)
if [[ -n "$HOSTNAME_" ]]; then
    resolved=$(getent ahostsv4 "$HOSTNAME_" 2>/dev/null | awk 'NR==1 {print $1}' || true)
    if [[ -z "$resolved" ]]; then
        warn "$HOSTNAME_ does not resolve yet: the panel starts on a self-signed certificate and gets Let's Encrypt's once it points here"
    elif [[ -n "$PUBLIC_IP" && "$resolved" != "$PUBLIC_IP" ]]; then
        warn "$HOSTNAME_ resolves to $resolved, this server's address is $PUBLIC_IP (fine behind NAT; otherwise fix the DNS record)"
    else
        ok "$HOSTNAME_ points to this server"
    fi
fi

# ---- 2. plan -------------------------------------------------------------

# packages by what they are for: installed (and shown) one group at a time
PKGS=() PKG_LABELS=() PKG_LISTS=()
pkg_group() { # pkg_group LABEL PACKAGE...
    PKG_LABELS+=("$1")
    shift
    PKG_LISTS+=("$*")
    PKGS+=("$@")
}
pkg_group "Base tools" ca-certificates curl openssl acl cron logrotate sqlite3 unattended-upgrades
pkg_group "PHP and its extensions" php-fpm php-cli php-sqlite3 php-mbstring php-xml php-curl php-intl php-zip php-bcmath php-gd
if [[ $WEBSERVER == apache ]]; then pkg_group "Web server (Apache)" apache2; fi
pkg_group "$([[ $WEBSERVER == nginx ]] && echo "Web server (nginx), also the panel's own" || echo "The panel's own web server (nginx)")" nginx
for e in $(db_engines | tr ',' ' '); do
    case $e in
        mysql) pkg_group "MariaDB (MySQL) database server" mariadb-server php-mysql ;;
        postgresql) pkg_group "PostgreSQL database server" postgresql php-pgsql ;;
    esac
done
has_feature mail && pkg_group "Mail (Postfix, Dovecot, rspamd, OpenDKIM)" postfix dovecot-core dovecot-imapd dovecot-pop3d dovecot-lmtpd \
    dovecot-sieve dovecot-managesieved opendkim opendkim-tools rspamd redis-server postsrsd
has_feature dns && pkg_group "DNS server (BIND)" bind9 bind9-utils
has_feature sftp && pkg_group "SFTP (OpenSSH)" openssh-server
# Git deploys: fetch over SSH or HTTPS; Composer (with unzip) for PHP builds
has_feature deploy && pkg_group "Git deploys (git, Composer)" git openssh-client composer unzip
has_feature firewall && pkg_group "Firewall (nftables, fail2ban)" nftables fail2ban python3-systemd
has_feature limits && pkg_group "Disk quotas" quota

if [[ -n "$INSTALLED" ]]; then
    step "Plan: upgrade ${PREV_VERSION:-?} -> $VERSION"
else
    step "Plan"
fi
say "Panel:      https://${HOSTNAME_:-SERVER-IP}:$PANEL_PORT/  (admin: $ADMIN_EMAIL)"
say "Web server: $WEBSERVER   Features: $FEATURES"
case $(db_engines) in
    mysql) say "Databases:  MariaDB (MySQL) for sites; SQLite works without a server" ;;
    postgresql) say "Databases:  PostgreSQL for sites; SQLite works without a server" ;;
    mysql,postgresql) say "Databases:  MariaDB (MySQL) and PostgreSQL for sites; SQLite works without a server" ;;
    *) say "Databases:  no database server (SQLite works without one; add one later with --add-feature databases=mysql)" ;;
esac
say "Packages:"
for i in "${!PKG_LABELS[@]}"; do say "  - ${PKG_LABELS[$i]} ${D}(${PKG_LISTS[$i]})${N}"; done
say "Installs:   /usr/local/bin/mycpanel-agent, $PREFIX, services mycpanel-agent, -web, -panel-php, -queue, -queue-long, -queue-backups, -scheduler, -reverb"
say "            the system account $PANEL_USER, which only the panel uses"
has_feature firewall && say "Firewall:   only what the features need, the panel port and SSH; everything else closed"
say "Also:       automatic security updates (unattended-upgrades)"
if [[ -z "$ASSUME_YES" ]]; then
    [[ -t 0 ]] || die "not a terminal: pass --yes to go ahead"
    [[ $(ask "Go ahead? (yes/no)" no) == yes ]] || die "nothing was changed"
fi
# the steps from here on: packages, release, agent, panel, services, admin,
# certificate, checks; a backup when upgrading, the firewall when it is on
STEP_TOTAL=8
[[ -n "$INSTALLED" ]] && STEP_TOTAL=$((STEP_TOTAL + 1))
has_feature firewall && STEP_TOTAL=$((STEP_TOTAL + 1))

# ---- 3. packages ---------------------------------------------------------

mkdir -p "$STATE" && touch "$STATE/.install-started"

step "Installing packages"
export DEBIAN_FRONTEND=noninteractive
if has_feature mail; then
    echo "postfix postfix/main_mailer_type select Internet Site" | debconf-set-selections
    echo "postfix postfix/mailname string ${HOSTNAME_:-$(hostname -f)}" | debconf-set-selections
fi
task "Updating the package lists" apt-get update -q
# with Apache, the distribution's nginx service must not start: only the
# panel's own instance (mycpanel-web) runs
if [[ $WEBSERVER == apache ]]; then run systemctl mask nginx.service; fi
for i in "${!PKG_LABELS[@]}"; do
    read -ra group <<< "${PKG_LISTS[$i]}"
    task "${PKG_LABELS[$i]}" apt-get install -y -q --no-install-recommends "${group[@]}"
done
PHP=$(php -r 'echo PHP_MAJOR_VERSION.".".PHP_MINOR_VERSION;')
[[ $(php -r 'echo PHP_VERSION_ID;') -ge 80401 ]] || die "PHP $PHP is installed; the panel needs 8.4.1 or newer"
ok "PHP $PHP"
if [[ $WEBSERVER == apache ]]; then
    run a2enmod -q proxy proxy_fcgi proxy_http headers ssl http2 rewrite setenvif
    a2dismod -q "php$PHP" mpm_prefork >/dev/null 2>&1 || true
    run a2enmod -q mpm_event
    a2dissite -q 000-default >/dev/null 2>&1 || true
    WEB_SERVICE=apache2
else
    rm -f /etc/nginx/sites-enabled/default
    WEB_SERVICE=nginx
fi
cat > /etc/apt/apt.conf.d/20auto-upgrades <<'EOF'
APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Unattended-Upgrade "1";
EOF
run systemctl enable --now "php$PHP-fpm" "$WEB_SERVICE"
run systemctl restart "php$PHP-fpm"
ok "packages, automatic security updates"

# ---- 4. release files ----------------------------------------------------

step "Getting mycpanel ${VERSION/#latest/(the latest release)}"
DL=$STATE/releases/download
mkdir -p "$DL" && chmod 0700 "$STATE/releases"
rm -f "$DL"/*
fetch() { # fetch FILE
    if [[ -n "$FROM_DIR" ]]; then
        cp "$FROM_DIR/$1" "$DL/$1" 2>/dev/null || die "$FROM_DIR has no $1"
    else
        local url="$RELEASES/download/v$VERSION/$1"
        [[ $VERSION == latest ]] && url="$RELEASES/latest/download/$1"
        curl -fsSL --retry 3 -o "$DL/$1" "$url" || die "could not download $url"
    fi
}
fetch SHA256SUMS
fetch SHA256SUMS.sig
WEB_TGZ=$(awk '{print $2}' "$DL/SHA256SUMS" | grep '^mycpanel-web-.*\.tar\.gz$' | head -1)
[[ -n "$WEB_TGZ" ]] || die "SHA256SUMS lists no panel archive"
VERSION=${WEB_TGZ#mycpanel-web-}
VERSION=${VERSION%.tar.gz}
task "Downloading the agent" fetch "mycpanel-agent-linux-$ARCH"
task "Downloading the panel" fetch "$WEB_TGZ"
# the signature: the key in this script (or --pubkey) must have signed the checksums
pub=$DL/release-pubkey.pem
if [[ -n "$PUBKEY_FILE" ]]; then cp "$PUBKEY_FILE" "$pub"; else printf '%s\n' "$RELEASE_PUBKEY" > "$pub"; fi
grep -q "BEGIN PUBLIC KEY" "$pub" || die "no release signing key in this script: pass --pubkey FILE"
[[ -s "$DL/SHA256SUMS.sig" ]] || die "the release is not signed (no SHA256SUMS.sig)"
openssl pkeyutl -verify -pubin -inkey "$pub" -rawin -in "$DL/SHA256SUMS" -sigfile "$DL/SHA256SUMS.sig" >/dev/null 2>&1 ||
    die "the release's signature does not match the release key: refusing to install it"
(cd "$DL" && grep -E " (mycpanel-agent-linux-$ARCH|$WEB_TGZ)\$" SHA256SUMS | sha256sum -c --quiet -) || die "a release file does not match its checksum"
ok "release $VERSION, signature and checksums verified"

# ---- backup (upgrades) ------------------------------------------------------

PANEL_UNITS="mycpanel-panel-php mycpanel-web mycpanel-queue mycpanel-queue-long-1 mycpanel-queue-long-2 mycpanel-queue-backups mycpanel-scheduler mycpanel-reverb mycpanel-broadcast"
UNITS="mycpanel-agent $PANEL_UNITS"
if [[ -n "$INSTALLED" ]]; then
    step "Backing up ${PREV_VERSION:-the installed version}"
    report running "backing up"
    bk=$STATE/update-backups/$(date +%Y%m%d-%H%M%S)-${PREV_VERSION:-unknown}
    mkdir -p "$bk/units" && chmod 0700 "$STATE/update-backups" "$bk"
    cp -a /usr/local/bin/mycpanel-agent "$bk/mycpanel-agent"
    for u in $UNITS; do
        if [[ -f /etc/systemd/system/$u.service ]]; then cp -a "/etc/systemd/system/$u.service" "$bk/units/"; fi
    done
    readlink "$PREFIX/current" > "$bk/current"
    cp -a "/etc/php/$PHP/fpm/conf.d/90-mycpanel-panel.ini" "$bk/panel.ini" 2>/dev/null || true
    cp -a "$PREFIX/shared/.env" "$bk/env"
    db=$PREFIX/shared/database/database.sqlite
    if [[ -s $db ]]; then
        # a consistent copy while the panel runs
        # wait for a busy panel (queue workers, scheduler) instead of failing at once, and say why if it still fails
        err=$(sqlite3 -cmd ".timeout 30000" "$db" ".backup '$bk/database.sqlite'" 2>&1) ||
            die "backing up the database failed: ${err:-no message} (database: $db, backup: $bk)"
    fi
    tar -czf "$bk/etc-mycpanel.tgz" -C /etc mycpanel
    # the newest 3 backups are kept
    ls -1dt "$STATE"/update-backups/*/ 2>/dev/null | tail -n +4 | xargs -r rm -rf
    BACKUP=$bk
    ok "$bk"
fi

# rollback (in a subshell, from on_exit): everything as it was before this run
rollback() {
    set -x
    local bk=$BACKUP
    # the account the previous version's panel ran as (www-data before 0.3)
    local user u
    user=$(sed -n 's/^User=//p' "$bk/units/mycpanel-queue.service")
    user=${user:-www-data}
    for u in $PANEL_UNITS; do systemctl stop "$u" || true; done
    for u in $UNITS; do
        if [[ ! -f $bk/units/$u.service && -f /etc/systemd/system/$u.service ]]; then
            systemctl disable --now "$u" || true
            rm -f "/etc/systemd/system/$u.service"
        fi
    done
    install -m 0755 "$bk/mycpanel-agent" /usr/local/bin/mycpanel-agent.old && mv -f /usr/local/bin/mycpanel-agent.old /usr/local/bin/mycpanel-agent
    cp -a "$bk"/units/*.service /etc/systemd/system/
    rm -rf /etc/mycpanel.failed && mv /etc/mycpanel /etc/mycpanel.failed && tar -xzf "$bk/etc-mycpanel.tgz" -C /etc && rm -rf /etc/mycpanel.failed
    cp -a "$bk/env" "$PREFIX/shared/.env"
    if [[ -f $bk/database.sqlite ]]; then
        install -o "$user" -g "$user" -m 0640 "$bk/database.sqlite" "$PREFIX/shared/database/database.sqlite.old"
        mv -f "$PREFIX/shared/database/database.sqlite.old" "$PREFIX/shared/database/database.sqlite"
        rm -f "$PREFIX/shared/database/database.sqlite-wal" "$PREFIX/shared/database/database.sqlite-shm"
    fi
    local old
    # (errexit does not apply here: the steps that matter are checked)
    old=$(cat "$bk/current")
    [[ -d $old ]] || { echo "the previous release $old is gone"; return 1; }
    chown -R "$user:$user" "$PREFIX/shared/storage" "$PREFIX/shared/database" "$old/web/bootstrap/cache"
    chown "$user:adm" /var/log/mycpanel/panel-auth.log
    if [[ $user == www-data ]]; then
        chown root:root "$PREFIX" && chmod 0755 "$PREFIX" "$PREFIX/shared/storage"
        if [[ -f $bk/panel.ini ]]; then cp -a "$bk/panel.ini" "/etc/php/$PHP/fpm/conf.d/90-mycpanel-panel.ini"; fi
    fi
    ln -sfn "$old" "$PREFIX/current.old" && mv -Tf "$PREFIX/current.old" "$PREFIX/current"
    systemctl daemon-reload
    systemctl restart "php${PHP:-}-fpm" 2>/dev/null || systemctl restart 'php*-fpm' || true
    systemctl restart mycpanel-agent || true
    local i
    for i in $(seq 1 60); do
        curl -sf --unix-socket "$SOCK" http://agent/v1/health >/dev/null && break
        sleep 0.5
    done
    for u in $PANEL_UNITS; do
        if [[ -f /etc/systemd/system/$u.service ]]; then systemctl restart "$u" || true; fi
    done
    curl -sf --unix-socket "$SOCK" http://agent/v1/health
}

# ---- 5. agent ------------------------------------------------------------

step "Installing the agent"
report running "installing $VERSION"
install -m 0755 "$DL/mycpanel-agent-linux-$ARCH" /usr/local/bin/mycpanel-agent.new
mv -f /usr/local/bin/mycpanel-agent.new /usr/local/bin/mycpanel-agent
if ! id -u "$PANEL_USER" >/dev/null 2>&1; then
    run useradd --system --user-group --no-create-home --home-dir "$PREFIX" --shell /usr/sbin/nologin "$PANEL_USER"
fi
PANEL_UID=$(id -u "$PANEL_USER")
PANEL_GID=$(getent group "$PANEL_USER" | cut -d: -f3)
mkdir -p /etc/mycpanel /var/log/mycpanel
touch /var/log/mycpanel/panel-auth.log
chown "$PANEL_USER:adm" /var/log/mycpanel/panel-auth.log
chmod 0640 /var/log/mycpanel/panel-auth.log

flags=(--socket "$SOCK" --socket-gid "$PANEL_GID" --allowed-uids "0,$PANEL_UID" --webserver "$WEBSERVER" --web-group www-data
    --acme-email "$ACME_EMAIL" --panel-root "$PREFIX/current/web/public" --panel-port "$PANEL_PORT"
    --panel-user "$PANEL_USER" --panel-php-socket "$PANEL_PHP_SOCK" --panel-reverb-port 8081 --panel-auth-log /var/log/mycpanel/panel-auth.log --updates)
if [[ $WEBSERVER == apache && $HTACCESS == yes ]]; then flags+=(--apache-htaccess); fi
if [[ -n "$HOSTNAME_" ]]; then flags+=(--panel-host "$HOSTNAME_"); fi
if [[ -n "$ACME_DIRECTORY" ]]; then flags+=(--acme-directory "$ACME_DIRECTORY"); fi
if [[ -n "$UPDATE_API" ]]; then flags+=(--update-api "$UPDATE_API"); fi
# the web server's config test opens its logs; crontab writes its spool
rw=(/etc /home -/var/mail -/var/www -/var/log/nginx -/var/log/apache2 -/var/spool/cron)
for f in sftp cron files limits backups imports apps deploy firewall mail dns; do
    if has_feature $f; then flags+=("--$f"); fi
done
engines=$(db_engines)
if [[ -n "$engines" ]]; then flags+=(--databases "$engines"); fi
if has_feature dns; then
    rw+=(-/var/lib/bind)
    if systemctl list-unit-files named.service --no-legend | grep -q named; then flags+=(--dns-service named); else flags+=(--dns-service bind9); fi
fi
if has_feature mail; then rw+=(-/var/lib/postsrsd -/var/lib/rspamd -/var/spool/postfix -/var/lib/roundcube); fi

{
    echo "# managed-by: mycpanel installer (rerun install.sh to change it)"
    echo "[Unit]"
    echo "Description=mycpanel privileged host agent"
    echo "After=network.target"
    echo
    echo "[Service]"
    echo "ExecStart=/usr/local/bin/mycpanel-agent ${flags[*]}"
    # systemd creates /run/mycpanel as root:root 0750: the panel must
    # reach the socket inside it, so the directory gets the panel's group. Not
    # Group= on the agent, which would change the group the whole agent runs as.
    echo "ExecStartPost=/usr/bin/chgrp $PANEL_USER /run/mycpanel"
    cat <<'EOF'
RuntimeDirectory=mycpanel
RuntimeDirectoryMode=0750
RuntimeDirectoryPreserve=yes
LogsDirectory=mycpanel
StateDirectory=mycpanel
StateDirectoryMode=0711
Restart=on-failure
RestartSec=2
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes
LockPersonality=yes
EOF
    echo "ReadWritePaths=${rw[*]}"
    echo
    echo "[Install]"
    echo "WantedBy=multi-user.target"
} > /etc/systemd/system/mycpanel-agent.service
run systemctl daemon-reload
run systemctl enable mycpanel-agent

# ---- 6. panel ------------------------------------------------------------

step "Installing the panel"
REL=$PREFIX/releases/$VERSION
SHARED=$PREFIX/shared
mkdir -p "$PREFIX/releases" "$SHARED/storage" "$SHARED/database"
rm -rf "$REL.new"
mkdir -p "$REL.new"
run tar -xzf "$DL/$WEB_TGZ" -C "$REL.new" --no-same-owner --no-same-permissions
# the panel's account runs it from here: writable by root only
chmod -R u+rwX,go+rX,go-w "$REL.new"
rm -rf "$REL"
mv "$REL.new" "$REL"
W=$REL/web
# state that outlives releases: .env, storage, the database
if [[ ! -d "$SHARED/storage/framework" ]]; then cp -a "$W/storage/." "$SHARED/storage/"; fi
mkdir -p "$SHARED"/storage/{app/public,framework/{cache/data,sessions,views},logs}
rm -rf "$W/storage" && ln -s "$SHARED/storage" "$W/storage"
touch "$SHARED/database/database.sqlite"
ln -sfn "$SHARED/.env" "$W/.env"
chown -R root:root "$REL"
# (an upgrade from before 0.3 also moves what www-data owned to the panel's account)
systemctl stop $PANEL_UNITS 2>/dev/null || true
chown -R "$PANEL_USER:$PANEL_USER" "$SHARED/storage" "$SHARED/database" "$W/bootstrap/cache"
chmod 0750 "$SHARED/database" "$SHARED/storage"
# nobody else, the sites' web server included, gets into the panel's folder
chown "root:$PANEL_USER" "$PREFIX"
chmod 0750 "$PREFIX"
rm -f "/etc/php/$PHP/fpm/conf.d/90-mycpanel-panel.ini"

envset() { # envset KEY VALUE: set unless already set
    grep -q "^$1=" "$SHARED/.env" || echo "$1=$2" >> "$SHARED/.env"
}
envforce() { # envforce KEY VALUE: set (installer-owned values)
    if grep -q "^$1=" "$SHARED/.env"; then sed -i "s|^$1=.*|$1=$2|" "$SHARED/.env"; else echo "$1=$2" >> "$SHARED/.env"; fi
}
rnd() { head -c 48 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c "${1:-32}"; }
umask 027
[[ -f "$SHARED/.env" ]] || { echo "# managed-by: mycpanel installer; settings you add are kept" > "$SHARED/.env"; }
umask 022
PANEL_URL="https://${HOSTNAME_:-${PUBLIC_IP:-localhost}}:$PANEL_PORT"
[[ $PANEL_PORT == 443 ]] && PANEL_URL="https://${HOSTNAME_:-${PUBLIC_IP:-localhost}}"
envset APP_NAME mycpanel
envforce APP_ENV production
envforce APP_DEBUG false
envforce APP_URL "$PANEL_URL"
envset APP_KEY "base64:$(head -c 32 /dev/urandom | base64)"
envset LOG_CHANNEL daily
envforce DB_CONNECTION sqlite
envforce DB_DATABASE "$SHARED/database/database.sqlite"
envset SESSION_DRIVER database
envset SESSION_SECURE_COOKIE true
envset QUEUE_CONNECTION database
envset CACHE_STORE database
envforce AGENT_SOCKET "$SOCK"
envset BROADCAST_CONNECTION reverb
envset REVERB_APP_ID "$(shuf -i 100000-999999 -n 1)"
envset REVERB_APP_KEY "$(rnd 20)"
envset REVERB_APP_SECRET "$(rnd 40)"
envforce REVERB_HOST 127.0.0.1
envforce REVERB_PORT 8081
envforce REVERB_SCHEME http
envforce REVERB_SERVER_HOST 127.0.0.1
envforce REVERB_SERVER_PORT 8081
envset REQUIRE_ADMIN_2FA true
envforce FAILED_LOGIN_LOG /var/log/mycpanel/panel-auth.log
if has_feature mail; then envset MAIL_MAILER sendmail; else envset MAIL_MAILER log; fi
envset MAIL_FROM_ADDRESS "mycpanel@${HOSTNAME_:-$(hostname -f)}"
chown "root:$PANEL_USER" "$SHARED/.env"
chmod 0640 "$SHARED/.env"

artisan() { runuser -u "$PANEL_USER" -- "php$PHP" "$W/artisan" "$@"; }
panel_caches() { artisan optimize:clear && artisan config:cache && artisan route:cache && artisan view:cache; }
task "Setting up the panel's database" artisan migrate --force
task "Caching the panel's configuration, routes and views" panel_caches
run "php$PHP" "$W/artisan" storage:link --force
ln -sfn "$REL" "$PREFIX/current.new" && mv -Tf "$PREFIX/current.new" "$PREFIX/current"
# keep the last 3 releases
ls -1dt "$PREFIX"/releases/*/ 2>/dev/null | tail -n +4 | xargs -r rm -rf
ok "panel $VERSION in $REL"

step "Starting services"
unit() { # unit NAME DESCRIPTION COMMAND...
    local name=$1 desc=$2
    shift 2
    # what sends mail must be able to run postdrop, which is setgid: with
    # NoNewPrivileges sendmail fails, and keeps trying for ever
    local nnp=yes
    case $name in mycpanel-queue*|mycpanel-scheduler) nnp=no ;; esac
    cat > "/etc/systemd/system/$name.service" <<EOF
# managed-by: mycpanel installer
[Unit]
Description=mycpanel: $desc
After=network.target mycpanel-agent.service

[Service]
User=$PANEL_USER
WorkingDirectory=$PREFIX/current/web
ExecStart=/usr/bin/php$PHP $PREFIX/current/web/artisan $*
Restart=always
RestartSec=3
NoNewPrivileges=$nnp
PrivateTmp=yes

[Install]
WantedBy=multi-user.target
EOF
}
unit mycpanel-queue "queue worker" queue:work --queue=default --tries=3 --max-time=3600
unit mycpanel-queue-long-1 "worker for long jobs" queue:work long --queue=long --timeout=7600 --max-time=3600
unit mycpanel-queue-long-2 "worker for long jobs" queue:work long --queue=long --timeout=7600 --max-time=3600
unit mycpanel-queue-backups "backup and restore worker" queue:work backups --queue=backups --timeout=22000
unit mycpanel-scheduler "scheduler" schedule:work
unit mycpanel-reverb "live updates (Reverb)" reverb:start --host=127.0.0.1 --port=8081
unit mycpanel-broadcast "monitoring broadcaster" mycpanel:broadcast-monitoring
# the panel's PHP: its own FPM, run entirely as the panel's account. About
# 100 MB of memory per worker at most times: from 10 on 1 GB to 40.
children=$(awk '/MemTotal/ {n=int($2/1024/150); print (n<10)?10:(n>40)?40:n}' /proc/meminfo)
cat > /etc/mycpanel/panel-php.conf <<EOF
; managed-by: mycpanel installer: the panel's own PHP-FPM
[global]
error_log = syslog
syslog.ident = mycpanel-panel-php

[panel]
listen = $PANEL_PHP_SOCK
listen.mode = 0600
pm = dynamic
pm.max_children = $children
pm.start_servers = 3
pm.min_spare_servers = 2
pm.max_spare_servers = 6
pm.max_requests = 1000
php_admin_value[upload_max_filesize] = 2G
php_admin_value[post_max_size] = 2G
php_admin_value[memory_limit] = 512M
php_admin_value[max_execution_time] = 3600
php_admin_value[max_input_time] = 3600
php_admin_flag[display_errors] = off
php_admin_flag[expose_php] = off
EOF
cat > /etc/systemd/system/mycpanel-panel-php.service <<EOF
# managed-by: mycpanel installer
[Unit]
Description=mycpanel: the panel's PHP
After=network.target

[Service]
Type=notify
User=$PANEL_USER
ExecStart=/usr/sbin/php-fpm$PHP --nodaemonize --fpm-config /etc/mycpanel/panel-php.conf
ExecReload=/bin/kill -USR2 \$MAINPID
RuntimeDirectory=mycpanel-panel
RuntimeDirectoryMode=0700
Restart=always
RestartSec=2
PrivateTmp=yes
# (no PrivateDevices: it implies NoNewPrivileges here, and the panel sends mail)
ProtectSystem=full
ProtectHome=yes

[Install]
WantedBy=multi-user.target
EOF
cat > /etc/systemd/system/mycpanel-web.service <<EOF
# managed-by: mycpanel installer
[Unit]
Description=mycpanel: the panel's web server
After=network.target mycpanel-agent.service mycpanel-panel-php.service

[Service]
ExecStart=/usr/sbin/nginx -c $STATE/panel-web/nginx.conf -g "daemon off;"
ExecReload=/bin/kill -HUP \$MAINPID
KillSignal=SIGQUIT
TimeoutStopSec=5
Restart=always
RestartSec=2
NoNewPrivileges=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectSystem=strict
ProtectHome=yes
ReadWritePaths=$STATE/panel-web

[Install]
WantedBy=multi-user.target
EOF
run systemctl daemon-reload
declare -A UNIT_DESC=([mycpanel-agent]="the agent" [mycpanel-panel-php]="the panel's PHP" [mycpanel-web]="the panel's web server"
    [mycpanel-queue-long-1]="long jobs" [mycpanel-queue-long-2]="long jobs" [mycpanel-queue]="queue worker" [mycpanel-queue-backups]="backup worker"
    [mycpanel-scheduler]="scheduler" [mycpanel-reverb]="live updates" [mycpanel-broadcast]="monitoring broadcaster")
for u in $UNITS; do run systemctl enable "$u"; done
# the agent first: it writes the configuration of the panel's web server
task "mycpanel-agent (${UNIT_DESC[mycpanel-agent]})" systemctl restart mycpanel-agent
wait_agent() { for _ in $(seq 1 60); do [[ -S $SOCK ]] && agent GET /v1/health >/dev/null 2>&1 && return 0; sleep 0.5; done; return 1; }
spin "Waiting for the agent to answer" wait_agent || { journalctl -u mycpanel-agent -n 30 --no-pager >&2; die "the agent did not start (journalctl -u mycpanel-agent)"; }
for u in $PANEL_UNITS; do
    task "$u (${UNIT_DESC[$u]})" systemctl restart "$u"
done
# the check above runs as root; the panel's account must get through too
runuser -u "$PANEL_USER" -- curl -sf --max-time 10 --unix-socket "$SOCK" http://agent/v1/health >/dev/null ||
    die "the panel's user ($PANEL_USER) cannot reach the agent at $SOCK (ls -ld $(dirname "$SOCK") $SOCK)"
running=$(agent GET /v1/health | sed -n 's/.*"version":"\([^"]*\)".*/\1/p')
[[ $running == "${VERSION%-dev*}" ]] || die "the agent reports version $running, not ${VERSION%-dev*}"
ok "agent $running and the panel's workers are running"

# ---- 7. admin, firewall, certificate --------------------------------------

step "First administrator"
SETUP_LINK=""
if [[ -z "$INSTALLED" ]]; then
    out=$(runuser -u "$PANEL_USER" -- "php$PHP" "$W/artisan" mycpanel:make-admin "$ADMIN_EMAIL" --setup-link 2>&1) || die "creating the admin failed: $out"
    log "$(echo "$out" | head -1)"
    SETUP_LINK=$(echo "$out" | grep -o 'https\?://[^ ]*reset-password[^ ]*' | head -1)
    ok "$ADMIN_EMAIL"
else
    say "kept (a new password link: runuser -u $PANEL_USER -- php$PHP $W/artisan mycpanel:make-admin $ADMIN_EMAIL --setup-link)"
fi

if has_feature firewall; then
    step "Firewall"
    status=$(agent GET /v1/firewall || true)
    if [[ $status == *'"enabled":true'* ]]; then
        ok "already on (openings follow the features)"
    else
        res=$(agent POST /v1/firewall '{"settings":{"enabled":true,"rules":[],"blocked":[]}}')
        token=$(echo "$res" | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
        [[ -n "$token" ]] || die "turning on the firewall failed: $res"
        # this script is still connected: the change can be kept
        res=$(agent POST /v1/firewall/confirm "{\"token\":\"$token\"}")
        [[ $res == *confirmed* ]] || die "confirming the firewall failed: $res"
        ok "on: SSH, the panel port and what the features need are open"
    fi
    f2b=$(agent POST /v1/firewall/fail2ban '{"settings":{"enabled":true,"max_retry":5,"find_min":10,"ban_min":60,"escalating":true}}' || true)
    if [[ $f2b == *error* ]]; then warn "fail2ban: $f2b"; else ok "fail2ban: SSH, panel logins$(has_feature mail && echo ', mail') protected"; fi
fi

step "Panel certificate"
if [[ -n "$HOSTNAME_" ]]; then
    spin "Asking Let's Encrypt for a certificate for $HOSTNAME_" agent POST /v1/panel/certificate '{}' || true
    res=$SPIN_OUT
    if [[ $res == *'"self_signed":false'* ]]; then
        ok "Let's Encrypt certificate for $HOSTNAME_"
    else
        warn "no Let's Encrypt certificate yet ($(echo "$res" | sed -n 's/.*"error":"\([^"]*\)".*/\1/p' | cut -c1-200)): the panel uses a self-signed one and retries every 6 hours"
    fi
else
    say "self-signed (no hostname): the browser will warn once"
fi

# ---- 8. checks and summary -------------------------------------------------

step "Checking the result"
code=$(curl -sk -o /dev/null -w '%{http_code}' --resolve "${HOSTNAME_:-localhost}:$PANEL_PORT:127.0.0.1" "https://${HOSTNAME_:-localhost}:$PANEL_PORT/up" || true)
[[ $code == 200 ]] && ok "the panel answers on port $PANEL_PORT" || die "the panel does not answer on port $PANEL_PORT (HTTP $code): see $LOG and journalctl -u mycpanel-web -u mycpanel-panel-php"
for u in $UNITS "$WEB_SERVICE" "php$PHP-fpm"; do
    systemctl is-active --quiet "$u" && ok "$u" || warn "$u is not running (journalctl -u $u)"
done
if has_feature limits && ! quotaon -pu / 2>/dev/null | grep -q "is on"; then
    warn "disk quotas are off for /home: disk limits are shown, not enforced (see the setup page)"
fi

cat > "$CONF" <<EOF
# managed-by: mycpanel installer: the settings of this installation (rerun install.sh to change them)
VERSION=$(printf '%q' "$VERSION")
HOSTNAME_=$(printf '%q' "$HOSTNAME_")
ADMIN_EMAIL=$(printf '%q' "$ADMIN_EMAIL")
ACME_EMAIL=$(printf '%q' "$ACME_EMAIL")
WEBSERVER=$(printf '%q' "$WEBSERVER")
FEATURES=$(printf '%q' "$FEATURES")
PANEL_PORT=$(printf '%q' "$PANEL_PORT")
HTACCESS=$(printf '%q' "$HTACCESS")
ACME_DIRECTORY=$(printf '%q' "$ACME_DIRECTORY")
UPDATE_API=$(printf '%q' "$UPDATE_API")
EOF
chmod 0600 "$CONF"

FINISHED=1
report done "mycpanel $VERSION is running"

echo
done_word=installed
[[ -n "$INSTALLED" ]] && done_word="upgraded (from ${PREV_VERSION:-?})"
echo "${G}${B}${TICK} mycpanel $VERSION is $done_word${N} ${D}in $(duration "$SECONDS")${N}"
echo "   Panel:  $PANEL_URL/"
if [[ -n "$SETUP_LINK" ]]; then
    echo "   Set the administrator's password (link valid for 60 minutes):"
    echo "   $SETUP_LINK"
    echo "   Then set up two-factor authentication, which administrators must use."
fi
echo "   Next:   the setup page ($PANEL_URL/admin/setup) lists what is left to do."
if [[ ${#WARNINGS[@]} -gt 0 ]]; then
    echo "   ${Y}Warnings:${N}"
    for w in "${WARNINGS[@]}"; do echo "   - $w"; done
fi
echo "   Log:    $LOG"
log "done: $VERSION"
