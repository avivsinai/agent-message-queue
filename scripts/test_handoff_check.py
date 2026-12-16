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

        write(bin_dir / "go", "#!/bin/sh\n"
              "printf '%s\\n' \"$*\" >>\"$GO_CALLS\"\n"
              "printf 'CLAUDE_CONFIG_DIR=%s\\nCODEX_HOME=%s\\n' \"${CLAUDE_CONFIG_DIR-}\" \"${CODEX_HOME-}\" >>\"$GO_ENV_CALLS\"\n")
        write(bin_dir / "make", "#!/bin/sh\nprintf '%s\\n' \"$*\" >>\"$MAKE_CALLS\"\n")
        (bin_dir / "go").chmod(0o755)
        (bin_dir / "make").chmod(0o755)
        calls = root / "go-calls"
        make_calls = root / "make-calls"
        go_env_calls = root / "go-env-calls"
        env = os.environ.copy()
        env.update(HOME=str(home), PATH=f"{bin_dir}:{env['PATH']}", GO_CALLS=str(calls), MAKE_CALLS=str(make_calls),
                   GO_ENV_CALLS=str(go_env_calls), CLAUDE_CONFIG_DIR=str(root / "developer-claude"),
                   CODEX_HOME=str(root / "developer-codex"))

        # PR #2287 expanded an empty array under Bash 3.2 nounset. PR #2271
        # mixed progress messages into the JSON publish result.
        write(work / "check shell.sh", """#!/usr/bin/env bash
set -euo pipefail
packages=()
for existing in "${packages[@]}"; do echo "$existing"; done
publish --json >"$output_file" 2>&1
exporter >"$dir/result.json" 2>&1
""")
        git("add", "check shell.sh")
        git("commit", "-m", "unsafe shell commands")
        git("push")
        rejected = subprocess.run(
            ["/bin/bash", str(SCRIPT)], cwd=work, env=env,
            text=True, capture_output=True, check=False,
        )
        assert rejected.returncode != 0
        assert "check shell.sh:4: Bash 3.2" in rejected.stderr, rejected.stderr
        assert "check shell.sh:5: keep stderr" in rejected.stderr, rejected.stderr
        assert "check shell.sh:6: keep stderr" in rejected.stderr, rejected.stderr
        write(work / "check shell.sh", """#!/usr/bin/env bash
set -euo pipefail
packages=()
for existing in ${packages[@]+"${packages[@]}"}; do echo "$existing"; done
publish --json >"$dir/result.json" 2>"$error_file"
""")
        git("add", "check shell.sh")
        git("commit", "-m", "remove unsafe commands")
        git("push")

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
        assert go_env_calls.read_text().endswith("CLAUDE_CONFIG_DIR=\nCODEX_HOME=\n"), go_env_calls.read_text()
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
    # The analyzer flags a parallel scope that itself mutates process-wide
    # state, and spares the safe parent-setenv / parallel-child-read pattern,
    # an own-logger SetOutput, and a parallel scope with no mutation.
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
        # Receiver analysis: an own-logger SetOutput is not process-wide, but a
        # t.Run closure that parallelizes and redirects the default logger is.
        own_logger = root / "ownlogger.go"
        own_logger.write_text(
            "package fixture\n\nimport (\n\t\"io\"\n\t\"log\"\n\t\"os\"\n\t\"testing\"\n)\n\n"
            "func TestOwnLogger(t *testing.T) {\n"
            "\tt.Parallel()\n"
            "\tlog.New(os.Stderr, \"\", 0).SetOutput(io.Discard)\n"
            "}\n"
        )
        closure_global = root / "closureglobal.go"
        closure_global.write_text(
            "package fixture\n\nimport (\n\t\"log\"\n\t\"testing\"\n)\n\n"
            "func TestClosureGlobal(t *testing.T) {\n"
            "\tt.Run(\"child\", func(t *testing.T) {\n"
            "\t\tt.Parallel()\n"
            "\t\tlog.SetFlags(0)\n"
            "\t})\n"
            "}\n"
        )
        # A local variable that shadows the log package is not the default
        # logger, so a parallel test using it is not flagged.
        shadowed = root / "shadowed.go"
        shadowed.write_text(
            "package fixture\n\nimport (\n\t\"io\"\n\t\"log\"\n\t\"testing\"\n)\n\n"
            "func TestShadowedLogger(t *testing.T) {\n"
            "\tt.Parallel()\n"
            "\tlog := log.New(io.Discard, \"\", 0)\n"
            "\tlog.SetOutput(io.Discard)\n"
            "}\n"
        )
        # A two-level t.Run with one bad inner scope must report exactly once.
        two_level = root / "twolevel.go"
        two_level.write_text(
            "package fixture\n\nimport (\n\t\"log\"\n\t\"testing\"\n)\n\n"
            "func TestTwoLevel(t *testing.T) {\n"
            "\tt.Run(\"outer\", func(t *testing.T) {\n"
            "\t\tt.Run(\"inner\", func(t *testing.T) {\n"
            "\t\t\tt.Parallel()\n"
            "\t\t\tlog.SetFlags(0)\n"
            "\t\t})\n"
            "\t})\n"
            "}\n"
        )
        # Object binding, not name matching: a closure that captures a parent's
        # private logger named log is spared; a default-logger mutation that
        # precedes the local declaration is still the package and is flagged.
        captured = root / "captured.go"
        captured.write_text(
            "package fixture\n\nimport (\n\t\"io\"\n\t\"log\"\n\t\"testing\"\n)\n\n"
            "func TestCaptured(t *testing.T) {\n"
            "\tlog := log.New(io.Discard, \"\", 0)\n"
            "\tt.Run(\"child\", func(t *testing.T) {\n"
            "\t\tt.Parallel()\n"
            "\t\tlog.SetOutput(io.Discard)\n"
            "\t})\n"
            "}\n"
        )
        earlier = root / "earlier.go"
        earlier.write_text(
            "package fixture\n\nimport (\n\t\"io\"\n\t\"log\"\n\t\"testing\"\n)\n\n"
            "func TestEarlier(t *testing.T) {\n"
            "\tt.Parallel()\n"
            "\tlog.SetFlags(0)\n"
            "\tlog := log.New(io.Discard, \"\", 0)\n"
            "\tlog.Print(\"local\")\n"
            "}\n"
        )
        analyzer = root / "check-parallel-global"
        run(root, "go", "build", "-o", str(analyzer), str(SCRIPT.with_name("check-parallel-global")))
        flagged = subprocess.run([str(analyzer), str(bad)], text=True, capture_output=True, check=False)
        assert flagged.returncode == 1
        assert "TestBad" in flagged.stdout
        clean = subprocess.run([str(analyzer), str(good)], text=True, capture_output=True, check=False)
        assert clean.returncode == 0, clean.stdout
        assert clean.stdout.strip() == ""
        own = subprocess.run([str(analyzer), str(own_logger)], text=True, capture_output=True, check=False)
        assert own.returncode == 0, own.stdout
        closure = subprocess.run([str(analyzer), str(closure_global)], text=True, capture_output=True, check=False)
        assert closure.returncode == 1
        assert "log.SetFlags" in closure.stdout
        shadow = subprocess.run([str(analyzer), str(shadowed)], text=True, capture_output=True, check=False)
        assert shadow.returncode == 0, shadow.stdout
        assert shadow.stdout.strip() == ""
        nested = subprocess.run([str(analyzer), str(two_level)], text=True, capture_output=True, check=False)
        assert nested.returncode == 1
        assert len(nested.stdout.strip().splitlines()) == 1, nested.stdout
        cap = subprocess.run([str(analyzer), str(captured)], text=True, capture_output=True, check=False)
        assert cap.returncode == 0, cap.stdout
        assert cap.stdout.strip() == ""
        ear = subprocess.run([str(analyzer), str(earlier)], text=True, capture_output=True, check=False)
        assert ear.returncode == 1
        assert "log.SetFlags" in ear.stdout
        # NUL-delimited stdin never splits or globs a path.
        stdin_run = subprocess.run([str(analyzer), "-z"], input=str(bad) + "\0" + str(good) + "\0", text=True, capture_output=True, check=False)
        assert stdin_run.returncode == 1
        assert "TestBad" in stdin_run.stdout
        assert "TestGoodParent" not in stdin_run.stdout


if __name__ == "__main__":
    test_changed_packages_and_pushed_head()
    test_parallel_global_analyzer()
    print("handoff-check fixture passed")
