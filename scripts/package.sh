#!/bin/sh
set -eu

# Stable version tags only; keep metadata safe for Go's linker flag parser.
: "${VERSION:?set VERSION to vX.Y.Z}"
printf '%s\n' "$VERSION" | grep -Eq '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$' || {
  echo "VERSION must be a stable vX.Y.Z tag" >&2
  exit 1
}
# macOS archives include Tell.app, which only builds on macOS.
test "$(uname -s)" = Darwin || {
  echo "Packaging requires macOS" >&2
  exit 1
}
app=bin/Tell.app
test "$(lipo -archs "$app/Contents/MacOS/Tell")" = "x86_64 arm64" || {
  echo "$app is not universal; run task macos:build" >&2
  exit 1
}
# With DEVELOPER_ID_IDENTITY set (always in the release workflow), every macOS
# artifact is Developer ID signed and notarized or packaging fails. Without it,
# Tell.app stays ad-hoc signed for local checks.
identity=${DEVELOPER_ID_IDENTITY:-}
if [ -n "$identity" ]; then
  : "${NOTARY_KEY_PATH:?required with DEVELOPER_ID_IDENTITY}" "${NOTARY_KEY_ID:?required with DEVELOPER_ID_IDENTITY}" \
    "${NOTARY_ISSUER_ID:?required with DEVELOPER_ID_IDENTITY}"
fi
BUILD_COMMIT=${BUILD_COMMIT:-$(git rev-parse HEAD)}
BUILD_TIME=${BUILD_TIME:-$(git show -s --format=%cI "$BUILD_COMMIT")}
printf '%s\n' "$BUILD_COMMIT" | grep -Eq '^[0-9a-f]{40}$'
printf '%s\n' "$BUILD_TIME" | grep -Eq '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(Z|[+-][0-9]{2}:[0-9]{2})$'
export VERSION BUILD_COMMIT BUILD_TIME
release_dir="dist/release/$VERSION"
mkdir -p "$release_dir"
# A fresh stage: no stale files enter an archive or the notary submission.
stage=$(mktemp -d "${TMPDIR:-/tmp}/tell-package.XXXXXX")

sign() {
  if [ -n "$identity" ]; then
    codesign --force --options runtime --timestamp --sign "$identity" "$@"
  else
    codesign --force --sign - "$@"
  fi
}

targets="linux/amd64/linux/x64 linux/arm64/linux/arm64 darwin/amd64/macos/x64 darwin/arm64/macos/arm64"
for target in $targets; do
  goos=${target%%/*}; rest=${target#*/}
  goarch=${rest%%/*}
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -trimpath \
    -ldflags "-s -w -X main.buildVersion=${VERSION#v} -X main.buildCommit=$BUILD_COMMIT -X main.buildTime=$BUILD_TIME" \
    -o "$stage/$goos-$goarch/bin/tell" ./cmd/tell
done

# Launch Services prefers the highest bundle version among registered copies.
macos="$stage/macos"
mkdir "$macos"
ditto "$app" "$macos/Tell.app"
plutil -replace CFBundleShortVersionString -string "${VERSION#v}" "$macos/Tell.app/Contents/Info.plist"
plutil -replace CFBundleVersion -string "${VERSION#v}" "$macos/Tell.app/Contents/Info.plist"
sign "$macos/Tell.app"
if [ -n "$identity" ]; then
  for goarch in amd64 arm64; do
    sign --identifier com.brettinternet.tell.cli "$stage/darwin-$goarch/bin/tell"
  done
  # One submission covers the app and both binaries. A bare Mach-O cannot be
  # stapled; Gatekeeper checks its ticket online on first run.
  mkdir "$stage/notary"
  ditto "$macos/Tell.app" "$stage/notary/Tell.app"
  for goarch in amd64 arm64; do
    ditto "$stage/darwin-$goarch/bin/tell" "$stage/notary/tell-$goarch"
  done
  ditto -c -k --keepParent "$stage/notary" "$stage/notary.zip"
  result=$(xcrun notarytool submit "$stage/notary.zip" --key "$NOTARY_KEY_PATH" --key-id "$NOTARY_KEY_ID" \
    --issuer "$NOTARY_ISSUER_ID" --wait --output-format json) || true
  status=$(printf '%s' "$result" | plutil -extract status raw -o - - 2>/dev/null) || status=
  id=$(printf '%s' "$result" | plutil -extract id raw -o - - 2>/dev/null) || id=
  if [ "$status" != Accepted ]; then
    echo "Notarization was not accepted (status: ${status:-unknown})" >&2
    printf '%s\n' "$result" >&2
    if [ -n "$id" ]; then
      xcrun notarytool log "$id" --key "$NOTARY_KEY_PATH" --key-id "$NOTARY_KEY_ID" --issuer "$NOTARY_ISSUER_ID" >&2 || true
    fi
    exit 1
  fi
  echo "Notarization accepted: $id"
  xcrun stapler staple "$macos/Tell.app"
fi

# List entries explicitly; no AppleDouble or other stray files enter an archive.
for target in $targets; do
  goos=${target%%/*}; rest=${target#*/}
  goarch=${rest%%/*}; rest=${rest#*/}
  platform=${rest%%/*}; arch=${rest#*/}
  archive="$release_dir/tell-$VERSION-$platform-$arch.tar.gz"
  if [ "$goos" = darwin ]; then
    COPYFILE_DISABLE=1 tar -czf "$archive" -C "$stage/$goos-$goarch" bin/tell -C "$macos" Tell.app
  else
    COPYFILE_DISABLE=1 tar -czf "$archive" -C "$stage/$goos-$goarch" bin/tell
  fi
done

(
  cd "$release_dir"
  shasum -a 256 "tell-$VERSION-linux-x64.tar.gz" "tell-$VERSION-linux-arm64.tar.gz" \
    "tell-$VERSION-macos-x64.tar.gz" "tell-$VERSION-macos-arm64.tar.gz" > checksums.txt
)
sh scripts/check-package.sh
