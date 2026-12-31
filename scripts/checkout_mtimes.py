#!/usr/bin/env python3
"""Make checkout mtimes deterministic so Go can reuse cached test inputs."""

import os
import subprocess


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
        seconds = int(meta.split()[1][:7], 16)
        target = os.path.join(root, os.fsdecode(path))
        os.utime(target, (seconds, seconds), follow_symlinks=False)
        count += 1
    for directory, _, _ in os.walk(root, topdown=False):
        os.utime(directory, (0, 0), follow_symlinks=False)
    print(f"stamped {count} tracked files and all directories")


if __name__ == "__main__":
    main()
