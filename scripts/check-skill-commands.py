#!/usr/bin/env python3
"""Check commands in skills against the real AMQ CLI help."""

from __future__ import annotations

import argparse
import importlib.util
from itertools import takewhile
import re
import shlex
import subprocess
import sys
import tempfile
from dataclasses import dataclass, field
from pathlib import Path
from typing import Callable, Iterable


GENERATOR_PATH = Path(__file__).with_name("generate-cli-docs.py")
SPEC = importlib.util.spec_from_file_location("generate_cli_docs", GENERATOR_PATH)
assert SPEC is not None and SPEC.loader is not None
generator = importlib.util.module_from_spec(SPEC)
sys.modules[SPEC.name] = generator
SPEC.loader.exec_module(generator)

BINARIES = {"amq", "amq-board"}
COMMAND = re.compile(r"[a-z][a-z0-9-]*(?:\|[a-z][a-z0-9-]*)*")
LONG_FLAG = re.compile(r"(?<![A-Za-z0-9_])--([A-Za-z][A-Za-z0-9-]*)")
SHORT_FLAG = re.compile(r"(?<![A-Za-z0-9_-])-([A-Za-z])(?![A-Za-z0-9_-])")
HELP_FLAG = re.compile(r"^\s+(-{1,2}[A-Za-z][A-Za-z0-9-]*)(?:\s|$)")
SHELL_SEPARATOR = {";", "&", "&&", "|", "||", "<", ">", ">>", "2>", "2>&1"}


@dataclass(frozen=True)
class Reference:
    binary: str
    path: tuple[str, ...]
    flags: tuple[str, ...]
    file: str
    line: int

    @property
    def command(self) -> str:
        return " ".join((self.binary, *self.path))

    @property
    def listing(self) -> str:
        suffix = " " + " ".join(self.flags) if self.flags else ""
        return f"{self.file}:{self.line}: {self.command}{suffix}"


@dataclass
class Catalog:
    """Known command paths and their source-backed help or usage text."""

    known: set[tuple[str, ...]]
    help: dict[tuple[str, ...], str] = field(default_factory=dict)
    usage: dict[tuple[str, ...], str] = field(default_factory=dict)
    loader: Callable[[tuple[str, ...]], str] | None = None
    _flags: dict[tuple[str, ...], set[str]] = field(default_factory=dict)

    def resolve(self, path: tuple[str, ...]) -> tuple[tuple[str, ...], bool]:
        prefix = ()
        for name in path:
            if (*prefix, name) not in self.known:
                return prefix, not any(item[:-1] == prefix for item in self.known if item)
            prefix = (*prefix, name)
        return prefix, True

    def flags(self, path: tuple[str, ...]) -> set[str]:
        if path not in self._flags:
            if path in self.help:
                flags = help_flags(self.help[path])
            elif self.loader is not None and path:
                text = self.loader(path)
                self.help[path] = text
                flags = help_flags(text)
            else:
                flags = set(LONG_FLAG.findall(self.usage.get(path, "")))
                flags = {"--" + name for name in flags}
            flags.update({"--help", "-h"})
            self._flags[path] = flags
        return self._flags[path]


def markdown_snippets(text: str) -> Iterable[tuple[int, str]]:
    """Yield inline code and shell lines, joining shell continuations."""
    fence = ""
    pending = ""
    pending_line = 0
    paragraph: list[tuple[int, str]] = []

    def inline_code() -> Iterable[tuple[int, str]]:
        if not paragraph:
            return
        start = paragraph[0][0]
        joined = "\n".join(line for _, line in paragraph)
        for match in re.finditer(r"`([^`]+)`", joined):
            line = start + joined[: match.start()].count("\n")
            yield line, match.group(1)

    for number, line in enumerate(text.splitlines(), 1):
        marker = re.match(r"^\s*(`{3,}|~{3,})", line)
        if marker:
            yield from inline_code()
            paragraph = []
            marker_text = marker.group(1)
            if not fence:
                fence = marker_text[0]
            elif marker_text[0] == fence:
                if pending:
                    yield pending_line, pending
                    pending = ""
                fence = ""
            continue
        if fence:
            if not pending:
                pending_line = number
                pending = line
            else:
                pending += line
            if pending.rstrip().endswith("\\"):
                pending = pending.rstrip()[:-1] + " "
            else:
                yield pending_line, pending
                pending = ""
            continue
        if not line.strip():
            yield from inline_code()
            paragraph = []
        else:
            paragraph.append((number, line))
    yield from inline_code()


def token_flags(tokens: Iterable[str]) -> tuple[str, ...]:
    flags: list[str] = []
    for token in tokens:
        flags.extend("--" + name for name in LONG_FLAG.findall(token))
        flags.extend("-" + name for name in SHORT_FLAG.findall(token))
    return tuple(dict.fromkeys(flags))


def references_in_text(text: str, filename: str) -> tuple[list[Reference], list[str]]:
    refs: list[Reference] = []
    errors: list[str] = []
    for line, snippet in markdown_snippets(text):
        # shlex keeps a quoted command substitution in one token. Parse its
        # command separately as well as the surrounding shell line.
        parts = [snippet]
        parts.extend(re.findall(r"\$\(\s*(amq(?:-board)?\b[^)]*)\)", snippet))
        for part in parts:
            try:
                tokens = shlex.split(part, comments=False, posix=True)
                for index, token in enumerate(tokens):
                    if token.startswith("#"):
                        tokens = tokens[:index]
                        break
            except ValueError as exc:
                if re.search(r"(?:^|\s)amq(?:-board)?(?:\s|$)", part):
                    errors.append(f"{filename}:{line}: cannot parse command: {exc}")
                continue
            for index, token in enumerate(tokens):
                if token not in BINARIES:
                    continue
                args = tokens[index + 1 :]
                for separator in (*SHELL_SEPARATOR, "--"):
                    if separator in args:
                        args = args[: args.index(separator)]
                flags = token_flags(args)
                if args and args[0].startswith("<"):
                    continue
                words = list(takewhile(lambda word: COMMAND.fullmatch(word), args))
                alternatives = [word.split("|") for word in words]
                paths = [()]
                for choices in alternatives:
                    paths = [path + (choice,) for path in paths for choice in choices]
                for path in paths:
                    refs.append(Reference(token, path, flags, filename, line))
    return refs, errors


def skill_references(root: Path) -> tuple[list[Reference], list[str]]:
    refs: list[Reference] = []
    errors: list[str] = []
    skills_dir = root / "plugins" / "amq-cli" / "skills"
    if not skills_dir.is_dir():
        skills_dir = root / "skills"
    for path in sorted(skills_dir.rglob("*.md")):
        filename = path.relative_to(root).as_posix()
        found, problems = references_in_text(path.read_text(encoding="utf-8"), filename)
        refs.extend(found)
        errors.extend(problems)
    if not refs:
        errors.append("skills/**/*.md contains no amq or amq-board commands")
    return refs, errors


def help_flags(text: str) -> set[str]:
    """Read flag names from flag.FlagSet or a Usage block, never from prose."""
    flags: set[str] = set()
    option_section = False
    lines = text.splitlines()
    has_option_section = any(
        line.strip() in {"Options:", "Global options:"} for line in lines
    )
    if not has_option_section:
        usage = False
        for line in lines:
            marker = re.match(r"^\s*Usage:\s*(.*)$", line)
            if marker:
                usage = True
                flags.update("--" + name for name in LONG_FLAG.findall(marker.group(1)))
                continue
            if usage and not line.strip():
                usage = False
                continue
            if usage and line[:1].isspace():
                flags.update("--" + name for name in LONG_FLAG.findall(line))
            elif usage:
                usage = False
    for line in lines:
        if line.strip() in {"Options:", "Global options:"}:
            option_section = True
            continue
        if option_section and line and not line[0].isspace():
            option_section = False
        if (option_section or not has_option_section) and (match := HELP_FLAG.match(line)):
            name = match.group(1).lstrip("-")
            flags.add("-" + name if len(name) == 1 else "--" + name)
    return flags


def amq_catalog(binary: Path) -> Catalog:
    commands = generator.collect(binary)
    return Catalog(
        known={path for path, _ in commands},
        help={path: text for path, text in commands},
    )


def board_catalog(binary: Path, home: Path) -> Catalog:
    root_help = generator.command_help(binary, (), home)
    known: set[tuple[str, ...]] = {()}
    usage: dict[tuple[str, ...], list[str]] = {}
    for line in root_help.splitlines():
        match = re.match(r"^\s*(?:Usage:\s+)?amq-board(?:\s+(.*?))?\s*$", line)
        if not match:
            continue
        tokens = shlex.split(match.group(1) or "")
        if not tokens or not COMMAND.fullmatch(tokens[0]):
            usage.setdefault((), []).append(line)
            continue
        tops = tokens[0].split("|")
        children = tokens[1].split("|") if len(tokens) > 1 and COMMAND.fullmatch(tokens[1]) else []
        for top in tops:
            known.add((top,))
            usage.setdefault((top,), []).append(line)
            for child in children:
                path = (top, child)
                known.add(path)
                usage.setdefault(path, []).append(line)
    return Catalog(
        known=known,
        usage={path: "\n".join(lines) for path, lines in usage.items()},
        loader=lambda path: generator.command_help(binary, path, home),
    )


def check_references(
    refs: Iterable[Reference],
    catalogs: dict[str, Catalog],
    amq_root_flag: Callable[[str], bool] | None = None,
) -> list[str]:
    errors: list[str] = []
    for ref in refs:
        catalog = catalogs[ref.binary]
        path, valid = catalog.resolve(ref.path)
        if not valid:
            errors.append(f"{ref.file}:{ref.line}: {ref.command}: unknown command")
            continue
        try:
            flags = catalog.flags(path)
        except (OSError, RuntimeError, subprocess.SubprocessError) as exc:
            errors.append(f"{ref.file}:{ref.line}: {ref.command} --help failed: {exc}")
            continue
        for flag in ref.flags:
            if flag in flags:
                continue
            if ref.binary == "amq" and not path and amq_root_flag and amq_root_flag(flag):
                continue
            errors.append(f"{ref.file}:{ref.line}: {ref.command}: unknown flag {flag}")
    return errors


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", type=Path, required=True)
    parser.add_argument("--amq", type=Path, required=True)
    parser.add_argument("--amq-board", type=Path, required=True)
    parser.add_argument("--list", action="store_true", help="list every checked reference")
    args = parser.parse_args()
    root = args.root.resolve()
    refs, errors = skill_references(root)
    with tempfile.TemporaryDirectory(prefix="amq-skill-commands-") as temp:
        home = Path(temp)
        catalogs = {
            "amq": amq_catalog(args.amq.resolve()),
            "amq-board": board_catalog(args.amq_board.resolve(), home),
        }
        root_flags: dict[str, bool] = {}

        def probe_root_flag(flag: str) -> bool:
            if flag not in root_flags:
                try:
                    generator.command_help(args.amq.resolve(), (flag,), home)
                    root_flags[flag] = True
                except (OSError, RuntimeError, subprocess.SubprocessError):
                    root_flags[flag] = False
            return root_flags[flag]

        errors.extend(check_references(refs, catalogs, probe_root_flag))
    if args.list:
        for ref in refs:
            print(ref.listing)
    for error in errors:
        print(error)
    if errors:
        return 1
    print(f"✓ {len(refs)} skill command references match the built CLIs")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
