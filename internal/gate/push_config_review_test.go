package gate

import "testing"

func TestGitPushRoutingChangesAsk(t *testing.T) {
	// Regression: routing changes could be followed by an apparently ordinary
	// origin push even though its real destination had changed.
	for _, command := range []string{
		"git remote add upstream https://example.invalid/upstream/project.git",
		"git remote set-url origin https://example.invalid/other/project.git",
		"git remote set-url --push origin https://example.invalid/other/project.git",
		"git remote rename origin upstream",
		"git config remote.origin.push refs/heads/feature:refs/heads/main",
		"git config --global remote.pushDefault upstream",
		"git config --global push.default upstream",
		"git config url.https://example.invalid/other/.pushInsteadOf https://example.invalid/seat/",
		"git config --add branch.feature.pushRemote upstream",
		"git config --unset remote.origin.push",
		"git -C /workspace/project config remote.origin.pushURL https://example.invalid/other/project.git",
		"git publish feature",
	} {
		t.Run(command, func(t *testing.T) {
			result, err := Decide(Policy{Enabled: true}, actionFacts(command))
			if err != nil || result.Decision != Ask {
				t.Fatalf("Decide() = %+v, %v; want routing-change ask", result, err)
			}
		})
	}
	for _, command := range []string{
		"git remote -v",
		"git remote get-url --push --all origin",
		"git config --get remote.origin.push",
		"git config --list",
		"git config remote.origin.push",
		"git config --global user.name Fixture",
	} {
		t.Run("allow "+command, func(t *testing.T) {
			result, err := Decide(Policy{Enabled: true}, actionFacts(command))
			if err != nil || result.Decision != Allow {
				t.Fatalf("Decide() = %+v, %v; want read-only allow", result, err)
			}
		})
	}
}
