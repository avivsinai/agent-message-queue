#!/usr/bin/env python3
"""Real-Git regressions for the staged, merge and committed-history checks."""
import os
import pathlib
import subprocess
import sys
import tempfile


def isolated_env(home: str, login: str) -> dict[str, str]:
    env = {key: value for key, value in os.environ.items() if not key.startswith("GIT_") and key != "XDG_CONFIG_HOME"}
    return {**env, "HOME": home, "LOGNAME": login, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull}


def git(root: pathlib.Path, *args: str) -> str:
    return subprocess.run(["git", *args], cwd=root, env=isolated_env(str(root), "example"), check=True, text=True, stdout=subprocess.PIPE).stdout


def check(work: pathlib.Path, checker: pathlib.Path) -> subprocess.CompletedProcess:
    return subprocess.run([sys.executable, str(checker)], cwd=work, env=isolated_env("/Users/exaé", "exaé"), text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)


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
        assert check(work, checker).returncode != 0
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
        git(work, "commit", "-qm", "rename to a private path")
        assert check(work, checker).returncode != 0
        git(work, "reset", "-q", "--hard", "HEAD^")

        # r7 P2: an actual signature cannot displace the parser's patch marker.
        signer = root / "signer"
        signer.write_text("#!/bin/sh\ncase \"$*\" in\n*--verify*) echo 'gpg: Good signature' >&2 ;;\n*) cat >/dev/null; printf -- '-----BEGIN PGP SIGNATURE-----\\n\\nx\\n-----END PGP SIGNATURE-----\\n'; printf '\\n[GNUPG:] SIG_CREATED \\n' >&2 ;;\nesac\n")
        signer.chmod(0o700)
        git(work, "config", "gpg.program", str(signer))
        git(work, "commit", "-q", "--allow-empty", "-S", "-m", "signed")
        git(work, "config", "log.showSignature", "true")
        result = check(work, checker)
        assert result.returncode == 0, result.stdout + result.stderr
        git(work, "config", "--unset", "log.showSignature")

        git(work, "checkout", "-qb", "side")
        (work / "base.txt").write_text("side\n")
        git(work, "add", "base.txt")
        git(work, "commit", "-qm", "side")
        git(work, "checkout", "-q", "main")
        (work / "base.txt").write_text("main\n")
        git(work, "add", "base.txt")
        git(work, "commit", "-qm", "main")
        subprocess.run(["git", "merge", "--no-ff", "side"], cwd=work, env=isolated_env(str(root), "example"), check=False, stdout=subprocess.PIPE)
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
    # r6 P2: inherited repository variables must not redirect fixture writes.
    os.environ["GIT_DIR"] = "/nonexistent/outside-repository.git"
    main()
    print("real-Git source checks passed")
