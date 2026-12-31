#!/usr/bin/env bash
# Build a deterministic skills-only ZIP of plugins/amq-cli for OpenAI plugin upload.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PLUGIN_DIR="$ROOT/plugins/amq-cli"
OUT="${1:-$ROOT/dist/amq-cli-plugin.zip}"

mkdir -p "$(dirname "$OUT")"
rm -f "$OUT"

python3 - "$PLUGIN_DIR" "$OUT" <<'PY'
import pathlib, sys, zipfile

src = pathlib.Path(sys.argv[1]).resolve()
out = pathlib.Path(sys.argv[2]).resolve()

with zipfile.ZipFile(out, "w", compression=zipfile.ZIP_DEFLATED) as zf:
    for path in sorted(src.rglob("*")):
        if path.is_dir():
            continue
        if path.name in {".DS_Store", "Thumbs.db", "desktop.ini"}:
            continue
        rel = pathlib.Path("amq-cli") / path.relative_to(src)
        info = zipfile.ZipInfo(rel.as_posix(), date_time=(2026, 1, 1, 0, 0, 0))
        info.compress_type = zipfile.ZIP_DEFLATED
        info.external_attr = 0o644 << 16
        zf.writestr(info, path.read_bytes())

print(f"wrote {out}")
PY
