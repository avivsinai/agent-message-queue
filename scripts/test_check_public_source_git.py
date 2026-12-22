#!/usr/bin/env python3
"""Real-Git regressions for the staged, merge and committed-history checks."""
import os
import pathlib
import subprocess
import sys
import tempfile


def git(root: pathlib.Path, *args: str) -> str:
    env = {**os.environ, "GIT_CONFIG_NOSYSTEM": "1", "HOME": str(root), "LOGNAME": "example"}
    return subprocess.run(["git", *args], cwd=root, env=env, check=True, text=True, stdout=subprocess.PIPE).stdout


def check(work: pathlib.Path, checker: pathlib.Path) -> subprocess.CompletedProcess:
    env = {**os.environ, "HOME": "/Users/exaé", "LOGNAME": "exaé", "GIT_CONFIG_NOSYSTEM": "1"}
    return subprocess.run([sys.executable, str(checker)], cwd=work, env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)


def main() -> None:
    with tempfile.TemporaryDirectory(prefix="amq-public-source-", dir=os.environ.get("AMQ_SCRATCH")) as name:
        root = pathlib.Path(name)
        origin, work = root / "origin.git", root / "work"
        work.mkdir()
        git(root, "init", "--bare", str(origin))
        git(work, "init", "-q")
        git(work, "config", "user.name", "Outside")
        git(work, "config", "user.email", "outside@qq.com")
        git(work, "config", "amq.publicSource.privateTerm", "acme-secret")
        git(work, "remote", "add", "origin", str(origin))
        (work / "base.txt").write_text("base\n")
        (work / "safe.txt").write_text("safe\n")
        git(work, "add", "base.txt", "safe.txt")
        git(work, "commit", "-qm", "base")
        git(work, "push", "-q", "origin", "HEAD:main")
        checker = pathlib.Path(__file__).with_name("check_public_source.py")

        # An added empty/binary file, a rename target and a staged Unicode path fail.
        for path, content in (("acme-secret-empty", b""), ("acme-secret-bin", b"\0")):
            (work / path).write_bytes(content)
            git(work, "add", path)
            result = check(work, checker)
            assert result.returncode != 0, (path, result.stdout, result.stderr)
            git(work, "reset", "-q", "HEAD", "--", path)
            (work / path).unlink()
        (work / "Users").mkdir()
        (work / "Users" / "exaé").write_text("safe\n")
        git(work, "add", "Users/exaé")
        git(work, "commit", "-qm", "non-ASCII private path")
        assert check(work, checker).returncode != 0
        git(work, "rm", "-q", "Users/exaé")
        git(work, "commit", "-qm", "remove non-ASCII private path")
        # Removing a path is allowed; the already-published addition remains refused.
        assert check(work, checker).returncode != 0
        git(work, "push", "-q", "origin", "HEAD:main")
        assert check(work, checker).returncode == 0
        git(work, "mv", "safe.txt", "acme-secret-renamed")
        assert check(work, checker).returncode != 0
        git(work, "reset", "-q", "HEAD", "--", "safe.txt", "acme-secret-renamed")
        git(work, "checkout", "-q", "HEAD", "--", "safe.txt")
        (work / "acme-secret-renamed").unlink()

        git(work, "checkout", "-qb", "side")
        (work / "base.txt").write_text("side\n")
        git(work, "add", "base.txt")
        git(work, "commit", "-qm", "side")
        git(work, "checkout", "-q", "main")
        (work / "base.txt").write_text("main\n")
        git(work, "add", "base.txt")
        git(work, "commit", "-qm", "main")
        subprocess.run(["git", "merge", "--no-ff", "side"], cwd=work, env={**os.environ, "HOME": str(root), "LOGNAME": "example", "GIT_CONFIG_NOSYSTEM": "1"}, check=False, stdout=subprocess.PIPE)
        (work / "base.txt").write_text("/Users/exaé/private\n")
        git(work, "add", "base.txt")
        git(work, "commit", "-qm", "merge private fixture")
        assert len(git(work, "rev-list", "--parents", "-1", "HEAD").split()) == 3
        result = check(work, checker)
        assert result.returncode != 0, result.stdout + result.stderr
        assert "personal home path" in result.stderr, result.stderr
        git(work, "push", "-q", "origin", "HEAD:main")
        result = check(work, checker)
        assert result.returncode == 0, result.stdout + result.stderr


if __name__ == "__main__":
    main()
    print("real-Git source checks passed")
