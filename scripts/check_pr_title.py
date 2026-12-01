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
# PR title already produces. When a BEGIN_COMMIT_OVERRIDE block is present,
# release-please replaces the whole message with the override content, so
# paragraphs outside the block never reach the changelog and only the
# override entries are checked.
BODY_HEADER_PATTERN = re.compile(
    rf"(?:{TYPE_PATTERN})(?:\([a-zA-Z0-9._/-]*\))?!?: \S"
)
OVERRIDE_BEGIN_MARKER = "BEGIN_COMMIT_OVERRIDE"
OVERRIDE_END_MARKER = "END_COMMIT_OVERRIDE"
# Same marker grammar as check_commit_overrides: a plain marker or an
# HTML-comment marker alone on its own line.
_MARKER_LINE_TEMPLATE = r"^[ \t]*(?:{marker}|<!--[ \t]*{marker}[ \t]*-->)[ \t]*$"
OVERRIDE_BEGIN_LINE = re.compile(_MARKER_LINE_TEMPLATE.format(marker=OVERRIDE_BEGIN_MARKER))
OVERRIDE_END_LINE = re.compile(_MARKER_LINE_TEMPLATE.format(marker=OVERRIDE_END_MARKER))
OVERRIDE_MARKERS = (OVERRIDE_BEGIN_MARKER, OVERRIDE_END_MARKER)
FENCE_PATTERN = re.compile(r"^(```|~~~)")
# A user home path: /Users/<name>/ or /home/<name>/, including a bare home
# directory at end of input (/home/example) — the directory itself is still a
# user path under the CLAUDE.md rule.
HOME_PATH_PATTERN = re.compile(r"/(?:Users|home)/[A-Za-z0-9._-]+(?:/|\b|$)")
# A whole-body file reference: an @ token naming a path. A path has a slash
# anywhere (any non-whitespace token: @~/x, @docs/pr+body.md, @./x, @/abs) or
# is a bare filename whose single segment ends in an extension (@pr-body.md).
# A prose @mention ("@maintainer reviewed …") carries whitespace, and a bare
# handle (@maintainer, @v1) has neither, so both pass.
FILE_REFERENCE_PATTERN = re.compile(r"^@(?:\./|/)?\S+$")
BARE_FILENAME_PATTERN = re.compile(r"[\w-]+\.[\w-]+$")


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


def _override_span_lines(body: str) -> tuple[int, int] | None:
    """Line numbers of the begin and end markers of the override block.

    Uses the same marker grammar as check_commit_overrides: each marker is a
    plain or HTML-comment marker alone on its own line. Returns None when the
    body has no well-formed override block.
    """
    begin = end = 0
    for number, line in enumerate(body.splitlines(), start=1):
        if OVERRIDE_BEGIN_LINE.match(line):
            begin = number
        elif OVERRIDE_END_LINE.match(line):
            end = number
    if begin and end and begin < end:
        return begin, end
    return None


def validate_body(body: str) -> list[str]:
    """Reject PR bodies that duplicate changelog rows or leak user paths."""
    errors: list[str] = []
    lines = body.splitlines()
    override_span = _override_span_lines(body)

    def in_override(line: int) -> bool:
        return override_span is not None and override_span[0] <= line <= override_span[1]

    for text, start in _stripped_blocks(body):
        if override_span is not None:
            # release-please replaces the whole message with the override
            # content; paragraphs outside the block are discarded.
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
    if len(non_empty) == 1:
        only = lines[non_empty[0]].strip()
        token = only[1:] if only.startswith("@") else None
        is_reference = only == "@" or (
            token is not None
            and FILE_REFERENCE_PATTERN.fullmatch(only) is not None
            and ("/" in token or BARE_FILENAME_PATTERN.search(token) is not None)
        )
        if is_reference:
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
