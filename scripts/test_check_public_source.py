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


def test_public_commit_and_added_diff_pass() -> None:
    record = "a" * 40 + "\x00Outside Contributor\x00person@qq.com\x00Outside Contributor\x00person@qq.com\x00chore: change\n"
    assert check.scan_commit(record, ["work-example.invalid"], []) == []
    assert check.scan_addresses(
        "chore: change\n\nCo-authored-by: Peer <noreply@anthropic.com>\n",
        commit="a" * 40, work_domains=["work-example.invalid"],
    ) == []
    assert check.scan_patch(
        "+++ b/docs/example.md\n@@ -0,0 +1 @@\n+Read docs/example.md.\n",
        label="staged diff", private_paths=["/users/example/"], private_terms=[],
    ) == []


def test_detectors_flag_home_terms_and_work_addresses() -> None:
    errors = check.scan_patch(
        "+++ b/docs/example.md\n+++ b/docs/other.md\n@@ -0,0 +1 @@\n+/Users/example/project\n@@ -0,0 +2 @@\n+synthetic-internal-label\n",
        label="staged diff", private_paths=["/users/example/"], private_terms=["synthetic-internal-label"],
    )
    assert any("docs/other.md:1: personal home path" in error for error in errors)
    assert any("docs/other.md:2: configured private term" in error for error in errors)
    bad = "b" * 40 + "\x00Contributor\x00person@work-example.invalid\x00Contributor\x00person@qq.com\x00chore: change\n"
    assert check.scan_commit(bad, ["work-example.invalid"], [])
    assert check.scan_addresses(
        "Co-authored-by: Peer <peer@sub.work-example.invalid>\n",
        commit="b" * 40, work_domains=["work-example.invalid"],
    )
    for address in ("gmail.com", "@gmail.com", "bad@@gmail.com"):
        assert check.work_address(address, [])


if __name__ == "__main__":
    test_public_commit_and_added_diff_pass()
    test_detectors_flag_home_terms_and_work_addresses()
    print("public-source synthetic checks passed")
