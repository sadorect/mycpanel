#!/usr/bin/env bash
# Builds a release of mycpanel into dist/VERSION:
#   mycpanel-agent-linux-amd64, mycpanel-agent-linux-arm64  static agent binaries
#   mycpanel-mcp-{linux,darwin}-{amd64,arm64}, mycpanel-mcp-windows-amd64.exe
#                                 the MCP server for AI assistants (step 31)
#   mycpanel-web-VERSION.tar.gz   the panel with vendor/ and built assets
#   install.sh                    the installer, with the release public key in it
#   SHA256SUMS, SHA256SUMS.sig    checksums, signed (Ed25519) when a key is given
#
#   scripts/build-release.sh 0.22.0                       release of HEAD (clean tree)
#   SIGNING_KEY=release-key.pem scripts/build-release.sh 0.22.0
#   ALLOW_DIRTY=1 scripts/build-release.sh 0.22.0-dev    test build of the working tree
#   PHP_BIN=php8.5 ...                                   PHP for composer (8.4+)
#
# The version must match the agent's server.Version. Create the key pair once
# with scripts/release-key.sh; keep the private key out of the repository
# (CI reads it from the RELEASE_SIGNING_KEY secret).
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
VERSION=${1:?usage: build-release.sh VERSION}
OUT=$ROOT/dist/$VERSION
PUBKEY=${PUBKEY:-$ROOT/scripts/release-pubkey.pem}  # PUBKEY=FILE: another key (test builds)

agent_version=$(sed -n 's/^const Version = "\(.*\)"/\1/p' "$ROOT/agent/internal/server/server.go")
if [[ "${VERSION%-dev*}" != "$agent_version" ]]; then
    echo "version $VERSION does not match the agent's $agent_version (agent/internal/server/server.go)" >&2
    exit 1
fi
if [[ -z "${ALLOW_DIRTY:-}" ]] && [[ -n "$(git -C "$ROOT" status --porcelain -- agent web scripts)" ]]; then
    echo "uncommitted changes in agent/, web/ or scripts/ (ALLOW_DIRTY=1 builds them anyway)" >&2
    exit 1
fi
# the installer extracts as root and runs the panel as its own account: whatever the
# caller's umask, the files must be readable by others
umask 022
rm -rf "$OUT"
mkdir -p "$OUT"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

echo "== agent"
# the agent checks the releases it updates to with the same key
keyflag=""
if [[ -f "$PUBKEY" ]]; then keyflag="-X main.releasePubKey=$(base64 -w0 "$PUBKEY")"; fi
for arch in amd64 arm64; do
    (cd "$ROOT/agent" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "-s -w $keyflag" \
        -o "$OUT/mycpanel-agent-linux-$arch" ./cmd/mycpanel-agent)
done

echo "== mcp"
for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do
    os=${target%/*} arch=${target#*/} ext=""
    [[ $os == windows ]] && ext=.exe
    (cd "$ROOT/agent" && CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.version=$VERSION" \
        -o "$OUT/mycpanel-mcp-$os-$arch$ext" ./cmd/mycpanel-mcp)
done

echo "== panel"
if [[ -n "${ALLOW_DIRTY:-}" ]]; then
    rsync -a --exclude node_modules --exclude vendor --exclude .env --exclude 'database/*.sqlite' \
        --exclude 'storage/logs/*.log' --exclude 'storage/framework/*/*' --exclude 'public/build' --exclude 'public/hot' \
        "$ROOT/web/" "$work/web/"
else
    git -C "$ROOT" archive HEAD web | tar -x -C "$work"
fi
(
    cd "$work/web"
    "${PHP_BIN:-php}" "$(command -v composer)" install --no-dev --optimize-autoloader --no-interaction --no-progress --quiet
    npm ci --no-audit --no-fund --silent
    npm run build --silent
    rm -rf node_modules tests .env .env.* phpunit.xml .phpunit* .editorconfig .gitattributes
    cp "$ROOT/web/.env.example" .env.example
    echo "$VERSION" > VERSION
)
tar -czf "$OUT/mycpanel-web-$VERSION.tar.gz" --owner=0 --group=0 --numeric-owner --mode=u+rwX,go+rX,go-w -C "$work" web
if tar -tvzf "$OUT/mycpanel-web-$VERSION.tar.gz" | grep -qv '^[-dl]r..r..r'; then
    echo "the panel archive has files others cannot read" >&2
    exit 1
fi

echo "== installer"
if [[ -f "$PUBKEY" ]]; then
    python3 - "$ROOT/scripts/install.sh" "$PUBKEY" "$VERSION" > "$OUT/install.sh" <<'PY'
import sys
src, key, version = sys.argv[1:]
s = open(src).read()
s = s.replace("RELEASE_PUBKEY=''", "RELEASE_PUBKEY='" + open(key).read().strip() + "'", 1)
s = s.replace('DEFAULT_VERSION=latest', 'DEFAULT_VERSION=' + version, 1)
sys.stdout.write(s)
PY
else
    echo "warning: no $PUBKEY: install.sh needs --pubkey FILE to check this release" >&2
    sed "s/^DEFAULT_VERSION=latest/DEFAULT_VERSION=$VERSION/" "$ROOT/scripts/install.sh" > "$OUT/install.sh"
fi
chmod +x "$OUT/install.sh"

(cd "$OUT" && sha256sum mycpanel-agent-linux-* mycpanel-mcp-* "mycpanel-web-$VERSION.tar.gz" install.sh > SHA256SUMS)
if [[ -n "${SIGNING_KEY:-}" ]]; then
    openssl pkeyutl -sign -inkey "$SIGNING_KEY" -rawin -in "$OUT/SHA256SUMS" -out "$OUT/SHA256SUMS.sig"
    if [[ -f "$PUBKEY" ]] && ! openssl pkeyutl -verify -pubin -inkey "$PUBKEY" -rawin -in "$OUT/SHA256SUMS" -sigfile "$OUT/SHA256SUMS.sig" >/dev/null; then
        echo "the signing key does not match $PUBKEY" >&2
        exit 1
    fi
else
    echo "warning: SIGNING_KEY not set: the release is unsigned" >&2
fi
ls -la "$OUT"
