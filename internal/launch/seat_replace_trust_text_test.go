package launch

import (
	"strings"
	"testing"
)

// Regression (review of the board trust confirmation): a prompt carried hidden
// instructions in variation selectors, and the trust text printed them raw, so
// the owner saw only the harmless sentence. A typed escape also printed exactly
// like the escaped character.
func TestSeatReplaceTrustTextShowsHiddenPromptCharacters(t *testing.T) {
	prompt := "Read the inbox, h\u00e9 \u4e2d.\ufe0f\U000e0162\u034f\u115f\u1160\u3164\uffa0\u2800\u202e" + `\u202e C:\x`
	text, err := SeatReplaceTrustText(SeatReplaceRequest{ProjectRoot: t.TempDir(), Config: ProjectConfig{Agents: []ProjectAgentConfig{{
		Handle: "coder", InitialInput: &InitialInputRequest{Kind: InitialInputArgument, Value: prompt},
	}}}}, Plan{}, "sha256:test")
	if err != nil {
		t.Fatal(err)
	}
	want := "  | Read the inbox, h\u00e9 \u4e2d." + `\ufe0f\U000e0162\u034f\u115f\u1160\u3164\uffa0\u2800\u202e` + `\\u202e C:\\x` + "\n"
	if !strings.Contains(text, want) {
		t.Fatalf("trust text lacks %q:\n%q", want, text)
	}
}
