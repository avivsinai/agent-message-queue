#!/usr/bin/env bash
set -euo pipefail

_binary_path="${1:?usage: ./scripts/package-login-item-app.sh /path/to/amq target-os target-arch}"
target_os="${2:?usage: ./scripts/package-login-item-app.sh /path/to/amq target-os target-arch}"
target_arch="${3:?usage: ./scripts/package-login-item-app.sh /path/to/amq target-os target-arch}"

# One post-build invocation creates the universal app shared by both macOS
# archives. Other targets and operating systems keep their existing artifacts.
if [[ "$target_os" != "darwin" || "$target_arch" != "arm64" ]]; then
  exit 0
fi
if [[ "$(uname -s)" != "Darwin" ]]; then
  exit 0
fi

# GoReleaser runs hooks from the project root. The script may itself live in
# RUNNER_TEMP when an older tag is rebuilt with a newer packaging config.
root="$(pwd)"
app="$root/packaging/darwin/AMQ.app"
work_dir="$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/amq-login-item.XXXXXX")"
trap 'rm -rf "$work_dir"' EXIT
rm -rf "$app"
mkdir -p "$app/Contents/MacOS"

# The helper is self-contained so rebuilding an older tag needs no helper
# source in that tag's checkout.
printf 'module amq.loginitem\n\ngo 1.22\n' >"$work_dir/go.mod"
printf 'package main\n\nfunc main() {}\n' >"$work_dir/main.go"
for arch in amd64 arm64; do
  (
    cd "$work_dir"
    GOOS=darwin GOARCH="$arch" CGO_ENABLED=0 \
      go build -trimpath -ldflags='-s -w' \
      -o "$work_dir/amq-login-item-$arch" .
  )
done
lipo -create \
  "$work_dir/amq-login-item-amd64" \
  "$work_dir/amq-login-item-arm64" \
  -output "$app/Contents/MacOS/amq-login-item"
chmod 755 "$app/Contents/MacOS/amq-login-item"

cat >"$app/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleDevelopmentRegion</key>
	<string>en</string>
	<key>CFBundleDisplayName</key>
	<string>AMQ</string>
	<key>CFBundleExecutable</key>
	<string>amq-login-item</string>
	<key>CFBundleIdentifier</key>
	<string>io.github.avivsinai.amq.app</string>
	<key>CFBundleName</key>
	<string>AMQ</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>CFBundleShortVersionString</key>
	<string>1</string>
	<key>CFBundleVersion</key>
	<string>1</string>
	<key>LSUIElement</key>
	<true/>
</dict>
</plist>
PLIST
printf 'APPL????' >"$app/Contents/PkgInfo"

sign_script="${AMQ_CODESIGN_SCRIPT:-$root/scripts/codesign-macos.sh}"
"$sign_script" "$app" io.github.avivsinai.amq.app darwin
