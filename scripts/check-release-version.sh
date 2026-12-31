#!/usr/bin/env bash
set -euo pipefail

raw_version="${1:?usage: ./scripts/check-release-version.sh [v]X.Y.Z}"
version="${raw_version#v}"

printf '%s' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+([-.][0-9A-Za-z.]+)?$' || {
  echo "error: version must be X.Y.Z or X.Y.Z-rc.1, got: $raw_version" >&2
  exit 1
}

python3 - "$version" <<'PY'
import json, pathlib, re, sys

version = sys.argv[1]
mismatches = []
manifest = pathlib.Path(".release-please-manifest.json")
actual = json.loads(manifest.read_text()).get(".")
if actual != version:
    mismatches.append((str(manifest), actual))

skills_root = pathlib.Path("plugins/amq-cli/skills")
if not skills_root.exists():
    skills_root = pathlib.Path("skills")
for path in sorted(skills_root.glob("*/SKILL.md")):
    text = path.read_text()
    match = re.match(r"(?s)^---\n(.*?)\n---\n", text)
    if not match:
        mismatches.append((str(path), "<missing frontmatter>"))
        continue
    frontmatter = match.group(1)
    version_match = re.search(
        r"(?m)^version:\s*([0-9A-Za-z.+-]+)"
        r"(?:\s+#\s*x-release-please-version)?\s*$",
        frontmatter,
    )
    if not version_match:
        mismatches.append((str(path), "<missing version>"))
        continue
    actual = version_match.group(1)
    if actual != version:
        mismatches.append((str(path), actual))

for path in [
    ".claude-plugin/plugin.json",
    ".codex-plugin/plugin.json",
    "plugins/amq-cli/.claude-plugin/plugin.json",
    "plugins/amq-board/.claude-plugin/plugin.json",
]:
    pp = pathlib.Path(path)
    if not pp.exists():
        continue
    actual = json.loads(pp.read_text()).get("version")
    if actual != version:
        mismatches.append((path, actual))

mp = pathlib.Path(".claude-plugin/marketplace.json")
if mp.exists():
    data = json.loads(mp.read_text())
    if data.get("metadata", {}).get("version") != version:
        mismatches.append((f"{mp}#metadata.version", data.get("metadata", {}).get("version")))
    for plugin in data.get("plugins", []):
        if plugin.get("version") != version:
            mismatches.append((f"{mp}#plugins[{plugin.get('name')}].version", plugin.get("version")))

if mismatches:
    print(f"release metadata version mismatch for {version}:")
    for path, actual in mismatches:
        print(f"  - {path}: {actual!r}")
    raise SystemExit(1)

PY

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
python3 "${script_dir}/release_changelog_section.py" "$version" >/dev/null
echo "release metadata matches $version"
