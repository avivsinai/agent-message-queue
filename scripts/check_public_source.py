#!/usr/bin/env python3
"""Local pre-push source check. No repository data leaves this machine."""

from __future__ import annotations

import email.utils
import getpass
import os
from pathlib import Path
import subprocess
import sys


def _git(*args: str, allow_missing: bool = False) -> str:
    try:
        result = subprocess.run(
            ["git", *args], check=False, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            text=True, encoding="utf-8", errors="replace", env={**os.environ, "GIT_OPTIONAL_LOCKS": "0"},
        )
    except OSError as error:
        raise RuntimeError(f"cannot run git: {error.strerror or 'execution failed'}") from error
    if result.returncode:
        if allow_missing and result.returncode == 1 and not result.stdout and not result.stderr:
            return ""
        detail = result.stderr.strip().splitlines()[0] if result.stderr.strip() else "unknown error"
        raise RuntimeError(f"git {args[0]} failed: {detail}")
    return result.stdout


def load_config() -> tuple[list[str], list[str]]:
    """Read local deny lists from Git config, shared by every worktree."""
    terms, domains = [], []
    for key, values in (("amq.publicSource.privateTerm", terms), ("amq.publicSource.workDomain", domains)):
        raw = _git("config", "--get-all", key, allow_missing=True)
        for value in raw.splitlines():
            if not value.strip():
                raise ValueError(f"{key} must not be empty")
            values.append(value.casefold())
    return terms, domains


def private_home_paths() -> list[str]:
    """Match only this user's actual home and login, not generic example paths."""
    try:
        login = getpass.getuser()
    except (ImportError, KeyError, OSError):
        login = ""
    paths = []
    if login:
        paths.extend((f"/users/{login}/", f"/home/{login}/", f"\\users\\{login}\\"))
    try:
        home = str(Path.home().resolve())
        if home and home != "/":
            paths.append(home.rstrip("/\\") + "/")
    except (OSError, RuntimeError):
        pass
    return list(dict.fromkeys(path.casefold() for path in paths))


def work_address(address: str, work_domains: list[str]) -> bool:
    if address.count("@") != 1 or not address.partition("@")[0]:
        return True
    domain = address.rpartition("@")[2].casefold()
    return any(domain == blocked or domain.endswith("." + blocked) for blocked in work_domains)


def scan_commit(record: str, work_domains: list[str], private_terms: list[str]) -> list[str]:
    fields = record.split("\x00")
    if len(fields) != 6 or not fields[0] or not fields[5]:
        return ["git log returned a malformed commit record"]
    commit, _author, author, _committer, committer, _message = fields
    errors = []
    for role, address in (("author", author), ("committer", committer)):
        if work_address(address, work_domains):
            errors.append(f"commit {commit[:12]}: {role} address has a configured work domain or is malformed: {address}")
    return errors


def scan_addresses(message: str, *, commit: str, work_domains: list[str]) -> list[str]:
    errors = []
    for number, line in enumerate(message.splitlines(), start=1):
        if not line.casefold().startswith("co-authored-by:"):
            continue
        value = line.partition(":")[2].strip()
        _display, address = email.utils.parseaddr(value)
        if work_address(address, work_domains):
            errors.append(
                f"commit {commit[:12]} message line {number}: "
                f"Co-authored-by address has a configured work domain or is malformed: {address or '(missing)'}"
            )
    return errors


def scan_patch(text: str, *, label: str, private_paths: list[str], private_terms: list[str]) -> list[str]:
    """Scan added lines only, excluding diff headers; show file and new line."""
    errors, path, new_line = [], "(unknown)", 0
    for line in text.splitlines():
        if line.startswith("+++ "):
            name = line[4:].split("\t", 1)[0]
            path = name[2:] if name.startswith("b/") else name
            continue
        if line.startswith("@@ "):
            try:
                new_line = int(line.split("+", 1)[1].split(",", 1)[0].split(" ", 1)[0])
            except (IndexError, ValueError):
                new_line = 0
            continue
        if not line.startswith("+") or line.startswith("+++"):
            continue
        folded = line.casefold()
        for pattern, description in ((private_paths, "personal home path"), (private_terms, "configured private term")):
            if any(term in folded for term in pattern):
                errors.append(f"{label}: {path}:{new_line}: {description}")
        new_line += 1
    return errors


def main() -> int:
    try:
        private_terms, work_domains = load_config()
        paths = private_home_paths()
        errors = scan_patch(
            _git("diff", "--cached", "--no-color", "--no-ext-diff", "--unified=0", "--"),
            label="staged diff", private_paths=paths, private_terms=private_terms,
        )
        records = _git("log", "--format=%H%x00%an%x00%ae%x00%cn%x00%ce%x00%B%x1e", "HEAD", "--not", "--remotes")
        commits = [record for record in records.split("\x1e\n") if record]
        for record in commits:
            commit = record.split("\x00", 1)[0]
            message = record.split("\x00", 4)[4]
            errors.extend(scan_commit(record, work_domains, private_terms))
            errors.extend(scan_addresses(message, commit=commit, work_domains=work_domains))
            errors.extend(scan_patch(
                _git("show", "--format=", "--no-color", "--no-ext-diff", "--unified=0", "--no-renames", commit, "--"),
                label=f"commit {commit[:12]}", private_paths=paths, private_terms=private_terms,
            ))
            for number, line in enumerate(message.splitlines(), start=1):
                folded = line.casefold()
                if any(path in folded for path in paths):
                    errors.append(f"commit {commit[:12]} message line {number}: personal home path")
                if any(term in folded for term in private_terms):
                    errors.append(f"commit {commit[:12]} message line {number}: configured private term")
    except (RuntimeError, ValueError) as error:
        print(f"public-source-check: FAIL {error}", file=sys.stderr)
        return 1
    if errors:
        for error in errors:
            print(f"public-source-check: FAIL {error}", file=sys.stderr)
        return 1
    print("public-source-check: PASS")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
