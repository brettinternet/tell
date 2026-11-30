#!/bin/sh
# Release signing credentials on a GitHub macOS runner. Never prints a secret.
#   import   Developer ID into a job keychain; notary key to $RUNNER_TEMP
#   check    sign a probe and query notary history; submits nothing
#   cleanup  remove the notary key and job keychain (run in an always() step)
set -eu
: "${RUNNER_TEMP:?}"
keychain="$RUNNER_TEMP/tell-signing.keychain-db"
p12="$RUNNER_TEMP/developer-id.p12"
NOTARY_KEY_PATH="$RUNNER_TEMP/notary-key.p8"

case "${1:-}" in
  import)
    : "${DEVELOPER_ID_IDENTITY:?}"
    for name in DEVELOPER_ID_P12_BASE64 DEVELOPER_ID_P12_PASSWORD NOTARY_KEY_P8_BASE64; do
      test -n "$(printenv "$name" || true)" || {
        echo "Release secret $name is missing; add it to the release environment" >&2
        exit 1
      }
    done
    password=$(openssl rand -hex 32)
    security create-keychain -p "$password" "$keychain"
    security set-keychain-settings -lut 21600 "$keychain"
    security unlock-keychain -p "$password" "$keychain"
    (umask 077 && printf '%s' "$DEVELOPER_ID_P12_BASE64" | base64 --decode > "$p12")
    security import "$p12" -k "$keychain" -P "$DEVELOPER_ID_P12_PASSWORD" -T /usr/bin/codesign >/dev/null
    rm -f "$p12"
    security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "$password" "$keychain" >/dev/null
    # Search the job keychain first. The certificate must chain to Apple's
    # root as is; never add trust settings.
    # shellcheck disable=SC2046 # runner keychain paths contain no spaces
    security list-keychains -d user -s "$keychain" $(security list-keychains -d user | tr -d '"')
    security find-identity -v -p codesigning "$keychain" | grep -qF "\"$DEVELOPER_ID_IDENTITY\"" || {
      echo "The imported certificate is not a valid \"$DEVELOPER_ID_IDENTITY\" identity" >&2
      exit 1
    }
    (umask 077 && printf '%s' "$NOTARY_KEY_P8_BASE64" | base64 --decode > "$NOTARY_KEY_PATH")
    echo "Signing identity is valid and available to codesign"
    ;;
  check)
    : "${DEVELOPER_ID_IDENTITY:?}" "${NOTARY_KEY_ID:?}" "${NOTARY_ISSUER_ID:?}"
    probe="$RUNNER_TEMP/signing-probe"
    cp /usr/bin/true "$probe"
    codesign --force --options runtime --timestamp --sign "$DEVELOPER_ID_IDENTITY" "$probe"
    codesign --verify --strict "$probe"
    xcrun notarytool history --key "$NOTARY_KEY_PATH" --key-id "$NOTARY_KEY_ID" --issuer "$NOTARY_ISSUER_ID" \
      --output-format json >/dev/null
    echo "Signing identity and notary credentials are valid"
    ;;
  cleanup)
    rm -f "$NOTARY_KEY_PATH" "$p12"
    if [ -e "$keychain" ]; then
      security delete-keychain "$keychain"
    fi
    ;;
  *)
    echo "usage: $0 import|check|cleanup" >&2
    exit 2
    ;;
esac
