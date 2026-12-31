#!/usr/bin/env python3
"""Make checkout mtimes deterministic so Go can reuse cached test inputs."""

import os
import subprocess


# Some checked-in fixtures have logical timestamps in 2026 and readers filter
# by mtime. Keep normalized times just after them rather than near the epoch.
_EPOCH = 1796083200  # 2026-12-01T00:00:00Z


def stamp(path: str, seconds: int) -> None:
    if os.utime in os.supports_follow_symlinks:
        os.utime(path, (seconds, seconds), follow_symlinks=False)
    elif not os.path.islink(path):
        os.utime(path, (seconds, seconds))


def main() -> None:
    root = subprocess.check_output(
        ["git", "rev-parse", "--show-toplevel"], text=True
    ).strip()
    entries = subprocess.check_output(["git", "ls-files", "-s", "-z"])
    count = 0
    for entry in entries.split(b"\0"):
        if not entry:
            continue
        meta, path = entry.split(b"\t", 1)
        # Equal blob content gets equal time; changed content gets a new time.
        seconds = _EPOCH + int(meta.split()[1][:7], 16) % 86400
        target = os.path.join(root, os.fsdecode(path))
        stamp(target, seconds)
        count += 1
    for directory, directories, _ in os.walk(root):
        if ".git" in directories:
            directories.remove(".git")
        stamp(directory, _EPOCH)
    print(f"stamped {count} tracked files and source directories")


if __name__ == "__main__":
    main()
