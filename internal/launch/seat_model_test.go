package launch

import (
	"strings"
	"testing"
)

func TestValidSeatModelUsesProviderLaunchRules(t *testing.T) {
	for program, model := range map[string]string{
		ClaudeProvider: "opus",
		CodexProvider:  "gpt-astra",
		AgyProvider:    "neon-xhigh",
		PiProvider:     "provider/model:high",
		CursorProvider: "composer",
		GrokProvider:   "grok",
	} {
		t.Run(program, func(t *testing.T) {
			if err := ValidSeatModel(program, model); err != nil {
				t.Fatalf("ValidSeatModel(%q, %q): %v", program, model, err)
			}
		})
	}

	for _, test := range []struct {
		name    string
		program string
		model   string
		want    string
	}{
		{name: "unknown program", program: "shell", model: "model", want: "unsupported seat program"},
		{name: "empty model", program: ClaudeProvider, model: "", want: "invalid model"},
		{name: "option instead of model", program: CodexProvider, model: "--unsafe", want: "invalid model"},
		{name: "provider-specific grammar", program: ClaudeProvider, model: "provider/model:high", want: "invalid model"},
		{name: "pi rejects spaces", program: PiProvider, model: "provider/model:high extra", want: "invalid model"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := ValidSeatModel(test.program, test.model)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ValidSeatModel(%q, %q) error = %v, want %q", test.program, test.model, err, test.want)
			}
		})
	}
}
