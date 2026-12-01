#!/usr/bin/env python3
"""Tests for the conventional PR-title gate."""

from __future__ import annotations

import importlib.util
import pathlib


SCRIPT = pathlib.Path(__file__).with_name("check_pr_title.py")
spec = importlib.util.spec_from_file_location("check_pr_title", SCRIPT)
if spec is None or spec.loader is None:
    raise RuntimeError(f"cannot load {SCRIPT}")
check_pr_title = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check_pr_title)


def _observed_body(name: str) -> str:
    """Reproduce the observed squash-commit shapes from bead g3x4."""
    return {
        "pr1768": (
            "fix(launch): name the missing-seat remedy for Ghostty "
            "inspect_unknown (#1768)\n\n"
            "fix(launch): name the missing-seat remedy for Ghostty "
            "inspect_unknown\n\n"
            "## User-visible change\n\n"
            "amq launch exit 6 keeps reason inspect_unknown.\n"
        ),
        "pr1769": (
            "feat(cli): announce the removal of the integration commands and "
            "the bridge courier (#1769)\n\n"
            "feat(cli): announce the removal of the integration commands and\n"
            "the bridge courier\n\n"
            "One-release warnings: warn now, remove next release.\n"
        ),
        "pr1770": (
            "fix(board): an ended seat shows Off, not Stalled (#1770)\n\n"
            "fix(board): an ended seat shows Off, not Stalled\n\n"
            "## User-visible change\n\n"
            "A worker whose process ended now stays Off.\n"
        ),
    }[name]


def test_bodies_that_doubled_changelog_rows_fail() -> None:
    for name in ("pr1768", "pr1769", "pr1770"):
        errors = check_pr_title.validate_body(_observed_body(name))
        assert errors, name
        assert "conventional-commit header" in errors[0], (name, errors)


def test_override_body_and_bead_first_body_pass() -> None:
    override_body = (
        "refactor(board): remove unused hand-correction surface (#1764)\n\n"
        "BEGIN_COMMIT_OVERRIDE\n"
        "feat(board)!: remove unused hand-correction commands and the no-op "
        "--refresh flag\n"
        "END_COMMIT_OVERRIDE\n"
    )
    assert check_pr_title.validate_body(override_body) == []
    assert check_pr_title.validate_body(
        "fix(wake): avoid false parked offer ordinals\n\nBead: sd9k\n"
    ) == []


def test_file_reference_body_fails() -> None:
    errors = check_pr_title.validate_body(
        "@/Users/aviv.s/workspace/agent-message-queue-wt-scratch/amit4/"
        "x36b26-headstart-pr.md\n"
    )
    assert errors
    assert "file reference" in errors[0], errors


def test_home_path_in_body_fails_and_names_the_line() -> None:
    body = "## Summary\n\nRead the notes at /Users/aviv.s/notes/plan.md today.\n"
    errors = check_pr_title.validate_body(body)
    assert errors
    assert "line 3" in errors[0], errors
    assert "/Users/aviv.s/" in errors[0], errors
    assert "home path" in errors[0], errors


def test_relative_and_tilde_paths_pass() -> None:
    assert check_pr_title.validate_body(
        "## Summary\n\nChanged internal/cli/launch.go and ~/.amq/ docs.\n"
    ) == []


def test_fenced_code_block_header_is_not_checked() -> None:
    body = (
        "## Summary\n\n"
        "```\n"
        "fix(board): this line sits inside a fence\n"
        "```\n"
    )
    assert check_pr_title.validate_body(body) == []


def test_fenced_code_block_home_path_is_checked() -> None:
    body = (
        "## Summary\n\n"
        "```\n"
        "see /Users/aviv.s/notes/plan.md\n"
        "```\n"
    )
    errors = check_pr_title.validate_body(body)
    assert errors
    assert "home path" in errors[0], errors


def test_valid_titles() -> None:
    titles = [
        "feat: add zero-input wake mode",
        "fix(wake): reject unsafe transport",
        "feat(api)!: remove legacy contract",
        "deps: bump golang.org/x/sys to 0.48.0",
        "chore(release): v0.42.0",
        "ci(release): migrate to release-please (#220)",
    ]
    for title in titles:
        assert check_pr_title.is_valid_title(title), title


def test_invalid_titles() -> None:
    titles = [
        "Add zero-input wake mode",
        "Feat: uppercase type",
        "feet: misspelled type",
        "fix(scope) missing colon",
        "fix: ",
        "fix: trailing space ",
        "fix(BadScope): uppercase scope",
    ]
    for title in titles:
        assert not check_pr_title.is_valid_title(title), title


if __name__ == "__main__":
    test_valid_titles()
    test_invalid_titles()
    print("PR title tests ok")
