#!/usr/bin/env python3
"""Local pre-push source check. No repository data leaves this machine."""

from __future__ import annotations

import getpass
import os
from pathlib import Path
import re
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


def parse_config_values(raw: str, key: str, *, domain: bool) -> list[str]:
    """Parse NUL-delimited Git config values without exposing their contents."""
    values = []
    entries = raw.split("\0")[:-1] if raw else []
    for value in entries:
        value = value.strip().casefold()
        if not value:
            raise ValueError(f"{key} must not be empty")
        if domain and not re.fullmatch(r"(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)*[a-z0-9](?:[a-z0-9-]*[a-z0-9])?", value):
            raise ValueError(f"{key} must contain a domain, not an address or trailing dot")
        values.append(value)
    return values


def load_config() -> tuple[list[str], list[str]]:
    """Read local deny lists from Git config, shared by every worktree."""
    terms, domains = [], []
    for key, values, domain in (
        ("amq.publicSource.privateTerm", terms, False),
        ("amq.publicSource.workDomain", domains, True),
    ):
        raw = _git("config", "-z", "--get-all", key, allow_missing=True)
        values.extend(parse_config_values(raw, key, domain=domain))
    return terms, domains


def private_home_paths(home: str, resolved_home: str, login: str) -> list[str]:
    """Match only this user's actual home and login, not generic example paths."""
    if not login or login.casefold() == "root":
        return []
    candidates = {f"/Users/{login}", f"/home/{login}"}
    for value in (home, resolved_home):
        value = value.rstrip("/\\")
        if value and value.casefold() not in ("/", "/root", "c:\\", "c:/"):
            candidates.add(value)
    paths = []
    for candidate in candidates:
        normalized = re.sub(r"\\+", "/", candidate).rstrip("/").casefold()
        if normalized:
            paths.append(re.escape(normalized) + r"(?![a-z0-9._-])")
    return sorted(set(paths))


def local_home_paths() -> list[str]:
    try:
        login = getpass.getuser()
    except (ImportError, KeyError, OSError):
        login = ""
    try:
        home = str(Path.home())
        resolved = str(Path.home().resolve())
    except (OSError, RuntimeError):
        home = resolved = ""
    return private_home_paths(home, resolved, login)


def work_address_reason(value: str, work_domains: list[str]) -> str:
    """Return one safe reason for an address that must not be published."""
    value = value.strip()
    if value.count("<") > 1 or value.count(">") > 1 or value.count("@") > 1:
        return "contains more than one address or is malformed"
    match = re.fullmatch(r"\s*(.*?)\s*<([^<>]+)>\s*", value)
    address = match.group(2).strip() if match else value
    address = address.removesuffix(".")
    if address.count("@") > 1 or (not match and ("<" in address or ">" in address)):
        return "contains more than one address or is malformed"
    if address.count("@") != 1 or not address.partition("@")[0] or not address.rpartition("@")[2]:
        return "is malformed"
    domain = address.rpartition("@")[2].casefold()
    if any(domain == blocked or domain.endswith("." + blocked) for blocked in work_domains):
        return "has a configured work domain"
    return ""


def scan_commit(record: str, work_domains: list[str], private_terms: list[str]) -> list[str]:
    fields = record.split("\x00")
    if len(fields) != 6 or not fields[0]:
        return ["git log returned a malformed commit record"]
    commit, author_name, author, committer_name, committer, _message = fields
    errors = []
    for role, name, address in (("author", author_name, author), ("committer", committer_name, committer)):
        reason = work_address_reason(address, work_domains)
        if reason:
            errors.append(f"commit {commit[:12]}: {role} address {reason}: {address}")
        for name_role, value in ((f"{role} name", name),):
            if any(term in value.casefold() for term in private_terms):
                errors.append(f"commit {commit[:12]}: {name_role} contains a configured private term")
    return errors


def scan_addresses(message: str, *, commit: str, work_domains: list[str]) -> list[str]:
    errors = []
    for number, line in enumerate(message.splitlines(), start=1):
        match = re.match(r"\s*co-authored-by\s*:\s*(.*)", line, flags=re.IGNORECASE)
        if match is None:
            continue
        value = match.group(1)
        reason = work_address_reason(value, work_domains)
        if reason:
            errors.append(f"commit {commit[:12]} message line {number}: Co-authored-by address {reason}")
    return errors


def scan_text(text: str, *, label: str, private_paths: list[str], private_terms: list[str]) -> list[str]:
    errors = []
    for number, line in enumerate(text.splitlines(), start=1):
        folded = re.sub(r"\\+", "/", line.casefold())
        if any(re.search(path, folded) for path in private_paths):
            errors.append(f"{label} line {number}: personal home path")
        if any(term in folded for term in private_terms):
            errors.append(f"{label} line {number}: configured private term")
    return errors


def scan_patch(text: str, *, label: str, private_paths: list[str], private_terms: list[str]) -> list[str]:
    """Scan added lines only; recognize file headers only before the first hunk."""
    errors, path, new_line = [], "(unknown)", 0
    in_header = False
    for line in text.splitlines():
        if line.startswith(("diff --git ", "diff --cc ")):
            path, new_line, in_header = "(unknown)", 0, True
            continue
        if in_header and line.startswith("+++ "):
            name = line[4:].split("\t", 1)[0]
            path = name[2:] if name.startswith("b/") else name
            continue
        if line.startswith(("@@ ", "@@@ ")):
            in_header = False
            try:
                new_line = int(line.split("+", 1)[1].split(",", 1)[0].split(" ", 1)[0])
            except (IndexError, ValueError):
                new_line = 0
            continue
        if not line.startswith("+") or in_header:
            continue
        folded = re.sub(r"\\+", "/", line.casefold())
        if any(re.search(pattern, folded) for pattern in private_paths):
            errors.append(f"{label}: {path}:{new_line}: personal home path")
        if any(term in folded for term in private_terms):
            errors.append(f"{label}: {path}:{new_line}: configured private term")
        new_line += 1
    return errors


def main() -> int:
    try:
        if not _git("for-each-ref", "--format=%(refname)", "refs/remotes/").strip():
            raise RuntimeError("no remote-tracking refs; cannot bound the range")
        private_terms, work_domains = load_config()
        paths = local_home_paths()
        errors = scan_patch(
            _git("diff", "--cached", "--no-color", "--no-ext-diff", "--unified=0", "--"),
            label="staged diff", private_paths=paths, private_terms=private_terms,
        )
        output = _git(
            "log", "-p", "--no-color", "--no-ext-diff", "--unified=0", "--no-renames",
            "--format=format:AMQ-COMMIT%x00%H%x00%an%x00%ae%x00%cn%x00%ce%x00%B%x00AMQ-PATCH",
            "HEAD", "--not", "--remotes",
        )
        for section in output.split("AMQ-COMMIT\x00"):
            if not section:
                continue
            record, separator, patch = section.partition("\x00AMQ-PATCH")
            if not separator:
                raise RuntimeError("git log returned a commit without its patch marker")
            errors.extend(scan_commit(record, work_domains, private_terms))
            fields = record.split("\x00")
            if len(fields) == 6:
                commit, message = fields[0], fields[5]
                errors.extend(scan_addresses(message, commit=commit, work_domains=work_domains))
                errors.extend(scan_text(
                    message, label=f"commit {commit[:12]} message",
                    private_paths=paths, private_terms=private_terms,
                ))
                errors.extend(scan_patch(
                    patch, label=f"commit {commit[:12]}",
                    private_paths=paths, private_terms=private_terms,
                ))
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
