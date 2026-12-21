#!/usr/bin/env python3
"""Synthetic tests for public-source checks; no repository or push needed."""

from __future__ import annotations

import importlib.util
import pathlib


SCRIPT = pathlib.Path(__file__).with_name("check_public_source.py")
spec = importlib.util.spec_from_file_location("check_public_source", SCRIPT)
if spec is None or spec.loader is None:
    raise RuntimeError(f"cannot load {SCRIPT}")
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)


PATHS = check.private_home_paths("/Users/example", "/private/Users/example", "example")
HOME_DIFF = "diff --git a/docs/example.md b/docs/example.md\n--- a/docs/example.md\n+++ b/docs/example.md\n@@ -0,0 +1 @@\n"


def record(*, author: str = "person@qq.com", committer: str = "person@qq.com", message: str = "chore: change\n") -> str:
    return "a" * 40 + f"\x00Outside Contributor\x00{author}\x00Outside Contributor\x00{committer}\x00{message}"


def test_public_commit_and_added_diff_pass() -> None:
    assert check.scan_commit(record(), ["work-example.invalid"], []) == []
    assert check.scan_addresses(
        "chore: change\n\nCo-authored-by: Peer <noreply@anthropic.com>\n",
        commit="a" * 40, work_domains=["work-example.invalid"],
    ) == []
    assert check.scan_patch(
        HOME_DIFF + "+Read docs/example.md.\n",
        label="staged diff", private_paths=PATHS, private_terms=[],
    ) == []
    assert check.scan_commit(record(message=""), [], []) == []


def test_home_paths_cover_token_ends_and_exclude_root() -> None:
    paths = check.private_home_paths("C:\\Users\\example", "C:\\Users\\example", "example")
    for line in ('cd /Users/example', 'x="/Users/example"', "HOME=/home/example", r"C:\Users\example\x", "`C:\\Users\\example`"):
        assert check.scan_text(line, label="test", private_paths=paths, private_terms=[]), line
    # r2 P1-b: another user's similar path must not match this login's boundary.
    assert check.scan_text("/Users/alice/file /home/linuxbrew/.linuxbrew /Users/examplesmith/x", label="test", private_paths=paths, private_terms=[]) == []
    assert check.private_home_paths("/", "/", "root") == []
    assert check.private_home_paths("/root", "/root", "root") == []
    assert check.scan_text("COPY . /root/app", label="test", private_paths=check.private_home_paths("/root", "/root", "svc"), private_terms=[]) == []
    resolved = check.private_home_paths("/data/example-home", "/data/example-home", "other")
    assert check.scan_text("cd /data/example-home", label="test", private_paths=resolved, private_terms=[])
    assert check.scan_text("c:", label="test", private_paths=check.private_home_paths("C:\\", "C:\\", "example"), private_terms=[]) == []


def test_detectors_flag_committer_message_names_and_terms() -> None:
    # r2 P1-a: the message detector must catch both independent leak classes.
    assert check.scan_text(
        "HOME=/Users/example secret-local-label", label="commit message",
        private_paths=PATHS, private_terms=["secret-local-label"],
    ) == ["commit message line 1: personal home path", "commit message line 1: configured private term"]
    errors = check.scan_patch(
        HOME_DIFF + "+/Users/example/project\n+secret-local-label\n",
        label="staged diff", private_paths=PATHS, private_terms=["secret-local-label"],
    )
    assert any("docs/example.md:1: personal home path" in error for error in errors)
    assert any("docs/example.md:2: configured private term" in error for error in errors)
    assert check.scan_commit(record(committer="person@work-example.invalid"), ["work-example.invalid"], [])
    named = record().replace("Outside Contributor", "secret-local-label", 1)
    assert check.scan_commit(named, [], ["secret-local-label"])
    assert check.scan_addresses(
        "Co-authored-by : Peer <peer@sub.work-example.invalid>\n",
        commit="b" * 40, work_domains=["work-example.invalid"],
    )


def test_real_trailer_shapes_and_safe_reasons() -> None:
    # r2 P2-b: bot suffixes and commas are names, not additional addresses.
    for value in (
        "dependabot[bot] <49699333+dependabot[bot]@users.noreply.github.com>",
        "Doe, Jane <j@qq.com>",
        "Jane (@jane) <j@qq.com>",
    ):
        assert check.work_address_reason(value, []) == "", value
    assert "work domain" in check.work_address_reason("Doe, Jane <j@work-example.invalid>", ["work-example.invalid"])
    assert "malformed" in check.work_address_reason("Peer <peer@work-example.invalid> <other@work-example.invalid>", ["work-example.invalid"])
    assert "malformed" in check.work_address_reason("p@gmail.com <p@work-example.invalid>", ["work-example.invalid"])
    assert "malformed" in check.work_address_reason("not-an-address", [])
    assert check.work_address_reason("person@work-example.invalid.", ["work-example.invalid"]) == "has a configured work domain"
    assert check.work_address_reason("p@WORK-EXAMPLE.INVALID", ["work-example.invalid"]) == "has a configured work domain"
    assert check.scan_addresses("Co-authored-by: malformed prose\n\nBody continues\n", commit="a" * 40, work_domains=[]) == []


def test_patch_headers_merges_and_new_paths() -> None:
    errors = check.scan_patch(
        HOME_DIFF + "+++ /Users/example/x\n+safe\n",
        label="commit test", private_paths=PATHS, private_terms=[],
    )
    assert errors == ["commit test: docs/example.md:1: personal home path"], errors
    combined = "diff --cc docs/example.md\n+++ b/docs/example.md\n@@@ -1,0 -1,0 +2 @@@\n +safe\n+ /Users/alice\n++/Users/example\n"
    assert check.scan_patch(combined, label="combined", private_paths=PATHS, private_terms=[]) == ["combined: docs/example.md:4: personal home path"]
    assert check.scan_patch(
        "diff --git a/old b/docs/private-example\nnew empty file\n",
        label="path", private_paths=[], private_terms=["private-example"],
    ) == ["path file header: configured private term"]
    assert check.scan_patch(
        HOME_DIFF + "+C:\\Users\\example\\project\n", label="windows",
        private_paths=PATHS, private_terms=[],
    ) == ["windows: docs/example.md:1: personal home path"]
    assert check.scan_patch(
        "diff --git a/a b/a\n@@ -1 +1 @@\n-/Users/example\n+safe\n",
        label="deletion", private_paths=PATHS, private_terms=[],
    ) == []
    assert check.scan_patch(
        HOME_DIFF + "+keep private\\label\n", label="backslash term",
        private_paths=[], private_terms=["private\\label"],
    ) == ["backslash term: docs/example.md:1: configured private term"]


def test_config_value_parsing_and_pure_log_scan() -> None:
    assert check.parse_config_values("one\0two words\0", "key", domain=False) == ["one", "two words"]
    assert check.parse_config_values("AcmeLabel\0", "k", domain=False) == ["acmelabel"]
    assert check.parse_config_values("example.com\0sub.example.org\0", "key", domain=True) == ["example.com", "sub.example.org"]
    for raw, domain in (("\0", False), ("value\0\0other\0", False), ("@example.com\0", True), ("example.com.\0", True)):
        try:
            check.parse_config_values(raw, "key", domain=domain)
        except ValueError:
            pass
        else:
            raise AssertionError((raw, domain))
    output = "AMQ-COMMIT\x00" + record(message="chore: change\n\nCo-authored-by: Peer <p@work-example.invalid>\n") + "\x00AMQ-PATCH" + HOME_DIFF + "+safe\n"
    assert check.scan_log(output, PATHS, [], ["work-example.invalid"]) == ["commit aaaaaaaaaaaa message line 3: Co-authored-by address has a configured work domain"]


def run() -> None:
    for name, function in sorted(globals().items()):
        if name.startswith("test_"):
            function()


if __name__ == "__main__":
    run()
    print("public-source synthetic checks passed")
