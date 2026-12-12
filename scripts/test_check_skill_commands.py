#!/usr/bin/env python3
"""Unit tests for the skill command checker."""

from __future__ import annotations

import importlib.util
from pathlib import Path


SCRIPT = Path(__file__).with_name("check-skill-commands.py")
SPEC = importlib.util.spec_from_file_location("check_skill_commands", SCRIPT)
assert SPEC is not None and SPEC.loader is not None
check = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(check)


def catalog(commands: dict[tuple[str, ...], str]) -> check.Catalog:
    return check.Catalog(known=set(commands), help=commands)


def test_markdown_commands_and_agent_separator() -> None:
    text = """\
Use `amq send --to bob --json` and ignore `amq-remote attach --self`.
```sh
amq thread settle \\
  --older-than 1d --dry-run
amq coop exec claude -- --dangerously-skip-permissions
```
| View | `amq-board --view inbox\\|floor --json` |
"""
    refs, errors = check.references_in_text(text, "skills/demo/SKILL.md")
    assert not errors, errors
    by_command = {(ref.command, ref.line): ref for ref in refs}
    send = by_command[("amq send", 1)]
    assert send.flags == ("--to", "--json"), send
    settle = by_command[("amq thread settle", 3)]
    assert settle.flags == ("--older-than", "--dry-run"), settle
    coop = by_command[("amq coop exec", 5)]
    assert coop.flags == (), coop
    board = by_command[("amq-board", 7)]
    assert board.flags == ("--view", "--json"), board
    assert all(ref.binary != "amq-remote" for ref in refs)


def test_command_substitutions_and_following_commands_are_checked() -> None:
    text = '''```sh
amq_context="$(amq env --me "<handle>" --export)" && amq drain --for-turn
setup_preview="$(amq setup --preview --json "${setup_args[@]}")"
```'''
    refs, errors = check.references_in_text(text, "skills/demo/SKILL.md")
    assert not errors, errors
    assert [(ref.command, ref.line) for ref in refs] == [
        ("amq drain", 2),
        ("amq env", 2),
        ("amq setup", 3),
    ]
    assert refs[1].flags == ("--me", "--export")
    assert refs[2].flags == ("--preview", "--json")


def test_alternative_subcommands_are_each_checked() -> None:
    text = "| Work | `amq dispatch assign\\|move --item <id>` |"
    refs, errors = check.references_in_text(text, "skills/demo/SKILL.md")
    assert not errors, errors
    assert [ref.path for ref in refs] == [("dispatch", "assign"), ("dispatch", "move")]


def test_removed_flag_reports_skill_file_and_line() -> None:
    refs, errors = check.references_in_text(
        "intro\n\n`amq send --removed value --json`", "skills/demo/SKILL.md"
    )
    assert not errors, errors
    catalogs = {
        "amq": catalog({(): "", ("send",): "Options:\n  -json\n"}),
        "amq-board": catalog({(): ""}),
    }
    errors = check.check_references(refs, catalogs)
    assert errors == ["skills/demo/SKILL.md:3: amq send: unknown flag --removed"], errors


def test_removed_subcommand_reports_skill_file_and_line() -> None:
    refs, errors = check.references_in_text(
        "```sh\namq wake removed --json\n```", "skills/demo/references/ops.md"
    )
    assert not errors, errors
    catalogs = {"amq": catalog({(): "", ("wake",): ""}), "amq-board": catalog({(): ""})}
    errors = check.check_references(refs, catalogs)
    assert errors == ["skills/demo/references/ops.md:2: amq wake removed: unknown command"]


def test_help_flags_come_from_options_not_prose() -> None:
    text = """\
Usage:
  amq send --body value
Do not confuse this with --removed in prose.
Options:
  -body string
      Body text mentioning --also-not-a-flag
  -json
      Emit JSON
"""
    assert check.help_flags(text) == {"--body", "--json"}


def test_standard_flag_help_and_usage_only_board_root() -> None:
    assert check.help_flags("Usage of amq-board models:\n  -gate string\n  -json\n") == {
        "--gate",
        "--json",
    }
    root = check.Catalog(known={()}, usage={(): "amq-board --task ID --json"})
    assert root.flags(()) == {"--task", "--json", "--help", "-h"}


def test_generic_command_placeholder_is_not_a_root_flag_claim() -> None:
    refs, errors = check.references_in_text(
        "Run `amq <command> --help`.", "skills/amq-cli/SKILL.md"
    )
    assert refs == []
    assert errors == []


def main() -> None:
    tests = [value for name, value in globals().items() if name.startswith("test_")]
    for test in tests:
        test()
    print(f"✓ {len(tests)} skill command checker unit tests pass")


if __name__ == "__main__":
    main()
