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


# Verbatim PR bodies fetched live with
# `gh api repos/avivsinai/agent-message-queue/pulls/N --jq .body`
# on 2026-12-01 (bead g3x4); each opens with the conventional header
# paragraph that release-please promotes to a second changelog row.
_OBSERVED_BODIES = {
    "1768":
        "fix(launch): name the missing-seat remedy for Ghostty inspect_unknown\n\n## User-visible change\n\nWhen the Ghostty bound window is present with a strict, unique subset of its declared seats live, amq launch exit 6 keeps reason inspect_unknown and an optional remedy JSON field names the missing seats and window plus the paste-ready command: cd PROJECT && amq launch --session SESSION --launcher ghostty. The human refusal prints the reason, a newline, then the same remedy.\n\nEmpty or duplicate live inventory, an ambiguous or foreign binding, a nonce mismatch, unreadable inventory and a missing window keep the generic refusal with no remedy. No mutation. This is a refusal-only change; no live run is needed.\n\n## Verification\n\n- amit6 peer GO: happy path, nonce/failed inventory, empty/duplicate live inventory, persisted duplicate handle/id tests green; full ./internal/launch PASS 90.376s.\n- codex source gate GO on tree 038eee912278dc156a17128421453d64a444038f; clean archive focused suite green including all earlier ambiguity rows.\n\nBead: agent-message-queue-o7g5\n\n",
    "1769":
        "feat(cli): announce the removal of the integration commands and the bridge courier\n\n## User-visible change\n\nOne-release warnings (claude option-A ruling): warn now, remove next release.\n- integration symphony init/emit and kanban bridge print one stderr warning per invocation at command entry, best-effort, including --help; doctor rows for kanban/symphony now report removal instead of promoting.\n- amq-bridge warns on the top-level HTTPS rendezvous loop (use the v3 peer exchange: peer, sync, apply-file), on enqueue only when it falls back to the HTTPS spool for an unpinned destination, and on ring. sync, up, peer, apply-file and pinned enqueue stay silent.\n- ADR sentences (adr-bridge-protocol.md, adr-two-host-fleets.md) name the loop, fallback and ring; v3 peer exchange and the manual apply-file recovery path stay. One-line removal notes in docs/cli.md, skills/amq-cli/references/integrations.md and COOP.md.\n\nTests: cli warning table with real stdout/exit assertions plus a closed-stderr --check --json regression; bridge table (ring help via real runBridge routing, no-adapter usage error, unpinned enqueue with real stdin + spool equality, rendezvous exit 2 + interval diagnostic via real runBridge entry). make check and both suites green.\n\nGates: codex CLI GO (900dbd34); agy ADR contract-doc GO.\n\nBead: agent-message-queue-32u3.1\n\n",
    "1770":
        "fix(board): an ended seat shows Off, not Stalled\n\n## User-visible change\n\nA worker whose process ended now stays Off even when eligible unread arrived after its last activity. The Floor no longer raises seat_stalled for that ended seat.\n\nThe station rule changes only the case with no live wake, no recent evidence and no recent start inside the LivenessWindow. Live-wake seats keep Stalled; Off seats holding old in-progress work keep in_progress_not_worked. No new threshold, field or config key.\n\n## Verification\n\n- Regression reconstructs the observed ordering and was red on the pristine base; no seat_stalled is emitted for the ended seat.\n- Positive control with a live wake remains Stalled.\n- internal/board/... and cmd/amq-board tests, archtest, make check, Windows/Linux builds and Windows vet pass.\n- agy board model gate GO on exact head; peer amit2 requested direct exact-head GO.\n\nBead: agent-message-queue-x36b.27\n\n",
}


def _observed_body(name: str) -> str:
    """The verbatim PR body of the named PR (see _OBSERVED_BODIES comment)."""
    return _OBSERVED_BODIES[name]


def test_bodies_that_doubled_changelog_rows_fail() -> None:
    for name in ("1768", "1769", "1770"):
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
    for body in (
        "@pr-body.md\n",
        "@./pr-body.md\n",
        "@notes/plan.md\n",
        "@~/pr-body.md\n",
        "@docs/pr+body.md\n",
    ):
        errors = check_pr_title.validate_body(body)
        assert errors, body
        assert "file reference" in errors[0], (body, errors)


def test_prose_handles_are_not_file_references() -> None:
    for body in ("@maintainer\n", "@v1\n", "@maintainer.\n"):
        assert check_pr_title.validate_body(body) == [], body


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
    test_prose_handles_are_not_file_references()
    test_bare_home_directory_fails()
    test_home_path_words_are_not_home_paths()
    test_file_reference_body_fails()
    test_home_path_in_body_fails_and_names_the_line()
    test_relative_and_tilde_paths_pass()
    test_fenced_code_block_header_is_not_checked()
    test_fenced_code_block_home_path_is_checked()
    print("PR title tests ok")
