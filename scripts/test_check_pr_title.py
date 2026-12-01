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
    """The actual PR bodies (gh api) whose squash commits doubled 0.188.0 rows.

    Each body opens with a paragraph that restates the conventional header —
    exactly the paragraph release-please promotes to a second changelog row.
    """
    return {
        "pr1768": (
            "fix(launch): name the missing-seat remedy for Ghostty "
            "inspect_unknown\n\n"
            "## User-visible change\n\n"
            "amq launch exit 6 keeps reason inspect_unknown and names the "
            "missing seats.\n"
        ),
        "pr1769": (
            "feat(cli): announce the removal of the integration commands and\n"
            "the bridge courier\n\n"
            "One-release warnings: warn now, remove next release.\n"
        ),
        "pr1770": (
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
    # The gate sees the PR body, which never contains the squash title line;
    # a body that opens with prose and carries the bead line passes.
    assert check_pr_title.validate_body(
        "## User-visible change\n\nA seat whose doorbell turns end without a "
        "drain is rung again once the provider answers.\n\nBead: sd9k\n"
    ) == []


def test_two_entry_override_bodies_pass() -> None:
    for markers in (
        "BEGIN_COMMIT_OVERRIDE\n{}\nEND_COMMIT_OVERRIDE",
        "<!--BEGIN_COMMIT_OVERRIDE-->\n{}\n<!--END_COMMIT_OVERRIDE-->",
    ):
        body = markers.format("feat(board)!: one\n\nfeat(board)!: two")
        assert check_pr_title.validate_body(body) == [], body


def test_paragraphs_outside_an_override_are_discarded_by_the_release_tool() -> None:
    assert check_pr_title.validate_body(
        "fix(x): restated title\n\n"
        "BEGIN_COMMIT_OVERRIDE\n"
        "feat(y)!: the real entry\n"
        "END_COMMIT_OVERRIDE\n"
    ) == []


def test_prose_at_mention_is_not_a_file_reference() -> None:
    assert check_pr_title.validate_body("@maintainer reviewed the migration.\n") == []


def test_home_directory_boundary_passes() -> None:
    # Superseded by test_bare_home_directory_fails: a bare home directory is
    # itself a user home path. Kept name-free; the pass case is that a path
    # under a different segment (e.g. /homebase) is not a user path.
    assert check_pr_title.validate_body("docs live in /homebase and /users/x\n") == []


def test_file_reference_body_fails() -> None:
    errors = check_pr_title.validate_body(
        "@/Users/aviv.s/workspace/agent-message-queue-wt-scratch/amit4/"
        "x36b26-headstart-pr.md\n"
    )
    assert errors
    # The observed body trips both rules: it is a file reference and it
    # carries a user home path. Either error alone must block the merge.
    assert any("file reference" in e for e in errors), errors
    assert any("home path" in e for e in errors), errors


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


def test_bare_filename_file_reference_fails() -> None:
    for body in ("@pr-body.md\n", "@./pr-body.md\n", "@notes/plan.md\n"):
        errors = check_pr_title.validate_body(body)
        assert errors, body
        assert "file reference" in errors[0], (body, errors)


def test_bare_home_directory_fails() -> None:
    errors = check_pr_title.validate_body("Read the notes at /home/example\n")
    assert errors
    assert "home path" in errors[0], errors
    assert "/home/example" in errors[0], errors


def test_home_path_words_are_not_home_paths() -> None:
    assert check_pr_title.validate_body(
        "visits /homebase and /users/x, lives in /home\n"
    ) == []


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
    test_bodies_that_doubled_changelog_rows_fail()
    test_override_body_and_bead_first_body_pass()
    test_two_entry_override_bodies_pass()
    test_paragraphs_outside_an_override_are_discarded_by_the_release_tool()
    test_prose_at_mention_is_not_a_file_reference()
    test_home_directory_boundary_passes()
    test_bare_filename_file_reference_fails()
    test_bare_home_directory_fails()
    test_home_path_words_are_not_home_paths()
    test_file_reference_body_fails()
    test_home_path_in_body_fails_and_names_the_line()
    test_relative_and_tilde_paths_pass()
    test_fenced_code_block_header_is_not_checked()
    test_fenced_code_block_home_path_is_checked()
    print("PR title tests ok")
