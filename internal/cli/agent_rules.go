package cli

// agentRule is one group of the rules an agent needs to use amq. amq --help
// prints every group; a command's --help prints the group that tells an agent
// when or how to run it. The title is a heading of skills/amq-cli/SKILL.md and
// each line is a sentence of that section, so the help and the skill say the
// same thing (TestAgentRulesMatchSkill checks it).
type agentRule struct {
	title string
	lines []string
}

// agentRuleCLIOnly is the first rule of skills/amq-cli/SKILL.md.
const agentRuleCLIOnly = "Use the amq CLI for all queue operations; never edit Maildir files directly."

var (
	agentRuleStart = agentRule{"Start in the right context", []string{
		"Use the first case that applies:",
		"AM_ME is set (amq coop exec or amq launch): run bare amq commands.",
		"Do not override --me, reconstruct the root, or run amq env --me.",
		`Claude Code or Codex chat without AM_ME, on macOS and Linux: run amq coop join once (add --me "<handle>" if named or taken; rejoin after /clear).`,
		"Do not use amq env export here (shell exports do not persist across calls).",
		"Any other shell: export full context first:",
		`amq_context="$(amq env --me "<handle>" --export)" && eval "$amq_context" && amq drain --for-turn`,
		"Add --session <name> for a named session.",
		"Route deliberately with --session or --project; never point a participating command at another queue via raw --root.",
	}}
	agentRuleReceive = agentRule{"Receive under a live wake", []string{
		"When a live injecting wake, wait hook, or attended seat is active (amq wake check --me <handle> --json), run amq drain --for-turn on each doorbell (and once early in any running turn) and act on actionable mail.",
		"When it reports remaining actionable mail, run it again; passive leftovers alone need no drain or turn.",
		"Never run amq monitor, sleep-poll, or a blocking user-prompt tool under a live injecting wake, wait hook, or attended seat.",
		"End the turn when work finishes; do not start or hold a turn for passive mail.",
	}}
	agentRuleSend = agentRule{"Send useful handoffs", []string{
		"A request (todo, question, review_request) must state the wanted outcome, done check, scope boundary, expected time, and output location.",
		"Send actionable work with --notify wake, routine FYIs with --notify passive, and availability with amq presence set.",
		`Send no pure acknowledgements ("started", "got it"). Silence is normal.`,
		"Reply to todo defaults to --kind status (--kind todo opens a new request).",
		"Will the receiver do something now? yes: wake, no: passive.",
		"A non-urgent reply --labels done becomes passive; any other status without an explicit --notify is refused (exit 2), so always pass --notify wake or --notify passive.",
	}}
	agentRules = []agentRule{agentRuleStart, agentRuleReceive, agentRuleSend}
)

// agentRuleLines renders rule groups for an "Agent rules:" help block.
func agentRuleLines(rules ...agentRule) []string {
	var lines []string
	for _, rule := range rules {
		lines = append(lines, "  "+rule.title+":")
		for _, line := range rule.lines {
			lines = append(lines, "    "+line)
		}
	}
	return lines
}

// withAgentRule adds one rule group after a command's usage notes.
func withAgentRule(rule agentRule, notes ...string) []string {
	return append(append(notes, "", "Agent rules:"), agentRuleLines(rule)...)
}
