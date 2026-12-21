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
    assert check.scan_text("/Users/alice/file /home/linuxbrew/.linuxbrew", label="test", private_paths=paths, private_terms=[]) == []
    assert check.private_home_paths("/", "/", "root") == []
    assert check.private_home_paths("/root", "/root", "root") == []


def test_detectors_flag_committer_message_names_and_terms() -> None:
    errors = check.scan_patch(
        HOME_DIFF + "+/Users/example/project\n+secret-local-label\n",
        label="staged diff", private_paths=PATHS, private_terms=["secret-local-label"],
    )
    assert any("docs/example.md:1: personal home path" in error for error in errors)
    assert any("docs/example.md:2: configured private term" in error for error in errors)
    assert check.scan_commit(record(committer="person@work-example.invalid"), ["work-example.invalid"], [])
    named = record().replace("Outside Contributor", "secret-local-label", 1)
    assert check.scan_commit(named, [], ["secret-local-label"])
    assert check.scan_text("HOME=/Users/example secret-local-label", label="commit message", private_paths=PATHS, private_terms=["secret-local-label"])
    assert check.scan_addresses(
        "Co-authored-by : Peer <peer@sub.work-example.invalid>\n",
        commit="b" * 40, work_domains=["work-example.invalid"],
    )


def test_real_trailer_shapes_and_safe_reasons() -> None:
    for value in (
        "dependabot[bot] <49699333+dependabot[bot]@users.noreply.github.com>",
        "Doe, Jane <j@qq.com>",
    ):
        assert check.work_address_reason(value, []) == "", value
    assert "work domain" in check.work_address_reason("Doe, Jane <j@work-example.invalid>", ["work-example.invalid"])
    assert "malformed" in check.work_address_reason("Peer <peer@work-example.invalid> <other@work-example.invalid>", ["work-example.invalid"])
    assert check.work_address_reason("person@work-example.invalid.", ["work-example.invalid"]) == "has a configured work domain"


def test_patch_headers_do_not_hide_added_content() -> None:
    errors = check.scan_patch(
        HOME_DIFF + "+++ /Users/example/x\n+safe\n",
        label="commit test", private_paths=PATHS, private_terms=[],
    )
    assert errors == ["commit test: docs/example.md:1: personal home path"], errors
    combined = "diff --cc docs/example.md\n+++ b/docs/example.md\n@@@ -1,0 -1,0 +2 @@@\n+++/Users/example\n"
    assert "docs/example.md:2" in check.scan_patch(combined, label="combined", private_paths=PATHS, private_terms=[])[0]


def test_config_value_parsing() -> None:
    assert check.parse_config_values("one\0two words\0", "key", domain=False) == ["one", "two words"]
    assert check.parse_config_values("example.com\0sub.example.org\0", "key", domain=True) == ["example.com", "sub.example.org"]
    for raw, domain in (("\0", False), ("value\0\0other\0", False), ("@example.com\0", True), ("example.com.\0", True)):
        try:
            check.parse_config_values(raw, "key", domain=domain)
        except ValueError:
            pass
        else:
            raise AssertionError((raw, domain))


def run() -> None:
    for name, function in sorted(globals().items()):
        if name.startswith("test_"):
            function()


if __name__ == "__main__":
    run()
    print("public-source synthetic checks passed")
