#!/usr/bin/env python3
"""Exercise handoff package selection and its pushed-tree proof with real Git."""

from __future__ import annotations

import concurrent.futures
import os
import pathlib
import signal
import subprocess
import tempfile
import time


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

        # The root module does not reach a package of a nested module.
        calls.write_text("")
        write(work / "nested/go.mod", "module nested\n")
        write(work / "nested/main.go", "package nested\n")
        write(work / "nested/sub/sub.go", "package sub\n")
        git("add", "nested")
        git("commit", "-m", "add a nested module")
        git("push")
        run(work, "/bin/bash", str(SCRIPT), env=env)
        actual = [line for line in calls.read_text().splitlines() if "nested" in line]
        assert actual == [
            *["-C ./nested vet .", "-C ./nested vet ./sub"] * 3,
            "-C ./nested test .", "-C ./nested test ./sub",
        ], actual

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


def test_scratch_home_cleanup() -> None:
    # agent-message-queue-6em9: permission-restricted fixtures and catchable
    # signals left the per-run home behind with the old plain EXIT/rm traps.
    # A shell starts a background command with SIGINT ignored. A handler here
    # gives each child the default action again, so the int row can end.
    signal.signal(signal.SIGINT, signal.default_int_handler)
    with tempfile.TemporaryDirectory(prefix=".amq-scratch-home-", dir=pathlib.Path.cwd()) as tmp:
        root = pathlib.Path(tmp)
        bin_dir = root / "bin"
        write(bin_dir / "go", r'''#!/bin/sh
if [ "$1" = env ]; then
  case "$2" in
    GOROOT) printf '%s\n' "$FIXTURE_ROOT/goroot" ;;
    GOENV) printf '%s\n' "$FIXTURE_ROOT/goenv" ;;
    *) printf '%s\n' "$FIXTURE_ROOT/cache" ;;
  esac
  exit 0
fi
if [ "$1" = test ]; then
  if [ "$FAKE_GO_CASE" = shellterm ]; then
    case "$2" in
      one|./pkg)
        echo "$PPID" >"$GO_SHELL_PID"
        : >"$GO_STARTED"
        while [ ! -f "$GO_RELEASE" ]; do sleep 0.01; done
        ;;
      two|./pkg2) : >"$GO_SECOND_PACKAGE" ;;
    esac
    exit 0
  fi
  # Only the shell-only TERM rows need a second handoff package.
  [ "$2" != ./pkg2 ] || exit 0
  : >"$GO_STARTED"
  case "$FAKE_GO_CASE" in
    fail) exit 23 ;;
    mode000|mode500)
      mkdir "$HOME/blocked"
      : >"$HOME/blocked/file"
      chmod "${FAKE_GO_CASE#mode}" "$HOME/blocked"
      ;;
    # exec: a signal sent after GO_STARTED must end this process. Debian's sh
    # can lose an INT while it forks a child, and the row then waits 30 s.
    term|int) exec sleep 30 ;;
  esac
fi
exit 0
''')
        write(bin_dir / "make", "#!/bin/sh\nexit 0\n")
        # agent-message-queue-3fs6: a Linux run kept a home because make sends
        # the group TERM to its shell again, and that ended the cleanup. This
        # stand-in delivers the second TERM while the cleanup runs.
        write(bin_dir / "chmod", "#!/bin/sh\n"
              "[ \"$FAKE_GO_CASE\" != term ] || kill -TERM \"$PPID\"\n"
              "exec /bin/chmod \"$@\"\n")
        (bin_dir / "go").chmod(0o755)
        (bin_dir / "make").chmod(0o755)
        (bin_dir / "chmod").chmod(0o755)

        # One clean pushed branch is enough for every handoff invocation: the
        # stand-in tools never change its worktree or refs.
        work = root / "work"
        remote = root / "remote.git"
        run(root, "git", "init", "--bare", str(remote))
        run(root, "git", "init", "-b", "main", str(work))
        git = lambda *args: run(work, "git", *args)
        git("config", "user.name", "Scratch Home Fixture")
        git("config", "user.email", "scratch@example.invalid")
        write(work / "pkg/base.go", "package pkg\n")
        git("add", ".")
        git("commit", "-m", "base")
        git("remote", "add", "origin", str(remote))
        git("push", "-u", "origin", "main")
        git("switch", "-c", "candidate")
        write(work / "pkg/new.go", "package pkg\n")
        write(work / "pkg2/new.go", "package pkg2\n")
        git("add", ".")
        git("commit", "-m", "candidate")
        git("push", "-u", "origin", "candidate")

        signal_makefile = root / "signal.mk"
        makefile = (SCRIPT.parent.parent / "Makefile").read_text()
        scratch_macro = "define with_scratch_home\n" + makefile.split(
            "define with_scratch_home\n", 1)[1].split("\nendef", 1)[0] + "\nendef\n"
        # Execute the exact current macro without unrelated Makefile targets or
        # variable evaluation. The two fake packages share one wrapper shell.
        write(signal_makefile, scratch_macro + '''.PHONY: scratch-shell-term
scratch-shell-term:
	$(call with_scratch_home,go test one; go test two)
''')

        def one(wrapper: str, case: str) -> None:
            home = root / f"{wrapper}-{case}-home"
            home.mkdir()
            other_run = home / ".amq-th.keep"
            other_run.mkdir()
            started = root / f"{wrapper}-{case}-started"
            shell_pid = root / f"{wrapper}-{case}-shell-pid"
            release = root / f"{wrapper}-{case}-release"
            second_package = root / f"{wrapper}-{case}-second-package"
            env = os.environ.copy()
            env.update(HOME=str(home), PATH=f"{bin_dir}:{env['PATH']}", FIXTURE_ROOT=str(root),
                       GO_STARTED=str(started), FAKE_GO_CASE=case, GIT_CONFIG_NOSYSTEM="1",
                       GO_SHELL_PID=str(shell_pid), GO_RELEASE=str(release),
                       GO_SECOND_PACKAGE=str(second_package))
            if wrapper == "make" and case == "shellterm":
                cwd = SCRIPT.parent.parent
                command = ["/usr/bin/make", "-f", str(signal_makefile), "scratch-shell-term",
                           "GO_FILES=", "GOFMT=true"]
            elif wrapper == "make":
                cwd = SCRIPT.parent.parent
                # Skip unrelated source discovery/formatter setup; execute the
                # real test target and its real scratch-home wrapper.
                command = ["/usr/bin/make", "GO_FILES=", "GOFMT=true", "test"]
            else:
                cwd = work
                command = ["/bin/bash", str(SCRIPT)]
            output = (root / f"{wrapper}-{case}.log").open("w")
            process = subprocess.Popen(command, cwd=cwd, env=env, stdout=output,
                                       stderr=subprocess.STDOUT, start_new_session=True)
            try:
                if case in ("term", "int"):
                    while not started.exists() and process.poll() is None:
                        time.sleep(0.01)
                    assert started.exists(), f"{wrapper}/{case}: stand-in go did not start"
                    os.killpg(process.pid, signal.SIGTERM if case == "term" else signal.SIGINT)
                elif case == "shellterm":
                    # Package one writes its wrapper PID immediately before it
                    # blocks. Wait for that event (or an early wrapper exit),
                    # not for a wall-clock allowance on a busy test host.
                    shell_pid_value = ""
                    while process.poll() is None:
                        try:
                            shell_pid_value = shell_pid.read_text().strip()
                        except FileNotFoundError:
                            pass
                        if shell_pid_value:
                            break
                        time.sleep(0.01)
                    assert shell_pid_value, (f"{wrapper}/{case}: wrapper shell did not start package one; "
                                             f"log:\n{(root / f'{wrapper}-{case}.log').read_text()}")
                    os.kill(int(shell_pid_value), signal.SIGTERM)
                    release.touch()  # Let package one return so the shell runs its deferred trap.
                status = process.wait()
            finally:
                if process.poll() is None:
                    release.touch()
                    try:
                        os.killpg(process.pid, signal.SIGKILL)
                    except ProcessLookupError:
                        pass
                    process.wait()
                output.close()
            expected_status = 23 if wrapper == "handoff" and case == "fail" else None
            if case in ("normal", "mode000", "mode500"):
                expected_status = 0
            if expected_status is not None:
                assert status == expected_status, (wrapper, case, status)
            elif case == "fail" or case in ("term", "int"):
                assert status != 0, (wrapper, case, status)
            if case == "shellterm":
                assert status != 0, f"{wrapper}/shellterm: interrupted wrapper returned {status}"
                assert not second_package.exists(), f"{wrapper}/shellterm: package two started"
            remaining = [p for p in home.glob(".amq-th.*") if p != other_run]
            if case in ("term", "int"):
                # A group signal can end handoff's parent before its test
                # subshell finishes the trapped cleanup. Wait for that child;
                # never mistake its in-flight cleanup for a retained home.
                deadline = time.monotonic() + 2
                while remaining and time.monotonic() < deadline:
                    time.sleep(0.01)
                    remaining = [p for p in home.glob(".amq-th.*") if p != other_run]
            assert remaining == [], f"{wrapper}/{case}: retained {[p.name for p in remaining]}"
            assert other_run.is_dir(), f"{wrapper}/{case}: cleanup touched another run"

        # Review of agent-message-queue-3fs6: a signal that arrived while the
        # EXIT trap started skipped the cleanup. The DEBUG trap sends one before
        # the first command of the cleanup.
        late_home = root / "late-signal-home"
        late_home.mkdir()
        late = subprocess.run(["/bin/bash", "-c", """
set -euT
. "$1"
scratch="$2"
trap 'case "${FUNCNAME[0]:-}" in *cleanup) trap - DEBUG; kill -TERM $$ ;; esac' DEBUG
true
""", "bash", str(SCRIPT.with_name("test-scratch-home.sh")), str(late_home)], check=False)
        assert late.returncode == 143, f"late signal: status {late.returncode}"
        assert not late_home.exists(), "late signal: retained the home"

        cases = [(wrapper, case) for wrapper in ("make", "handoff")
                 for case in ("normal", "fail", "mode000", "mode500", "term")]
        cases.append(("make", "int"))  # Bash already cleaned this case; /bin/sh did not.
        cases.extend((wrapper, "shellterm") for wrapper in ("make", "handoff"))
        try:
            # Each row has a separate HOME, log and process group. The Git
            # fixture and stand-in tools are read-only, so rows can run in
            # parallel and stay below the shell-regression test time limit.
            with concurrent.futures.ThreadPoolExecutor(max_workers=len(cases)) as pool:
                futures = [pool.submit(one, wrapper, case) for wrapper, case in cases]
                for future in futures:
                    future.result()
        finally:
            # RED runs deliberately leave mode-000 fixtures. Restore only this
            # test's temporary tree so TemporaryDirectory can remove it.
            for path in sorted(root.rglob("*"), reverse=True):
                try:
                    path.chmod(0o700 if path.is_dir() else 0o600)
                except FileNotFoundError:
                    pass


if __name__ == "__main__":
    test_changed_packages_and_pushed_head()
    test_parallel_global_analyzer()
    test_scratch_home_cleanup()
    print("handoff-check fixture passed")
