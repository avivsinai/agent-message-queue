#!/usr/bin/env python3
"""Tests for the deterministic quality-audit sampler."""

from __future__ import annotations

import importlib.util
import json
import pathlib
import subprocess
import sys
import unittest

SCRIPT = pathlib.Path(__file__).with_name("sample.py")
spec = importlib.util.spec_from_file_location("quality_audit_sample", SCRIPT)
if spec is None or spec.loader is None:
    raise RuntimeError(f"cannot load {SCRIPT}")
sampler = importlib.util.module_from_spec(spec)
spec.loader.exec_module(sampler)


def task(kind: str, number: int) -> dict:
    return {
        "task": f"t-{kind}-{number:02d}",
        "model": "example/model",
        "team": "example",
        "lead": "reviewer",
        "size": ("S", "M", "L")[number % 3],
        "repo": "/repos/example",
        "sha": f"{number + (0 if kind == 'pass' else 100):040x}",
        "delivered_at": f"2026-12-09T10:{number % 60:02d}:00Z",
        "first_verdict": kind,
        "rounds": 1 if kind == "pass" else 2,
        "final_verdict": "pass",
        "escaped": False,
    }


def document(passes: int = 36, fixes: int = 12) -> dict:
    return {
        "window": {"since": "2026-12-02T00:00:00Z", "until": "2026-12-09T00:00:00Z", "covered": True},
        "tasks": [task("pass", i) for i in range(passes)] + [task("fix", i) for i in range(fixes)],
    }


class SampleTest(unittest.TestCase):
    def test_deterministic_verdict_quota_and_size_rotation(self) -> None:
        original = document()
        reversed_input = {**original, "tasks": list(reversed(original["tasks"]))}
        first = sampler.select_tasks(original, 30)
        self.assertEqual(first, sampler.select_tasks(reversed_input, 30))
        self.assertEqual(sum(row["first_verdict"] == "pass" for row in first), 24)
        self.assertEqual(sum(row["first_verdict"] == "fix" for row in first), 6)
        self.assertEqual({row["size"] for row in first}, {"S", "M", "L"})

        later = document()
        later["window"] = {**later["window"], "until": "2026-12-10T00:00:00Z"}
        self.assertNotEqual({row["task"] for row in first}, {row["task"] for row in sampler.select_tasks(later, 30)})

    def test_missing_fix_tasks_give_slots_back_to_pass_tasks(self) -> None:
        selected = sampler.select_tasks(document(passes=30, fixes=2), 25)
        self.assertEqual(len(selected), 25)
        self.assertEqual(sum(row["first_verdict"] == "fix" for row in selected), 2)
        self.assertEqual(sum(row["first_verdict"] == "pass" for row in selected), 23)

    def test_command_line_end_to_end(self) -> None:
        source = document(passes=30, fixes=10)
        result = subprocess.run(
            [sys.executable, str(SCRIPT), "--count", "20"],
            input=json.dumps(source),
            text=True,
            capture_output=True,
            check=False,
            timeout=5,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stderr, "")
        output = json.loads(result.stdout)
        self.assertEqual(output["window"], source["window"])
        self.assertEqual(len(output["tasks"]), 20)
        self.assertEqual(sum(row["first_verdict"] == "pass" for row in output["tasks"]), 16)
        self.assertEqual(sum(row["first_verdict"] == "fix" for row in output["tasks"]), 4)


if __name__ == "__main__":
    unittest.main()
