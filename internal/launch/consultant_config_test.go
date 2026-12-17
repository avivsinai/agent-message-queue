package launch

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestProjectConfigConsultantsRoundTripAddsLaunchSeats(t *testing.T) {
	raw := []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]},{"handle":"collab-1","command":["claude"]}],"layout":{"type":"main"},"consultants":[{"n":1,"program":"codex","model":"gpt-5"},{"n":2,"program":"agy","model":"gemini"}]}`)
	parsed, err := ParseProjectConfig(".amq/launch.json", raw)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"collab-lead", "collab-consultant-1", "collab-consultant-2", "collab-1"}
	wantLaunchRoles := []string{"", "consultant", "consultant", ""}
	if len(parsed.Agents) != len(want) {
		t.Fatalf("launch agents = %#v", parsed.Agents)
	}
	for i, handle := range want {
		if parsed.Agents[i].Handle != handle {
			t.Errorf("agent %d handle = %q, want %q", i, parsed.Agents[i].Handle, handle)
		}
		if parsed.Agents[i].Role != "" {
			t.Errorf("agent %d role file = %q, want none", i, parsed.Agents[i].Role)
		}
		if parsed.Agents[i].LaunchRole != wantLaunchRoles[i] {
			t.Errorf("agent %d launch role = %q, want %q", i, parsed.Agents[i].LaunchRole, wantLaunchRoles[i])
		}
		if facts := launchFactsForDeclaration(parsed.Agents[i]); facts != nil && facts.Role != wantLaunchRoles[i] {
			t.Errorf("agent %d launch fact role = %q, want %q", i, facts.Role, wantLaunchRoles[i])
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

func TestProjectConfigRejectsInvalidConsultantIdentities(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		want string
	}{
		{name: "duplicate n", raw: `"consultants":[{"n":2,"program":"codex","model":"gpt-5"},{"n":2,"program":"agy","model":"gemini"}]`, want: "duplicate consultant n"},
		{name: "missing n", raw: `"consultants":[{"program":"codex","model":"gpt-5"}]`, want: "n is required"},
		{name: "zero n", raw: `"consultants":[{"n":0,"program":"codex","model":"gpt-5"}]`, want: "n is required"},
		{name: "negative n", raw: `"consultants":[{"n":-1,"program":"codex","model":"gpt-5"}]`, want: "n is required"},
		{name: "above maximum n", raw: `"consultants":[{"n":10000,"program":"codex","model":"gpt-5"}]`, want: "between 1 and 9999"},
		{name: "singular declaration", raw: `"consultant":{"program":"codex","model":"gpt-5"}`, want: "unknown field"},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := `{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],` + test.raw + `}`
			if _, err := ParseProjectConfig(".amq/launch.json", []byte(raw)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ParseProjectConfig error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestProjectConfigRejectsInvalidConsultantBeforeLaunch(t *testing.T) {
	for _, test := range []struct {
		name       string
		consultant string
		want       string
	}{
		{name: "unknown program", consultant: `{"n":1,"program":"shell","model":"model"}`, want: "unsupported seat program"},
		{name: "invalid model", consultant: `{"n":1,"program":"codex","model":"--unsafe"}`, want: "invalid model"},
		{name: "pi effort unsupported", consultant: `{"n":1,"program":"pi","model":"model","effort":"high"}`, want: "does not support consultant effort"},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := `{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"consultants":[` + test.consultant + `]}`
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
		command []string
	}{
		{program: "claude", model: "opus", command: []string{"claude", "--model", "opus", "--effort", "xhigh"}},
		{program: "codex", model: "gpt-5", command: []string{"codex", "--model", "gpt-5", "-c", "model_reasoning_effort=xhigh"}},
		{program: "agy", model: "gemini", command: []string{"agy", "--model", "gemini", "--effort", "xhigh"}},
		{program: "grok", model: "grok-4.5", command: []string{"grok", "--model", "grok-4.5", "--effort", "xhigh"}},
	} {
		t.Run(test.program, func(t *testing.T) {
			raw := fmt.Sprintf(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"consultants":[{"n":1,"program":%q,"model":%q,"effort":"xhigh"}]}`, test.program, test.model)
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
			if err != nil || !reflect.DeepEqual(reparsed, parsed) {
				t.Fatalf("effort round trip changed config: %#v, %v", reparsed, err)
			}
		})
	}
}

func TestProjectConfigDigestNormalizesDeclaredConsultantSeat(t *testing.T) {
	parsed, err := ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]},{"handle":"collab-1","command":["claude"]}],"consultants":[{"n":1,"program":"codex","model":"gpt-5"}]}`))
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

func TestProjectConfigConsultantRoleKeepsMainDigest(t *testing.T) {
	parsed, err := ParseProjectConfig(".amq/launch.json", []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"consultants":[{"n":1,"program":"codex","model":"gpt-5"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	mainShape := parsed
	mainShape.Agents = append([]ProjectAgentConfig(nil), parsed.Agents...)
	for i := range mainShape.Agents {
		mainShape.Agents[i].Role = ""
		mainShape.Agents[i].LaunchRole = ""
	}
	mainShape.RecoverExitedSeats = false
	encoded, err := json.Marshal(mainShape)
	if err != nil {
		t.Fatal(err)
	}
	// The roster digest excludes recovery policy, just as projectConfigDigest does.
	encoded = bytes.Replace(encoded, []byte(`"recover_exited_seats":false,`), nil, 1)
	want := fmt.Sprintf("%x", sha256.Sum256(encoded))
	got, err := projectConfigDigest(parsed)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("consultant role changed the main declaration digest: got %s, want %s", got, want)
	}
}

func TestProjectConfigReservesConsultantHandleNamespace(t *testing.T) {
	const ordinary = `,{"handle":"collab-consultant-5","command":["claude"]}]`
	const consultants = `,"consultants":[{"n":2,"program":"codex","model":"gpt-5"}]`
	for _, test := range []struct {
		name, roster, consultants string
	}{
		{name: "no consultants keeps main-compatible ordinary handle", roster: ordinary},
		{name: "declared consultants reserve namespace", roster: ordinary, consultants: consultants},
		// Review found that an external mailbox could occupy the reserved namespace.
		{name: "external mailbox", roster: `],"external":["collab-consultant-5"]`, consultants: consultants},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}` + test.roster + test.consultants + `}`)
			parsed, err := ParseProjectConfig(".amq/launch.json", raw)
			if test.consultants == "" {
				if err != nil || len(parsed.Agents) != 2 {
					t.Fatalf("ordinary consultant-like handle on main shape = %#v, %v", parsed.Agents, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "reserved consultant namespace") {
				t.Fatalf("reserved handle error = %v", err)
			}
		})
	}
}
