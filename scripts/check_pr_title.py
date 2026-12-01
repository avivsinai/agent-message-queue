#!/usr/bin/env python3
"""Require project-approved Conventional Commit syntax in PR titles."""

from __future__ import annotations

import os
import re
import sys


ALLOWED_TYPES = (
    "build",
    "chore",
    "ci",
    "deps",
    "docs",
    "feat",
    "fix",
    "perf",
    "refactor",
    "revert",
    "style",
    "test",
)
TYPE_PATTERN = "|".join(ALLOWED_TYPES)
TITLE_PATTERN = re.compile(
    rf"(?:{TYPE_PATTERN})(?:\([a-z0-9][a-z0-9._/-]*\))?!?: \S(?:.*\S)?"
)

# The release tool (release-please splitMessages) turns every paragraph of a
# squash-merge message that starts with a conventional-commit header into its
# own changelog row, so such a paragraph in a PR body duplicates the row the
# PR title already produces.
BODY_HEADER_PATTERN = re.compile(
    rf"(?:{TYPE_PATTERN})(?:\([a-zA-Z0-9._/-]*\))?!?: \S"
)
OVERRIDE_BEGIN_MARKER = "BEGIN_COMMIT_OVERRIDE"
OVERRIDE_END_MARKER = "END_COMMIT_OVERRIDE"
FENCE_PATTERN = re.compile(r"^(```|~~~)")
HOME_PATH_PATTERN = re.compile(r"/(?:Users|home)/[A-Za-z0-9._-]+/")


def is_valid_title(title: str) -> bool:
    return TITLE_PATTERN.fullmatch(title) is not None


def _stripped_blocks(body: str) -> list[tuple[str, int]]:
    """Split the body into (text, line_number) blocks of non-blank lines.

    Mirrors the release tool's split: a blank line followed by a paragraph
    that starts with a conventional header makes that paragraph its own
    changelog row. The body's first paragraph counts as following a blank
    line. Fenced code blocks are kept out of the returned text.
    """
    blocks: list[tuple[str, int]] = []
    current: list[str] = []
    start = 1
    in_fence = False
    fence_marker = ""
    for number, line in enumerate(body.splitlines(), start=1):
        fence = FENCE_PATTERN.match(line.strip())
        if fence:
            if not in_fence:
                in_fence = True
                fence_marker = fence.group(1)
            elif fence.group(1).startswith(fence_marker[0]):
                in_fence = False
            if current:
                blocks.append(("\n".join(current), start))
                current = []
            continue
        if in_fence:
            continue
        if not line.strip():
            if current:
                blocks.append(("\n".join(current), start))
                current = []
            continue
        if not current:
            start = number
        current.append(line)
    if current:
        blocks.append(("\n".join(current), start))
    return blocks


def _override_spans(body: str) -> list[tuple[int, int]]:
    """Line-number spans (inclusive begin, exclusive end) of override blocks."""
    spans: list[tuple[int, int]] = []
    begin = 0
    for number, line in enumerate(body.splitlines(), start=1):
        stripped = line.strip()
        if stripped == OVERRIDE_BEGIN_MARKER or stripped == f"<!-- {OVERRIDE_BEGIN_MARKER} -->":
            begin = number
        elif stripped == OVERRIDE_END_MARKER or stripped == f"<!-- {OVERRIDE_END_MARKER} -->":
            spans.append((begin, number + 1))
    return spans


def _in_override(spans: list[tuple[int, int]], line: int) -> bool:
    return any(begin <= line < end for begin, end in spans)


def validate_body(body: str) -> list[str]:
    """Reject PR bodies that duplicate changelog rows or leak user paths."""
    errors: list[str] = []
    lines = body.splitlines()
    override_spans = _override_spans(body)

    for text, start in _stripped_blocks(body):
        if _in_override(override_spans, start):
            continue
        header = text.splitlines()[0]
        if BODY_HEADER_PATTERN.match(header):
            errors.append(
                f"line {start}: a PR-body paragraph starts with a "
                f"conventional-commit header ({header!r}); the release tool "
                "makes each such paragraph its own changelog row and the row "
                "would duplicate the PR title. Start the paragraph with prose "
                'such as "## User-visible change".'
            )

    non_empty = [i for i, line in enumerate(lines) if line.strip()]
    if len(non_empty) == 1 and lines[non_empty[0]].startswith("@"):
        errors.append(
            f"line {non_empty[0] + 1}: the PR body is a file reference, not "
            "text; pass it with --body-file"
        )

    for number, line in enumerate(lines, start=1):
        match = HOME_PATH_PATTERN.search(line)
        if match:
            errors.append(
                f"line {number}: the PR body contains a user home path "
                f"({match.group(0)}); use repository-relative paths"
            )
    return errors


def main(argv: list[str]) -> int:
    if len(argv) != 1:
        print("usage: check_pr_title.py 'type(scope): description'", file=sys.stderr)
        return 2

    title = argv[0]
    if is_valid_title(title):
        print(f"PR title is conventional: {title}")
    else:
        allowed = ", ".join(ALLOWED_TYPES)
        print(
            "error: PR title must be 'type(scope): description' "
            f"with a lowercase type ({allowed}); got {title!r}",
            file=sys.stderr,
        )
        return 1

    body = os.environ.get("PR_BODY", "")
    errors = validate_body(body)
    if errors:
        for error in errors:
            print(f"error: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
