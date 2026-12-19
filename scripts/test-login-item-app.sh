#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
if [[ "$(uname -s)" != "Darwin" ]]; then
  echo 'login item app test requires macOS' >&2
  exit 1
fi

scratch="$(mktemp -d "${TMPDIR:-/tmp}/amq-login-item-test.XXXXXX")"
app="$root/packaging/darwin/AMQ.app"
trap 'rm -rf "$scratch" "$app"' EXIT
: >"$scratch/amq"

"$root/scripts/package-login-item-app.sh" "$scratch/amq" darwin arm64

codesign --verify --strict --deep "$app"
identifier="$(plutil -extract CFBundleIdentifier raw -o - "$app/Contents/Info.plist")"
test "$identifier" = io.github.avivsinai.amq.app
executable="$(plutil -extract CFBundleExecutable raw -o - "$app/Contents/Info.plist")"
test "$executable" = amq-login-item
display_name="$(plutil -extract CFBundleDisplayName raw -o - "$app/Contents/Info.plist")"
test "$display_name" = AMQ
details="$(codesign -dv "$app" 2>&1)"
grep -q '^Identifier=io.github.avivsinai.amq.app$' <<<"$details"
entitlements="$(codesign -d --entitlements - "$app")"
grep -q 'com.apple.security.automation.apple-events' <<<"$entitlements"
architectures="$(lipo -info "$app/Contents/MacOS/amq-login-item")"
[[ "$architectures" == *x86_64* ]]
[[ "$architectures" == *arm64* ]]

rm -rf "$app"
"$root/scripts/package-login-item-app.sh" "$scratch/amq" linux arm64
test ! -e "$app"
"$root/scripts/package-login-item-app.sh" "$scratch/amq" darwin amd64
test ! -e "$app"

echo 'login item app test ok'
