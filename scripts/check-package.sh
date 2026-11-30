#!/bin/sh
set -eu
: "${VERSION:?}" "${BUILD_COMMIT:?}" "${BUILD_TIME:?}"
release_dir="$(pwd)/dist/release/$VERSION"
identity=${DEVELOPER_ID_IDENTITY:-}
(cd "$release_dir" && shasum -a 256 -c checksums.txt)
for arch in x64 arm64; do
  test "$(tar -tzf "$release_dir/tell-$VERSION-linux-$arch.tar.gz")" = bin/tell
done

# Extract into ignored build output; never consult personal Tell configuration.
check_dir=dist/package-check
mkdir -p "$check_dir"
for arch in x64 arm64; do
  archive="$release_dir/tell-$VERSION-macos-$arch.tar.gz"
  # Only bin/tell and the Tell.app bundle, nothing beside them.
  test "$(tar -tzf "$archive" | grep -Ev '^(bin/tell|Tell\.app/.*)$' || true)" = ""
  out="$check_dir/macos-$arch"
  mkdir -p "$out"
  tar -xzf "$archive" -C "$out"
  app="$out/Tell.app"
  test -x "$out/bin/tell"
  test "$(lipo -archs "$app/Contents/MacOS/Tell")" = "x86_64 arm64"
  test "$(plutil -extract CFBundleShortVersionString raw "$app/Contents/Info.plist")" = "${VERSION#v}"
  codesign --verify --deep --strict "$app"
  if [ -n "$identity" ]; then
    codesign --verify --strict "$out/bin/tell"
    for code in "$app" "$out/bin/tell"; do
      details=$(codesign -dvv "$code" 2>&1)
      printf '%s\n' "$details" | grep -qxF "Authority=$identity" || {
        echo "$code is not signed by $identity" >&2
        exit 1
      }
      printf '%s\n' "$details" | grep -q '^CodeDirectory .*(runtime)' || {
        echo "$code lacks the hardened runtime" >&2
        exit 1
      }
    done
    xcrun stapler validate "$app"
    assessment=$(spctl --assess --type execute -vv "$app" 2>&1) || {
      printf '%s\n' "$assessment" >&2
      exit 1
    }
    printf '%s\n' "$assessment"
    case "$assessment" in
      *"source=Notarized Developer ID"*) ;;
      *) echo "Gatekeeper does not report Tell.app as notarized" >&2; exit 1 ;;
    esac
    codesign --verify --strict --check-notarization -R=notarized "$out/bin/tell"
  fi
done

case "$(go env GOHOSTARCH)" in
  amd64) arch=x64 ;;
  arm64) arch=arm64 ;;
  *) echo "Host smoke check requires x64 or arm64" >&2; exit 1 ;;
esac
tell="$check_dir/macos-$arch/bin/tell"
actual="$("$tell" --version)"
short_commit="$(printf '%.7s' "$BUILD_COMMIT")"
expected="tell ${VERSION#v} ($short_commit, built $BUILD_TIME)"
test "$actual" = "$expected" || {
  printf 'Expected: %s\nActual: %s\n' "$expected" "$actual" >&2
  exit 1
}
test "$("$tell" version)" = "$expected"
printf '%s\n' "$actual"
