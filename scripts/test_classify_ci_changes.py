#!/usr/bin/env python3

import importlib.util
import os
from pathlib import Path
import subprocess
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest import mock


SCRIPT = Path(__file__).resolve().with_name("classify_ci_changes.py")
SPEC = importlib.util.spec_from_file_location("classify_ci_changes", SCRIPT)
classifier = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(classifier)


def args(event="pull_request", title="docs: update guide"):
    return SimpleNamespace(
        event_name=event,
        pr_title=title,
        base_sha="base",
        head_sha="head",
    )


class ClassifyCIChangesTest(unittest.TestCase):
    def test_documentation_and_skill_changes_skip_code_jobs(self):
        self.assertFalse(
            classifier.requires_code(
                [
                    "docs/board/fleet-health.md",
                    "docs/board/diagram.svg",
                    "README.md",
                    "skills/amq-cli/SKILL.md",
                    "plugins/amq-cli/skills/amq-cli/references/schema.json",
                    ".claude/skills/amq-cli/SKILL.md",
                ]
            )
        )

    def test_empty_or_executable_changes_run_code_jobs(self):
        cases = [
            [],
            ["docs"],
            ["docs/guide.py"],
            ["docs/Makefile"],
            ["scripts/check.sh"],
            [".github/workflows/ci.yml"],
            ["internal/cli/send.go"],
            ["../docs/guide.md"],
            ["skills/../internal/cli/send.go"],
        ]
        for paths in cases:
            with self.subTest(paths=paths):
                self.assertTrue(classifier.requires_code(paths))

    def test_push_and_release_pull_requests_always_run_code_jobs(self):
        for arguments in (
            args(event="push"),
            args(title="chore(release): v0.347.0"),
        ):
            with self.subTest(arguments=arguments):
                with mock.patch.object(
                    classifier, "changed_paths", side_effect=AssertionError("git called")
                ):
                    self.assertTrue(classifier.classify(arguments))

    def test_executable_mode_only_change_runs_code_jobs(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)

            def git(*arguments):
                subprocess.run(
                    ["git", *arguments],
                    cwd=root,
                    check=True,
                    stdout=subprocess.DEVNULL,
                    stderr=subprocess.DEVNULL,
                    timeout=5,
                )

            git("-c", "init.defaultBranch=main", "init")
            git("config", "user.name", "CI Test")
            git("config", "user.email", "ci@example.invalid")
            guide = root / "docs" / "guide.md"
            guide.parent.mkdir()
            guide.write_text("guide\n", encoding="utf-8")
            git("add", "docs/guide.md")
            git("commit", "-m", "docs")
            base = subprocess.check_output(
                ["git", "rev-parse", "HEAD"], cwd=root, text=True
            ).strip()
            guide.chmod(0o755)
            git("commit", "-am", "mode")
            head = subprocess.check_output(
                ["git", "rev-parse", "HEAD"], cwd=root, text=True
            ).strip()
            env = os.environ.copy()
            env.pop("GITHUB_OUTPUT", None)
            result = subprocess.run(
                [
                    sys.executable,
                    str(SCRIPT),
                    "--event-name",
                    "pull_request",
                    "--base-sha",
                    base,
                    "--head-sha",
                    head,
                ],
                cwd=root,
                env=env,
                text=True,
                capture_output=True,
                timeout=5,
            )
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(result.stdout.strip(), "code=true")

    def test_pull_request_diff_and_git_failure(self):
        completed = subprocess.CompletedProcess(
            args=["git"],
            returncode=0,
            stdout=(
                b":100644 100644 old new M\0docs/guide.md\0"
                b":100644 100644 old new M\0skills/amq-cli/SKILL.md\0"
            ),
        )
        with mock.patch.object(classifier.subprocess, "run", return_value=completed):
            self.assertFalse(classifier.classify(args()))
        completed.stdout = b":100755 100644 old new M\0docs/guide.md\0"
        with mock.patch.object(classifier.subprocess, "run", return_value=completed):
            self.assertTrue(classifier.classify(args()))
        completed.returncode = 1
        with mock.patch.object(classifier.subprocess, "run", return_value=completed):
            self.assertTrue(classifier.classify(args()))


if __name__ == "__main__":
    unittest.main()
