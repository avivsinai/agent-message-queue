#!/usr/bin/env python3
"""Validate AMQ plugin bundles and the repo-root marketplace without an account."""

from __future__ import annotations

import json
import pathlib
import re
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent
NAME_RE = re.compile(r"^[a-z0-9][a-z0-9-]{0,62}[a-z0-9]$|^[a-z0-9]$")
JUNK_FILES = {".DS_Store", "Thumbs.db", "desktop.ini"}


def fail(msg: str) -> None:
    print(f"check-plugins: {msg}", file=sys.stderr)
    raise SystemExit(1)


def check_plugin_dir(plugin_dir: pathlib.Path, *, require_skills: bool) -> None:
    manifest_path = plugin_dir / ".claude-plugin" / "plugin.json"
    if not manifest_path.is_file():
        fail(f"missing {manifest_path.relative_to(ROOT)}")
    manifest = json.loads(manifest_path.read_text(encoding="utf-8"))

    name = manifest.get("name", "")
    if not isinstance(name, str) or not NAME_RE.fullmatch(name):
        fail(f"{manifest_path.relative_to(ROOT)}: invalid plugin name {name!r}")
    for key in ("version", "description", "license"):
        if not isinstance(manifest.get(key), str) or not manifest[key].strip():
            fail(f"{manifest_path.relative_to(ROOT)}: missing non-empty {key}")

    icon = plugin_dir / "assets" / "icon.png"
    if not icon.is_file():
        fail(f"{plugin_dir.relative_to(ROOT)}: missing assets/icon.png")
    if icon.stat().st_size > 5 * 1024 * 1024:
        fail(f"{icon.relative_to(ROOT)}: icon exceeds 5 MiB")

    if (plugin_dir / "CLAUDE.md").exists():
        fail(f"{plugin_dir.relative_to(ROOT)}: CLAUDE.md must not exist at plugin root")

    files = []
    for p in plugin_dir.rglob("*"):
        if p.is_symlink():
            fail(f"{p.relative_to(ROOT)}: symlinks are not allowed inside a plugin folder")
        if p.name in JUNK_FILES:
            fail(f"{p.relative_to(ROOT)}: OS junk file not allowed")
        if p.is_file():
            files.append(p)
    if len(files) > 512:
        fail(f"{plugin_dir.relative_to(ROOT)}: {len(files)} files exceeds 512-file directory limit")

    if require_skills:
        readme = plugin_dir / "README.md"
        if not readme.is_file() or len(readme.read_text(encoding="utf-8").split()) < 40:
            fail(f"{readme.relative_to(ROOT)}: README.md missing or fewer than 40 words")
        if not (plugin_dir / "LICENSE").is_file():
            fail(f"{plugin_dir.relative_to(ROOT)}: missing LICENSE")
        skills = sorted((plugin_dir / "skills").glob("*/SKILL.md"))
        if not skills:
            fail(f"{plugin_dir.relative_to(ROOT)}: no skills/*/SKILL.md found")


def main() -> None:
    check_plugin_dir(ROOT / "plugins" / "amq-cli", require_skills=True)
    check_plugin_dir(ROOT / "plugins" / "amq-board", require_skills=False)

    mp_path = ROOT / ".claude-plugin" / "marketplace.json"
    if not mp_path.is_file():
        fail("missing .claude-plugin/marketplace.json")
    mp = json.loads(mp_path.read_text(encoding="utf-8"))
    plugins = mp.get("plugins")
    if not isinstance(plugins, list) or not plugins:
        fail(".claude-plugin/marketplace.json: plugins must be a non-empty list")
    names = set()
    for entry in plugins:
        src = entry.get("source", "")
        if not isinstance(src, str) or not (ROOT / src).is_dir():
            fail(f".claude-plugin/marketplace.json: missing source directory {src!r}")
        names.add(entry.get("name"))
    for required in ("amq-cli", "amq-board"):
        if required not in names:
            fail(f".claude-plugin/marketplace.json: missing plugin {required!r}")

    print("✓ Plugin bundles and marketplace manifest valid")


if __name__ == "__main__":
    main()
