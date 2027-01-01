#!/usr/bin/env bash
# Negative proof: a wrong Grok skill symlink must fail the checker.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SCRIPT="$ROOT/scripts/check-skills.sh"
FIX="$(mktemp -d "${TMPDIR:-/tmp}/amq-check-skills.XXXXXX")"
cleanup() { rm -rf "$FIX"; }
trap cleanup EXIT INT TERM

SKILLS=(amq-cli amq-spec amq-remote amq-board amq-hosts amq-door amq-lead amq-builder amq-reviewer amq-quality-audit amq-quality-tuner)

mkdir -p "$FIX/.claude/skills" "$FIX/.agents/skills" "$FIX/.grok/skills"
for skill in "${SKILLS[@]}"; do
	mkdir -p "$FIX/plugins/amq-cli/skills/$skill"
	printf -- '---\nname: %s\ndescription: %s\n---\n' "$skill" "$skill" >"$FIX/plugins/amq-cli/skills/$skill/SKILL.md"
done
ln -s plugins/amq-cli/skills "$FIX/skills"

for dest in .claude .agents .grok; do
	for skill in "${SKILLS[@]}"; do
		ln -s "../../skills/$skill" "$FIX/$dest/skills/$skill"
	done
done

if ! (cd "$FIX" && bash "$SCRIPT" >/dev/null); then
	echo "FAIL: valid skill tree was rejected" >&2
	exit 1
fi

# PR #1548 review: a missing canonical skill passed through a valid link.
mv "$FIX/plugins/amq-cli/skills/amq-lead/SKILL.md" "$FIX/lead.md"
if (cd "$FIX" && bash "$SCRIPT" >/dev/null 2>&1); then
	echo "FAIL: missing canonical SKILL.md passed" >&2
	exit 1
fi
mv "$FIX/lead.md" "$FIX/plugins/amq-cli/skills/amq-lead/SKILL.md"

rm -f "$FIX/.grok/skills/amq-cli"
ln -s ../../skills/not-amq-cli "$FIX/.grok/skills/amq-cli"
if (cd "$FIX" && bash "$SCRIPT" >/dev/null 2>&1); then
	echo "FAIL: bad grok symlink passed; checker fails open" >&2
	exit 1
fi

echo "✓ check-skills fails closed on a bad grok symlink"
