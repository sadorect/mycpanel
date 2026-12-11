#!/usr/bin/env bash
# Creates the release signing key pair (Ed25519), once:
#   release-key.pem              private: keep it OUT of the repository; store
#                                it as the RELEASE_SIGNING_KEY secret of CI
#   scripts/release-pubkey.pem   public: commit it; build-release.sh puts it
#                                into install.sh, which refuses releases
#                                not signed with the private key
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
key=${1:-release-key.pem}
if [[ -e "$key" || -e "$ROOT/scripts/release-pubkey.pem" ]]; then
    echo "a key already exists; delete it first if you really mean to replace it" >&2
    exit 1
fi
(umask 077 && openssl genpkey -algorithm ed25519 -out "$key")
openssl pkey -in "$key" -pubout -out "$ROOT/scripts/release-pubkey.pem"
echo "private key: $key (keep it secret and backed up)"
echo "public key:  scripts/release-pubkey.pem (commit it)"
