package launch

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestProjectConfigConsultantRoundTripAddsOneLaunchSeat(t *testing.T) {
	raw := []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]},{"handle":"collab-1","command":["claude"]}],"layout":{"type":"columns"},"consultant":{"program":"codex","model":"gpt-astra"}}`)
	parsed, err := ParseProjectConfig(".amq/launch.json", raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Agents) != 3 || parsed.Agents[0].Handle != "collab-lead" || parsed.Agents[1].Handle != "collab-consultant" || parsed.Agents[2].Handle != "collab-1" {
		t.Fatalf("launch agents = %#v", parsed.Agents)
	}
	consultant := parsed.Agents[1]
	if consultant.Handle != "collab-consultant" || consultant.Adapter != CodexProvider ||
		!reflect.DeepEqual(consultant.Command, []string{"codex", "--model", "gpt-astra"}) || consultant.ResumePolicy != ResumeEnabled {
		t.Fatalf("consultant launch seat = %#v", consultant)
	}

	declared, err := MarshalProjectConfig(parsed)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(declared, []byte("collab-consultant")) {
		t.Fatalf("declaration contains derived consultant agent:\n%s", declared)
	}
	reparsed, err := ParseProjectConfig(".amq/launch.json", declared)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reparsed, parsed) {
		t.Fatalf("consultant round trip changed config:\ngot  %#v\nwant %#v", reparsed, parsed)
	}
}

func TestProjectConfigConsultantsUseExplicitIdentity(t *testing.T) {
	raw := []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]},{"handle":"collab-1","command":["claude"]}],"layout":{"type":"main"},"consultants":[{"n":1,"program":"codex","model":"gpt-astra"},{"n":2,"program":"agy","model":"neon"}]}`)
	parsed, err := ParseProjectConfig(".amq/launch.json", raw)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"collab-lead", "collab-consultant-1", "collab-consultant-2", "collab-1"}
	if len(parsed.Agents) != len(want) {
		t.Fatalf("launch agents = %#v", parsed.Agents)
	}
	for i, handle := range want {
		if parsed.Agents[i].Handle != handle {
			t.Errorf("agent %d handle = %q, want %q", i, parsed.Agents[i].Handle, handle)
		}
	}
	declared, err := MarshalProjectConfig(parsed)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(declared, []byte("collab-consultant-")) || !bytes.Contains(declared, []byte(`"consultants"`)) {
		t.Fatalf("declaration did not preserve only explicit consultants:\n%s", declared)
	}
	reparsed, err := ParseProjectConfig(".amq/launch.json", declared)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reparsed, parsed) {
		t.Fatalf("consultants round trip changed config:\ngot  %#v\nwant %#v", reparsed, parsed)
	}
}

func TestProjectConfigOneEntryConsultantsListKeepsLegacyHandle(t *testing.T) {
	parsed, err := ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"consultants":[{"program":"codex","model":"gpt-astra"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Agents) != 2 || parsed.Agents[1].Handle != "collab-consultant" {
		t.Fatalf("one-entry list launch agents = %#v", parsed.Agents)
	}
	declared, err := MarshalProjectConfig(parsed)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(declared, []byte("collab-consultant")) || bytes.Contains(declared, []byte(`"n"`)) {
		t.Fatalf("legacy one-entry list changed declaration:\n%s", declared)
	}
}

func TestProjectConfigLegacyAndNumberedConsultants(t *testing.T) {
	parsed, err := ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"consultants":[{"program":"codex","model":"gpt-astra"},{"n":2,"program":"agy","model":"neon"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Agents) != 3 || parsed.Agents[1].Handle != "collab-consultant" || parsed.Agents[2].Handle != "collab-consultant-2" {
		t.Fatalf("mixed legacy launch agents = %#v", parsed.Agents)
	}
	declared, err := MarshalProjectConfig(parsed)
	if err != nil {
		t.Fatal(err)
	}
	reparsed, err := ParseProjectConfig(".amq/launch.json", declared)
	if err != nil || !reflect.DeepEqual(reparsed, parsed) {
		t.Fatalf("mixed legacy round trip = %#v, %v", reparsed, err)
	}
}

func TestProjectConfigRejectsInvalidConsultantIdentities(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		want string
	}{
		{name: "duplicate n", raw: `"consultants":[{"n":2,"program":"codex","model":"gpt-astra"},{"n":2,"program":"agy","model":"neon"}]`, want: "duplicate consultant n"},
		{name: "two legacy entries", raw: `"consultants":[{"program":"codex","model":"gpt-astra"},{"program":"agy","model":"neon"}]`, want: "at most one legacy consultant"},
		{name: "legacy and explicit one", raw: `"consultants":[{"program":"codex","model":"gpt-astra"},{"n":1,"program":"agy","model":"neon"}]`, want: "duplicate consultant n 1"},
		{name: "negative n", raw: `"consultants":[{"n":-1,"program":"codex","model":"gpt-astra"}]`, want: "invalid consultant n"},
		{name: "above maximum n", raw: `"consultants":[{"n":9223372036854775807,"program":"codex","model":"gpt-astra"}]`, want: "maximum 9999"},
		{name: "both declarations", raw: `"consultant":{"program":"codex","model":"gpt-astra"},"consultants":[{"n":2,"program":"agy","model":"neon"}]`, want: "mutually exclusive"},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := `{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],` + test.raw + `}`
			if _, err := ParseProjectConfig(".amq/launch.json", []byte(raw)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ParseProjectConfig error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestProjectConfigMarshalDoesNotInferConsultantFromHandle(t *testing.T) {
	parsed, err := ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]},{"handle":"collab-consultant-9","command":["claude"]}],"consultant":{"program":"codex","model":"gpt-astra"}}`))
	if err != nil {
		t.Fatal(err)
	}
	declared, err := MarshalProjectConfig(parsed)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(declared, []byte(`"handle": "collab-consultant-9"`)) {
		t.Fatalf("ordinary consultant-like handle was removed:\n%s", declared)
	}
}

func TestProjectConfigRejectsInvalidConsultantBeforeLaunch(t *testing.T) {
	for _, test := range []struct {
		name       string
		consultant string
		want       string
	}{
		{name: "unknown program", consultant: `{"program":"shell","model":"model"}`, want: "unsupported seat program"},
		{name: "invalid model", consultant: `{"program":"codex","model":"--unsafe"}`, want: "invalid model"},
		{name: "invalid agy effort", consultant: `{"program":"agy","model":"neon","effort":"extreme"}`, want: "invalid effort"},
		{name: "invalid codex effort", consultant: `{"program":"codex","model":"gpt-astra","effort":"max"}`, want: "invalid effort"},
		{name: "pi effort unsupported", consultant: `{"program":"pi","model":"model","effort":"high"}`, want: "does not support consultant effort"},
		{name: "cursor effort unsupported", consultant: `{"program":"cursor-agent","model":"model","effort":"high"}`, want: "does not support consultant effort"},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := `{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"consultant":` + test.consultant + `}`
			if _, err := ParseProjectConfig(".amq/launch.json", []byte(raw)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ParseProjectConfig error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestProjectConfigConsultantEffortUsesProviderRule(t *testing.T) {
	for _, test := range []struct {
		program string
		model   string
		effort  string
		command []string
	}{
		{program: "claude", model: "opus", effort: "xhigh", command: []string{"claude", "--model", "opus", "--effort", "xhigh"}},
		{program: "codex", model: "gpt-astra", effort: "xhigh", command: []string{"codex", "--model", "gpt-astra", "-c", "model_reasoning_effort=xhigh"}},
		{program: "agy", model: "neon", effort: "xhigh", command: []string{"agy", "--model", "neon", "--effort", "xhigh"}},
		{program: "grok", model: "grok-4.5", effort: "max", command: []string{"grok", "--model", "grok-4.5", "--effort", "max"}},
	} {
		t.Run(test.program, func(t *testing.T) {
			raw := fmt.Sprintf(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"consultant":{"program":%q,"model":%q,"effort":%q}}`, test.program, test.model, test.effort)
			parsed, err := ParseProjectConfig(".amq/launch.json", []byte(raw))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(parsed.Agents[1].Command, test.command) {
				t.Fatalf("consultant command = %#v, want %#v", parsed.Agents[1].Command, test.command)
			}
			declared, err := MarshalProjectConfig(parsed)
			if err != nil {
				t.Fatal(err)
			}
			reparsed, err := ParseProjectConfig(".amq/launch.json", declared)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(reparsed, parsed) || reparsed.Consultant.Effort != test.effort {
				t.Fatalf("effort round trip changed config: %#v", reparsed.Consultant)
			}
		})
	}
}

func TestProjectConfigDigestNormalizesDeclaredConsultantSeat(t *testing.T) {
	parsed, err := ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]},{"handle":"collab-1","command":["claude"]}],"consultant":{"program":"codex","model":"gpt-astra"}}`))
	if err != nil {
		t.Fatal(err)
	}
	declared := parsed
	declared.Agents = []ProjectAgentConfig{parsed.Agents[0], parsed.Agents[2]}
	declaredDigest, err := projectConfigDigest(declared)
	if err != nil {
		t.Fatal(err)
	}
	normalizedDigest, err := projectConfigDigest(parsed)
	if err != nil {
		t.Fatal(err)
	}
	if declaredDigest != normalizedDigest {
		t.Fatalf("declared consultant digest = %s, normalized digest = %s", declaredDigest, normalizedDigest)
	}
}

func TestProjectConfigConsultantHandleCannotCollide(t *testing.T) {
	for _, test := range []struct {
		name  string
		agent string
	}{
		{name: "lead", agent: `{"handle":"collab-consultant","command":["claude"]}`},
		{name: "exact derived twin", agent: `{"handle":"collab-consultant","command":["codex","--model","gpt-astra"]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := `{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]},` + test.agent + `],"consultant":{"program":"codex","model":"gpt-astra"}}`
			if _, err := ParseProjectConfig(".amq/launch.json", []byte(raw)); err == nil || !strings.Contains(err.Error(), "reserved for the consultant") {
				t.Fatalf("declared consultant handle error = %v", err)
			}
		})
	}
}

func TestProjectConfigRejectsDuplicateConsultantKeys(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
	}{
		{name: "declaration", raw: `{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"consultant":{"program":"codex","model":"a"},"consultant":{"program":"agy","model":"b"}}`},
		{name: "field", raw: `{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"consultant":{"program":"codex","program":"agy","model":"b"}}`},
		{name: "list declaration", raw: `{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"consultants":[{"n":1,"program":"codex","model":"a"}],"consultants":[{"n":2,"program":"agy","model":"b"}]}`},
		{name: "list field", raw: `{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"consultants":[{"n":1,"n":2,"program":"codex","model":"a"}]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := ParseProjectConfig(".amq/launch.json", []byte(test.raw)); err == nil || !strings.Contains(err.Error(), "duplicate") {
				t.Fatalf("duplicate consultant key error = %v", err)
			}
		})
	}
}
