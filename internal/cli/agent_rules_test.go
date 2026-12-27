package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The help prints rules copied from skills/amq-cli/SKILL.md. Each must stay a
// sentence of its own skill section, so an edit on one side fails until the
// other side says the same.
func TestAgentRulesMatchSkill(t *testing.T) {
	root, err := cliTestRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "skills", "amq-cli", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	skill := strings.NewReplacer("**", "", "`", "").Replace(string(data))
	section := func(heading string) string {
		_, body, ok := strings.Cut(skill, "\n"+heading+"\n")
		if !ok {
			t.Fatalf("skill has no %q heading", heading)
		}
		body, _, _ = strings.Cut(body, "\n## ")
		return body
	}
	if !strings.Contains(section("# AMQ CLI"), agentRuleCLIOnly) {
		t.Errorf("skill introduction lacks %q", agentRuleCLIOnly)
	}
	for _, rule := range agentRules {
		body := section("## " + rule.title)
		for _, line := range rule.lines {
			if !strings.Contains(body, line) {
				t.Errorf("skill section %q lacks %q", rule.title, line)
			}
		}
	}
}

func TestHelpShowsAgentRules(t *testing.T) {
	// Each group keeps the rules an agent with only the binary needs.
	essentials := map[string][]string{
		agentRuleStart.title: {
			"run bare amq commands", "run amq coop join once", `amq env --me "<handle>" --export`,
			// Review finding: PR #2965 review. A shell whose amq env line has no
			// --session sends to the base queue, so a seat in a named session
			// never gets the message.
			"Add --session <name> for a named session.",
		},
		agentRuleReceive.title: {"run amq drain --for-turn on each doorbell", "Never run amq monitor, sleep-poll"},
		agentRuleSend.title:    {"must state the wanted outcome", "--notify wake", "Send no pure acknowledgements", "Reply to todo defaults to --kind status"},
	}
	help := func(run func([]string) error) func() error {
		return func() error { return run([]string{"--help"}) }
	}
	rows := []struct {
		name  string
		print func() error
		rules []agentRule
		extra []string
	}{
		{"amq", printUsageRegistry, agentRules, []string{agentRuleCLIOnly}},
		{"amq drain", help(runDrain), []agentRule{agentRuleReceive}, nil},
		{"amq monitor", help(runMonitor), []agentRule{agentRuleReceive}, []string{"Use amq monitor only in a shell with no live injecting wake"}},
		{"amq send", help(runSend), []agentRule{agentRuleSend}, nil},
		{"amq reply", help(runReply), []agentRule{agentRuleSend}, nil},
		{"amq env", help(runEnv), []agentRule{agentRuleStart}, nil},
		{"amq coop join", help(runCoopJoin), []agentRule{agentRuleStart}, nil},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if row.name == "amq coop join" && runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
				t.Skip("amq coop join runs on macOS and Linux only")
			}
			out := captureRegistryStdout(t, row.print)
			want := row.extra
			for _, rule := range row.rules {
				if len(essentials[rule.title]) == 0 {
					t.Fatalf("no essential lines for rule group %q", rule.title)
				}
				want = append(want, rule.title+":")
				want = append(want, rule.lines...)
				want = append(want, essentials[rule.title]...)
			}
			for _, line := range want {
				if !strings.Contains(out, line) {
					t.Errorf("%s --help lacks %q", row.name, line)
				}
			}
		})
	}
}
