#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
if [[ "$(uname -s)" != "Darwin" ]]; then
  echo 'login item app test requires macOS' >&2
  exit 1
fi

scratch="$(mktemp -d "${TMPDIR:-/tmp}/amq-login-item-test.XXXXXX")"
project="$scratch/project"
app="$project/packaging/darwin/AMQ.app"
script_copy="$scratch/package-login-item-app.sh"
trap 'rm -rf "$scratch"' EXIT
mkdir -p "$project"
cp "$root/scripts/package-login-item-app.sh" "$script_copy"
chmod 755 "$script_copy"
: >"$scratch/amq"

# Simulate an old tag rebuilt with a script copied from the newer workflow
# ref. Neither the script nor the stub source comes from the checkout.
(
  cd "$project"
  AMQ_CODESIGN_SCRIPT="$root/scripts/codesign-macos.sh" \
    "$script_copy" "$scratch/amq" darwin arm64
)
test ! -e "$project/cmd/amq-login-item"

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
(
  cd "$project"
  AMQ_CODESIGN_SCRIPT="$root/scripts/codesign-macos.sh" \
    "$script_copy" "$scratch/amq" linux arm64
  AMQ_CODESIGN_SCRIPT="$root/scripts/codesign-macos.sh" \
    "$script_copy" "$scratch/amq" darwin amd64
)
test ! -e "$app"

echo 'login item app test ok'
