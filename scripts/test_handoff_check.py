#!/usr/bin/env python3
"""Exercise handoff package selection and its pushed-tree proof with real Git."""

from __future__ import annotations

import os
import pathlib
import subprocess
import tempfile


SCRIPT = pathlib.Path(__file__).with_name("handoff-check.sh")


def run(cwd: pathlib.Path, *command: str, env: dict[str, str] | None = None) -> subprocess.CompletedProcess[str]:
    return subprocess.run(command, cwd=cwd, env=env, text=True, capture_output=True, check=True)


def write(path: pathlib.Path, content: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(content)


def test_changed_packages_and_pushed_head() -> None:
    with tempfile.TemporaryDirectory(prefix=".amq-handoff-check-", dir=pathlib.Path.cwd()) as tmp:
        root = pathlib.Path(tmp)
        fixture = root / "fixture"
        work = root / "work"
        remote = root / "remote.git"
        bin_dir = root / "bin"
        home = root / "home"
        for directory in (work, bin_dir, home):
            directory.mkdir(parents=True)
        run(root, "git", "init", "--bare", str(remote))
        run(root, "git", "init", "-b", "main", str(work))
        git = lambda *args: run(work, "git", *args)
        git("config", "user.name", "Handoff Fixture")
        git("config", "user.email", "handoff@example.invalid")
        write(work / "pkg/stay.go", "package pkg\n")
        write(work / "pkg/remove.go", "package pkg\n")
        write(work / "other/base.go", "package other\n")
        git("add", ".")
        git("commit", "-m", "base")
        git("remote", "add", "origin", str(remote))
        git("push", "-u", "origin", "main")
        git("switch", "-c", "candidate")
        git("commit", "--allow-empty", "-m", "candidate")
        git("push", "-u", "origin", "candidate")

        write(bin_dir / "go", "#!/bin/sh\nprintf '%s\\n' \"$*\" >>\"$GO_CALLS\"\n")
        write(bin_dir / "make", "#!/bin/sh\nprintf '%s\\n' \"$*\" >>\"$MAKE_CALLS\"\n")
        (bin_dir / "go").chmod(0o755)
        (bin_dir / "make").chmod(0o755)
        calls = root / "go-calls"
        make_calls = root / "make-calls"
        env = os.environ.copy()
        env.update(HOME=str(home), PATH=f"{bin_dir}:{env['PATH']}", GO_CALLS=str(calls), MAKE_CALLS=str(make_calls))

        # A new untracked package must reach every desktop vet pass and the
        # host test under the same Bash shipped on older macOS systems.
        write(work / "newpkg/new.go", "package newpkg\n")
        result = subprocess.run(
            ["/bin/bash", str(SCRIPT)], cwd=work, env=env,
            text=True, capture_output=True, check=False,
        )
        assert result.returncode != 0
        assert "GOOS=linux go vet" in result.stdout
        assert "GOOS=windows go vet" in result.stdout
        assert "GOOS=darwin go vet" in result.stdout
        call_lines = calls.read_text().splitlines()
        assert call_lines[:3] == ["vet ./newpkg"] * 3, call_lines
        assert call_lines[3:7] == [
            "env GOCACHE", "env GOMODCACHE", "env GOPATH", "env GOENV",
        ], call_lines
        assert call_lines[7:] == ["test ./newpkg"], call_lines
        assert make_calls.read_text() == "check\n"
        assert "untracked or ignored Go inputs were present" in result.stderr
        assert "PASS" not in result.stdout

        # A deleted file still selects its package when a Go sibling remains.
        git("add", "newpkg/new.go")
        git("commit", "-m", "add new package")
        git("push")
        clean = run(work, "/bin/bash", str(SCRIPT), env=env)
        head = git("rev-parse", "HEAD").stdout.strip()
        assert clean.stdout.rstrip().endswith(
            f"handoff-check: PASS {head} origin/candidate"
        )

        # An ignored correction in a selected package reaches vet/tests but
        # cannot certify the pushed tree. The scan does not walk unrelated
        # ignored trees such as .agent-mail.
        write(work / ".git/info/exclude", "newpkg/correction.go\n")
        write(work / "newpkg/correction.go", "package newpkg\n")
        ignored = subprocess.run(
            ["/bin/bash", str(SCRIPT)], cwd=work, env=env,
            text=True, capture_output=True, check=False,
        )
        assert ignored.returncode != 0
        assert "untracked or ignored Go inputs were present" in ignored.stderr
        assert "PASS" not in ignored.stdout
        (work / "newpkg/correction.go").unlink()
        (work / ".git/info/exclude").write_text("")

        calls.write_text("")
        make_calls.write_text("")
        git("rm", "pkg/remove.go")
        git("commit", "-m", "delete one Go file")
        git("push")
        result = run(work, "/bin/bash", str(SCRIPT), env=env)
        assert "changed packages:\n./newpkg\n./pkg" in result.stdout
        call_lines = calls.read_text().splitlines()
        actual = [line for line in call_lines if line.startswith(("vet ", "test "))]
        assert actual == [
            "vet ./newpkg", "vet ./pkg", "vet ./newpkg", "vet ./pkg",
            "vet ./newpkg", "vet ./pkg", "test ./newpkg", "test ./pkg",
        ], call_lines

        # A dirty tracked correction cannot print PASS for a different tree.
        write(work / "pkg/stay.go", "package pkg\n\nvar Correction = true\n")
        failed = subprocess.run(
            ["/bin/bash", str(SCRIPT)], cwd=work, env=env,
            text=True, capture_output=True, check=False,
        )
        assert failed.returncode != 0
        assert "tracked changes differ from HEAD" in failed.stderr
        assert "PASS" not in failed.stdout


def test_parallel_global_analyzer() -> None:
    # The analyzer flags a parallel test that itself mutates process-wide
    # state, and spares the safe parent-setenv / parallel-child-read pattern.
    with tempfile.TemporaryDirectory(prefix=".amq-parcheck-", dir=pathlib.Path.cwd()) as tmp:
        root = pathlib.Path(tmp)
        bad = root / "bad.go"
        bad.write_text(
            "package fixture\n\nimport \"testing\"\n\n"
            "func TestBad(t *testing.T) {\n"
            "\tt.Parallel()\n"
            "\tt.Setenv(\"HOME\", t.TempDir())\n"
            "}\n"
        )
        good = root / "good.go"
        good.write_text(
            "package fixture\n\nimport \"testing\"\n\n"
            "func TestGoodParent(t *testing.T) {\n"
            "\tt.Setenv(\"HOME\", t.TempDir())\n"
            "\tt.Run(\"child\", func(t *testing.T) {\n"
            "\t\tt.Parallel()\n"
            "\t})\n"
            "}\n"
        )
        analyzer = root / "check_parallel_global"
        run(root, "go", "build", "-o", str(analyzer), str(SCRIPT.with_name("check_parallel_global.go")))
        flagged = subprocess.run([str(analyzer), str(bad)], text=True, capture_output=True, check=False)
        assert flagged.returncode == 1
        assert "TestBad" in flagged.stdout
        clean = subprocess.run([str(analyzer), str(good)], text=True, capture_output=True, check=False)
        assert clean.returncode == 0, clean.stdout
        assert clean.stdout.strip() == ""


if __name__ == "__main__":
    test_changed_packages_and_pushed_head()
    test_parallel_global_analyzer()
    print("handoff-check fixture passed")
