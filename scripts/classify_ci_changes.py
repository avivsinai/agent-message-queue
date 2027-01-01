#!/usr/bin/env python3
"""Fail closed unless a pull request changes documentation or skills only."""

import argparse
import os
from pathlib import PurePosixPath
import subprocess
import sys


SKILL_PREFIXES = (
    "plugins/amq-cli/skills/",
    "skills/",
    ".claude/skills/",
    ".agents/skills/",
    ".grok/skills/",
)
CODE_SUFFIXES = {
    ".bash",
    ".cjs",
    ".fish",
    ".go",
    ".js",
    ".jsx",
    ".json",
    ".mjs",
    ".ps1",
    ".py",
    ".sh",
    ".ts",
    ".tsx",
    ".yaml",
    ".yml",
    ".zsh",
}


def requires_code(paths):
    """Return true for an empty, unsafe, or non-documentation change list."""
    if not paths:
        return True
    for path in paths:
        parsed = PurePosixPath(path)
        if parsed.is_absolute() or ".." in parsed.parts:
            return True
        if path.startswith(SKILL_PREFIXES):
            continue
        if path.endswith(".md"):
            continue
        if parsed.name == "Makefile" or parsed.suffix in CODE_SUFFIXES:
            return True
        if not path.startswith("docs/") or len(path) == len("docs/"):
            return True
    return False


def changed_paths(base_sha, head_sha):
    result = subprocess.run(
        ["git", "diff", "--raw", "-z", f"{base_sha}...{head_sha}"],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        check=False,
    )
    if result.returncode != 0:
        print("CI change classification failed; running code jobs", file=sys.stderr)
        return None
    entries = result.stdout.decode("utf-8", errors="surrogateescape").split("\0")
    paths = []
    index = 0
    try:
        while index < len(entries):
            header = entries[index]
            index += 1
            if not header:
                continue
            fields = header.split(" ")
            if len(fields) != 5 or not fields[0].startswith(":") or not fields[4]:
                return None
            old_mode = int(fields[0][1:], 8)
            new_mode = int(fields[1], 8)
            if old_mode & 0o111 or new_mode & 0o111:
                print("Executable file mode changed; running code jobs", file=sys.stderr)
                return None
            path_count = 2 if fields[4][0] in "RC" else 1
            if index + path_count > len(entries):
                return None
            paths.extend(entries[index : index + path_count])
            index += path_count
    except ValueError:
        return None
    return [path for path in paths if path]


def classify(args):
    if args.event_name == "push" or args.pr_title.startswith("chore(release): v"):
        return True
    if args.event_name != "pull_request" or not args.base_sha or not args.head_sha:
        return True
    paths = changed_paths(args.base_sha, args.head_sha)
    if paths is None:
        return True
    return requires_code(paths)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--event-name", required=True)
    parser.add_argument("--pr-title", default="")
    parser.add_argument("--base-sha", default="")
    parser.add_argument("--head-sha", default="")
    args = parser.parse_args()
    value = "true" if classify(args) else "false"
    print(f"code={value}")
    output = os.environ.get("GITHUB_OUTPUT")
    if output:
        with open(output, "a", encoding="utf-8") as stream:
            stream.write(f"code={value}\n")


if __name__ == "__main__":
    main()
