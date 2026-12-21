#!/usr/bin/env python3
"""One real-Git regression for merge scanning; run only by this test."""
import os
import pathlib
import subprocess
import sys
import tempfile


def git(root: pathlib.Path, *args: str) -> str:
    env = {**os.environ, "GIT_CONFIG_NOSYSTEM": "1", "HOME": str(root)}
    return subprocess.run(["git", *args], cwd=root, env=env, check=True, text=True, stdout=subprocess.PIPE).stdout


def main() -> None:
    with tempfile.TemporaryDirectory(prefix="amq-public-source-", dir=os.environ.get("AMQ_SCRATCH")) as name:
        root = pathlib.Path(name)
        origin = root / "origin.git"
        work = root / "work"
        work.mkdir()
        git(root, "init", "--bare", str(origin))
        git(work, "init", "-q")
        git(work, "config", "user.name", "Outside")
        git(work, "config", "user.email", "outside@qq.com")
        git(work, "remote", "add", "origin", str(origin))
        (work / "base.txt").write_text("base\n")
        git(work, "add", "base.txt")
        git(work, "commit", "-qm", "base")
        git(work, "push", "-q", "origin", "HEAD:main")
        git(work, "checkout", "-qb", "side")
        (work / "base.txt").write_text("side\n")
        git(work, "add", "base.txt")
        git(work, "commit", "-qm", "side")
        git(work, "checkout", "-q", "main")
        (work / "base.txt").write_text("main\n")
        git(work, "add", "base.txt")
        git(work, "commit", "-qm", "main")
        subprocess.run(["git", "merge", "--no-ff", "side"], cwd=work, check=False, stdout=subprocess.PIPE)
        (work / "base.txt").write_text("/Users/example/private\n")
        git(work, "add", "base.txt")
        git(work, "commit", "-qm", "merge private fixture")
        checker = pathlib.Path(__file__).with_name("check_public_source.py")
        env = {**os.environ, "HOME": "/Users/example", "GIT_CONFIG_NOSYSTEM": "1"}
        result = subprocess.run([sys.executable, str(checker)], cwd=work, env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        assert result.returncode != 0, result.stdout + result.stderr
        assert "personal home path" in result.stderr, result.stderr
        git(work, "push", "-q", "origin", "HEAD:main")
        result = subprocess.run([sys.executable, str(checker)], cwd=work, env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        assert result.returncode == 0, result.stdout + result.stderr


if __name__ == "__main__":
    main()
    print("real-Git merge check passed")
