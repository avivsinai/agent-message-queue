#!/usr/bin/env python3
"""Tests for the local public-source gate using synthetic text only."""

from __future__ import annotations

import importlib.util
import json
import pathlib
import tempfile


SCRIPT = pathlib.Path(__file__).with_name("check_public_source.py")
spec = importlib.util.spec_from_file_location("check_public_source", SCRIPT)
if spec is None or spec.loader is None:
    raise RuntimeError(f"cannot load {SCRIPT}")
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)


def test_public_commit_and_added_diff_pass() -> None:
    record = "a" * 40 + "\x00Public Contributor\x00person@example.org\x00" + (
        "chore: document a check\n\nCo-authored-by: Peer <1234+peer@users.noreply.github.com>\n"
    )
    assert check.scan_commit(record, {"example.org"}, []) == []
    assert check.scan_text(
        "diff --git a/docs/example.md b/docs/example.md\n"
        "-docs/example.md\n+Read docs/example.md for the local check.\n",
        kind="staged diff", private_terms=[],
    ) == []


def test_config_round_trip_and_absence(tmp_path: pathlib.Path) -> None:
    path = tmp_path / "config.json"
    path.write_text(json.dumps({"private_terms": ["synthetic-internal-label"], "public_email_domains": ["example.org"]}), encoding="utf-8")
    assert check.load_config(path) == (["synthetic-internal-label"], {"example.org"})
    assert check.load_config(tmp_path / "absent.json") == ([], set())
    path.write_text("{", encoding="utf-8")
    try:
        check.load_config(path)
    except ValueError:
        pass
    else:
        raise AssertionError("malformed local config passed")
    bad = "b" * 40 + "\x00Contributor\x00person@work-example.invalid\x00chore: change\n"
    assert check.scan_commit(bad, set(), [])


if __name__ == "__main__":
    test_public_commit_and_added_diff_pass()
    with tempfile.TemporaryDirectory(prefix=".amq-public-source-test-", dir=pathlib.Path.cwd()) as tmp:
        test_config_round_trip_and_absence(pathlib.Path(tmp))
    print("public-source synthetic checks passed")
