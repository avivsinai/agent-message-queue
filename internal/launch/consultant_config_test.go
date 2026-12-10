package launch

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

func TestProjectConfigConsultantRoundTripAddsOneLaunchSeat(t *testing.T) {
	raw := []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"layout":{"type":"columns"},"consultant":{"program":"codex","model":"gpt-astra"}}`)
	parsed, err := ParseProjectConfig(".amq/launch.json", raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Agents) != 2 {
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

func TestProjectConfigRejectsInvalidConsultantBeforeLaunch(t *testing.T) {
	for _, test := range []struct {
		name       string
		consultant string
		want       string
	}{
		{name: "unknown program", consultant: `{"program":"shell","model":"model"}`, want: "unsupported seat program"},
		{name: "invalid model", consultant: `{"program":"codex","model":"--unsafe"}`, want: "invalid model"},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := `{"schema":1,"default_session":"collab","agents":[{"handle":"collab-lead","command":["claude"]}],"consultant":` + test.consultant + `}`
			if _, err := ParseProjectConfig(".amq/launch.json", []byte(raw)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ParseProjectConfig error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestProjectConfigConsultantHandleCannotCollide(t *testing.T) {
	raw := `{"schema":1,"default_session":"collab","agents":[{"handle":"collab-consultant","command":["claude"]}],"consultant":{"program":"codex","model":"gpt-astra"}}`
	if _, err := ParseProjectConfig(".amq/launch.json", []byte(raw)); err == nil || !strings.Contains(err.Error(), "duplicate agent handle") {
		t.Fatalf("duplicate consultant handle error = %v", err)
	}
}
