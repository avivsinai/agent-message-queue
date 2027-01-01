#!/usr/bin/env bash
set -euo pipefail

binary_path="${1:?usage: ./scripts/codesign-macos.sh /path/to/binary identifier [target-os]}"
identifier="${2:?usage: ./scripts/codesign-macos.sh /path/to/binary identifier [target-os]}"
target_os="${3:-darwin}"

if [[ "$target_os" != "darwin" ]]; then
  exit 0
fi

if [[ "$binary_path" == *.app ]]; then
  if [[ ! -d "$binary_path" ]]; then
    echo "error: app bundle not found: $binary_path" >&2
    exit 1
  fi
elif [[ ! -f "$binary_path" ]]; then
  echo "error: binary not found: $binary_path" >&2
  exit 1
fi

if [[ "$(uname -s)" != "Darwin" ]]; then
  exit 0
fi

write_apple_events_entitlements() {
  cat >"$1" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>com.apple.security.automation.apple-events</key>
	<true/>
</dict>
</plist>
PLIST
}

# Release builds: sign with the Developer ID that release.yml imports, then
# notarize.
#
# macOS keys a privacy grant such as Automation of Ghostty (and a Keychain
# partition) to the code identity. For ad-hoc code that identity is the cdhash,
# which changes on every build, so each upgrade asks the user again. For
# Developer ID code it is anchored to our team, so one grant survives upgrades.
# Keep the default designated requirement: it anchors to the Apple-issued
# certificate of our team, not only to the identifier.
if [[ -n "${AMQ_MACOS_TEAM_ID:-}" ]]; then
  : "${AMQ_MACOS_KEYCHAIN:?AMQ_MACOS_KEYCHAIN must be set with AMQ_MACOS_TEAM_ID}"
  : "${AMQ_MACOS_SIGN_IDENTITY:?AMQ_MACOS_SIGN_IDENTITY must be set with AMQ_MACOS_TEAM_ID}"
  : "${AMQ_NOTARY_KEY_PATH:?AMQ_NOTARY_KEY_PATH must be set with AMQ_MACOS_TEAM_ID}"
  : "${AMQ_NOTARY_KEY_ID:?AMQ_NOTARY_KEY_ID must be set with AMQ_MACOS_TEAM_ID}"
  : "${AMQ_NOTARY_ISSUER_ID:?AMQ_NOTARY_ISSUER_ID must be set with AMQ_MACOS_TEAM_ID}"

  if [[ ! -e "$AMQ_MACOS_KEYCHAIN" ]]; then
    echo "error: keychain not found: $AMQ_MACOS_KEYCHAIN" >&2
    exit 1
  fi

  work_dir="$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/amq-notary.XXXXXX")"
  codesign_lock=""
  trap 'if [[ -n "$codesign_lock" ]]; then rmdir "$codesign_lock" 2>/dev/null || true; fi; rm -rf "$work_dir"' EXIT

  # Notarization requires the hardened runtime, and the hardened runtime
  # refuses Apple Events unless this entitlement is present. AMQ sends them
  # through osascript (Ghostty launch and wake adapters). Under launchd the
  # supervisor binary itself is the responsible process that TCC checks, so
  # every AMQ binary carries the entitlement, not only the one that runs
  # osascript.
  write_apple_events_entitlements "$work_dir/entitlements.plist"

  # Serialize keychain access and Apple timestamp requests across parallel
  # GoReleaser post-build hooks while letting notarytool submit --wait run
  # concurrently.
  lock_path="${AMQ_MACOS_KEYCHAIN}.lock"
  lock_waited=0
  while ! mkdir "$lock_path" 2>/dev/null; do
    lock_waited=$((lock_waited + 1))
    if (( lock_waited >= 1200 )); then
      echo "error: timed out waiting for codesign lock: $lock_path" >&2
      exit 1
    fi
    sleep 0.1
  done
  codesign_lock="$lock_path"
  codesign \
    --force \
    --options runtime \
    --timestamp \
    --entitlements "$work_dir/entitlements.plist" \
    --keychain "$AMQ_MACOS_KEYCHAIN" \
    --sign "$AMQ_MACOS_SIGN_IDENTITY" \
    --identifier "$identifier" \
    "$binary_path"
  rmdir "$codesign_lock"
  codesign_lock=""

  team_id="$(codesign -dv "$binary_path" 2>&1 | sed -n 's/^TeamIdentifier=//p')"
  if [[ "$team_id" != "$AMQ_MACOS_TEAM_ID" ]]; then
    echo "error: $binary_path has TeamIdentifier '$team_id', expected '$AMQ_MACOS_TEAM_ID'" >&2
    exit 1
  fi

  # notarytool takes a zip. A bare Mach-O cannot be stapled, so Gatekeeper
  # checks its ticket online. An app can carry the stapled ticket.
  ditto -c -k --keepParent "$binary_path" "$work_dir/binary.zip"
  submit_rc=0
  xcrun notarytool submit "$work_dir/binary.zip" \
    --key "$AMQ_NOTARY_KEY_PATH" \
    --key-id "$AMQ_NOTARY_KEY_ID" \
    --issuer "$AMQ_NOTARY_ISSUER_ID" \
    --wait \
    --timeout 20m \
    --output-format json >"$work_dir/result.json" || submit_rc=$?

  status="$(plutil -extract status raw -o - "$work_dir/result.json" 2>/dev/null || echo "unknown (notarytool exit $submit_rc)")"
  if [[ "$status" != "Accepted" ]]; then
    submission_id="$(plutil -extract id raw -o - "$work_dir/result.json" 2>/dev/null || true)"
    echo "error: notarization of $binary_path ended with status '$status' (submission $submission_id)" >&2
    if [[ -n "$submission_id" ]]; then
      xcrun notarytool log "$submission_id" \
        --key "$AMQ_NOTARY_KEY_PATH" \
        --key-id "$AMQ_NOTARY_KEY_ID" \
        --issuer "$AMQ_NOTARY_ISSUER_ID" >&2 || true
    fi
    exit 1
  fi
  if [[ "$binary_path" == *.app ]]; then
    xcrun stapler staple "$binary_path"
  fi
  exit 0
fi

# Local, fork and snapshot builds, and releases without the signing secrets:
# sign ad-hoc with the stable identifier. Exercise the same hardened-runtime
# and Apple Events contract on the helper app as the release signature.
if [[ "$binary_path" == *.app ]]; then
  work_dir="$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/amq-app-sign.XXXXXX")"
  trap 'rm -rf "$work_dir"' EXIT
  write_apple_events_entitlements "$work_dir/entitlements.plist"
  codesign --force --options runtime \
    --entitlements "$work_dir/entitlements.plist" \
    --sign - --identifier "$identifier" "$binary_path"
else
  codesign --force --sign - --identifier "$identifier" "$binary_path"
fi
