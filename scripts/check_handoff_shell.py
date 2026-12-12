"""Check simple shell commands in the NUL-delimited handoff file list."""

from __future__ import annotations

import os
import re
import shlex
import sys
from pathlib import Path


def merged_json(words: list[str]) -> bool:
    start = 0
    for i, op in enumerate(words[:-1]):
        if op in (";", "&&", "||", "|", "&"):
            start = i + 1
        if op not in (">", ">>", "&>", "&>>"):
            continue
        if not op.startswith("&") and words[i + 2:i + 5] != ["2", ">&", "1"]:
            continue
        target = words[i + 1].strip("\"'")
        if target.endswith(".json") or "--json" in words[start:i]:
            return True
    return False


def findings(source: str):
    # Match direct expansions of arrays initialized empty. Arrays seeded with
    # arguments and guarded expansions such as ${a[@]+"${a[@]}"} are safe.
    empty = set()
    nounset = False
    for number, line in enumerate(source.splitlines(), 1):
        lexer = shlex.shlex(line, posix=False, punctuation_chars=">&;|")
        lexer.whitespace_split = True
        try:
            words = list(lexer)
        except ValueError:
            # An incomplete quoted command needs a shell parser.
            continue
        if not words:
            continue
        if words[0] == "set":
            for flag in words[1:]:
                if re.fullmatch(r"[-+][a-zA-Z]*u[a-zA-Z]*", flag):
                    nounset = flag.startswith("-")
                elif flag == "nounset":
                    nounset = "+o" not in words
        for word in words:
            init = re.fullmatch(r"([a-zA-Z_]\w*)=\(\)", word)
            if init:
                empty.add(init[1])
            use = re.fullmatch(r'"\$\{(\w+)\[@\]\}"', word)
            if nounset and use and use[1] in empty:
                yield number, f"Bash 3.2 nounset: guard the possibly empty array {use[1]} before expansion"
        if merged_json(words):
            yield number, "keep stderr separate from JSON output (remove 2>&1 or use > instead of &>)"


def main() -> int:
    failed = False
    for raw in sys.stdin.buffer.read().split(b"\0"):
        if not raw:
            continue
        path = Path(os.fsdecode(raw))
        if path.is_symlink():
            continue
        for number, message in findings(path.read_bytes().decode(errors="surrogateescape")):
            print(f"{path}:{number}: {message}", file=sys.stderr)
            failed = True
    return int(failed)


if __name__ == "__main__":
    sys.exit(main())
