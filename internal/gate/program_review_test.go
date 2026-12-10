package gate

import "testing"

func TestUnknownWrappersCannotHideGatedPrograms(t *testing.T) {
	for _, command := range []string{
		"env -S 'gh pr merge 1'",
		"env --split-string='gh pr merge 1'",
		"setsid gh pr merge 1",
		"caffeinate -i gh pr merge 1",
		"doas gh pr merge 1",
		"watch gh pr merge 1",
		"flock /tmp/gate.lock gh pr merge 1",
		`find . -exec gh pr merge 1 \;`,
		"script -q 'gh pr merge 1'",
		"su -c 'gh pr merge 1'",
		"parallel gh pr merge 1",
		"rg --pre 'gh pr merge 1' pattern .",
	} {
		result, err := Decide(Policy{Enabled: true}, actionFacts(command))
		if err != nil || result.Decision != Ask {
			t.Errorf("%q = %+v, %v; want approval", command, result, err)
		}
	}
}

func TestOrdinaryArgumentExpansionsStayQuiet(t *testing.T) {
	for _, command := range []string{
		"echo $HOME",
		"for f in *.go; do gofmt -l $f; done",
		"env -S 'echo $HOME'",
	} {
		result, err := Decide(Policy{Enabled: true}, actionFacts(command))
		if err != nil || result.Decision != Allow {
			t.Errorf("%q = %+v, %v; want ordinary handling", command, result, err)
		}
	}
}

func TestExpansionInInterpretedCodeAsks(t *testing.T) {
	for _, command := range []string{
		"eval 'echo $HOME'",
		"eval 'echo $(date)'",
		"echo \"$(true; gh pr merge 1)\"",
		"echo `gh pr merge 1`",
		"rm -f \"$HOME\"",
	} {
		result, err := Decide(Policy{Enabled: true}, actionFacts(command))
		if err != nil || result.Decision != Ask {
			t.Errorf("%q = %+v, %v; want approval", command, result, err)
		}
	}
}
