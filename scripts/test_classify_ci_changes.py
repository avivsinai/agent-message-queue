#!/usr/bin/env python3

import importlib.util
from pathlib import Path
import subprocess
from types import SimpleNamespace
import unittest
from unittest import mock


SCRIPT = Path(__file__).with_name("classify_ci_changes.py")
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

    def test_pull_request_diff_and_git_failure(self):
        completed = subprocess.CompletedProcess(
            args=["git"], returncode=0, stdout=b"docs/guide.md\0skills/amq-cli/SKILL.md\0"
        )
        with mock.patch.object(classifier.subprocess, "run", return_value=completed):
            self.assertFalse(classifier.classify(args()))
        completed.returncode = 1
        with mock.patch.object(classifier.subprocess, "run", return_value=completed):
            self.assertTrue(classifier.classify(args()))


if __name__ == "__main__":
    unittest.main()
