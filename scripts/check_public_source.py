#!/usr/bin/env python3
"""Check public Git changes without sending repository data to a service."""

from __future__ import annotations

import email.utils
import json
import os
from pathlib import Path
import subprocess
import sys

from check_pr_title import HOME_PATH_PATTERN


CONFIG_PATH = Path(".amq/public-source-hygiene.json")
PUBLIC_EMAIL_DOMAINS = frozenset({
    "gmail.com",
    "hotmail.com",
    "icloud.com",
    "outlook.com",
    "proton.me",
    "protonmail.com",
    "yahoo.com",
})
NOREPLY_DOMAIN = "users.noreply.github.com"


def _location(kind: str, commit: str, line: int) -> str:
    if kind == "staged diff":
        return f"staged diff line {line}"
    return f"commit {commit[:12]} message line {line}"


def scan_text(text: str, *, kind: str, commit: str = "", private_terms: list[str]) -> list[str]:
    """Scan added diff lines, or every line of one commit message."""
    errors = []
    for number, line in enumerate(text.splitlines(), start=1):
        if kind == "staged diff" and not line.startswith("+"):
            continue
        where = _location(kind, commit, number)
        if HOME_PATH_PATTERN.search(line):
            errors.append(f"{where}: personal home path")
        if any(term in line for term in private_terms):
            errors.append(f"{where}: configured site-private term")
    return errors


def public_email(address: str, extra_domains: set[str]) -> bool:
    domain = address.rpartition("@")[2].lower()
    return bool(domain) and (domain == NOREPLY_DOMAIN or domain in PUBLIC_EMAIL_DOMAINS or domain in extra_domains)


def scan_commit(record: str, extra_domains: set[str], private_terms: list[str]) -> list[str]:
    """Check one NUL-delimited commit id, author name/address and message."""
    fields = record.split("\x00")
    if len(fields) != 4 or not fields[0] or not fields[3]:
        return ["git log returned a malformed commit record"]
    commit, _name, address, message = fields
    errors = [] if public_email(address, extra_domains) else [
        f"commit {commit[:12]}: author address is not public or GitHub noreply: {address}"
    ]
    errors.extend(scan_text(message, kind="commit", commit=commit, private_terms=private_terms))
    for number, line in enumerate(message.splitlines(), start=1):
        if not line.lower().startswith("co-authored-by:"):
            continue
        _display, coauthor = email.utils.parseaddr(line.partition(":")[2])
        if not coauthor or not public_email(coauthor, extra_domains):
            errors.append(
                f"commit {commit[:12]} message line {number}: "
                f"Co-authored-by address is not public or GitHub noreply: {coauthor or '(missing)'}"
            )
    return errors


def load_config(path: Path = CONFIG_PATH) -> tuple[list[str], set[str]]:
    """Return literal private terms and extra public mail domains."""
    try:
        raw = path.read_text(encoding="utf-8")
    except FileNotFoundError:
        return [], set()
    except OSError as error:
        raise ValueError(f"cannot read {path}: {error.strerror or 'read failed'}") from error
    try:
        config = json.loads(raw)
        if not isinstance(config, dict) or set(config) - {"private_terms", "public_email_domains"}:
            raise ValueError("expected an object with only private_terms and public_email_domains")
        terms = config.get("private_terms", [])
        domains = config.get("public_email_domains", [])
        if not isinstance(terms, list) or any(not isinstance(term, str) or not term.strip() for term in terms):
            raise ValueError("private_terms must contain only non-empty strings")
        if not isinstance(domains, list) or any(
            not isinstance(domain, str) or not domain or domain != domain.lower()
            or "@" in domain or "/" in domain or any(char.isspace() for char in domain)
            for domain in domains
        ):
            raise ValueError("public_email_domains must contain only lowercase domain names")
        return terms, set(domains)
    except (json.JSONDecodeError, ValueError) as error:
        raise ValueError(f"malformed {path}: {error}") from error


def _git(*args: str) -> str:
    try:
        result = subprocess.run(
            ["git", *args], check=False, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            text=True, encoding="utf-8", errors="replace", env={**os.environ, "GIT_OPTIONAL_LOCKS": "0"},
        )
    except OSError as error:
        raise RuntimeError(f"cannot run git: {error.strerror or 'execution failed'}") from error
    if result.returncode:
        raise RuntimeError(f"git {args[0]} failed: {result.stderr.strip() or 'unknown error'}")
    return result.stdout


def main() -> int:
    try:
        private_terms, extra_domains = load_config()
        errors = scan_text(
            _git("diff", "--cached", "--no-color", "--no-ext-diff", "--unified=0", "--"),
            kind="staged diff", private_terms=private_terms,
        )
        records = _git("log", "--format=%H%x00%an%x00%ae%x00%B%x00", "origin/main..HEAD")
        for record in records.split("\x00\n"):
            if record.strip("\x00\n"):
                errors.extend(scan_commit(record.strip("\x00\n"), extra_domains, private_terms))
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
