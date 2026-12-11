package board

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestLegacyDoctorReasonKeepsBaseRootLabel(t *testing.T) {
	for _, test := range []struct{ detail, want string }{
		{"doctor reported an error for session base root", "doctor reported an error for session base root"},
		{"doctor reported an error for session base root: open /private/agents", "doctor reported an error for session base root"},
		{"doctor failed for session s1: open /private/agents", "doctor failed for session s1"},
		{"doctor failed for session /private: open /private/agents", "source could not be read"},
	} {
		src := publicSourceFailure(SourceView{Name: "amq", ReadFailed: true, Detail: test.detail})
		if src.Detail != test.want {
			t.Errorf("detail %q became %q, want %q", test.detail, src.Detail, test.want)
		}
	}
}

func TestLegacyBeadsCoverageRequiresNumericCount(t *testing.T) {
	for _, test := range []struct{ detail, want string }{
		{"3 mentioned bead ids over the lookup cap", "3 mentioned bead ids over the lookup cap"},
		{"/private mentioned bead ids over the lookup cap", "source coverage unavailable"},
	} {
		src := publicSourceFailure(SourceView{Name: "beads", ReadFailed: true, Coverage: Coverage{Detail: test.detail}})
		if src.Coverage.Detail != test.want {
			t.Errorf("coverage %q became %q, want %q", test.detail, src.Coverage.Detail, test.want)
		}
	}
}

func TestLegacyReadErrorsArePublicAndIdempotent(t *testing.T) {
	const private = "/private/project/.agent-mail"
	rawDetail := "thread open failed: base root not found at " + private
	rawCount := "open " + private + "/inbox/new: permission denied"
	now := time.Now()
	state := Snapshot{Input: Input{Results: []NamedResult{
		{Name: "amq", Result: Result{Status: StatusDegraded, ReadFailed: true, ObservedAt: now, Detail: rawDetail, AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "s1"}}}, Roster: []RosterEntry{{Session: "s1", Handle: "worker", ValidHandle: true, PresenceStatus: "live", PresenceSource: "notifier_live", CountError: rawCount}}}},
		{Name: "amq-history", Result: Result{Status: StatusDegraded, ReadFailed: true, ObservedAt: now, Detail: rawDetail, Coverage: Coverage{Unresolved: 1, Detail: rawDetail}}},
	}}}
	model := state.Project(DefaultConfig(), now, "test")
	model.PublishedAt = now
	if model.Sources[0].Detail != rawDetail || model.Roster[0].Agents[0].CountError != rawCount {
		t.Fatal("legacy fixture lost its raw private evidence")
	}
	once := publicPathModel(model)
	if once.Sources[0].Detail != "thread open failed" || once.Sources[1].Detail != "source could not be read" || once.Sources[1].Coverage.Detail != "source coverage unavailable" {
		t.Fatalf("legacy source projection = %+v", once.Sources)
	}
	if once.Roster[0].Agents[0].CountError != "mailbox count unavailable" || once.Stations[0].CountError != "mailbox count unavailable" || once.Stations[0].StateWhy != "inbox not counted: mailbox count unavailable" {
		t.Fatalf("legacy count projection = %+v %+v", once.Roster[0].Agents[0], once.Stations[0])
	}
	if model.Sources[0].Detail != rawDetail || model.Roster[0].Agents[0].CountError != rawCount {
		t.Fatal("public projection changed private evidence")
	}

	raw, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	projected, err := json.Marshal(publicPathModel(model))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, projected) {
		t.Fatalf("legacy projection is not idempotent:\n%s\n%s", raw, projected)
	}
	pane, err := PaneJSON(model)
	if err != nil {
		t.Fatal(err)
	}
	problems, _ := Check(model, DefaultConfig(), now)
	checkJSON, err := json.Marshal(problems)
	if err != nil {
		t.Fatal(err)
	}
	var text, html bytes.Buffer
	if err := WriteText(&text, model); err != nil {
		t.Fatal(err)
	}
	if err := WriteHTML(&html, model, ""); err != nil {
		t.Fatal(err)
	}
	for face, data := range map[string][]byte{"model.json": raw, "pane.json": pane, "check": checkJSON, "html": html.Bytes(), "text": text.Bytes()} {
		if strings.Contains(string(data), private) {
			t.Errorf("%s exposes the legacy private path", face)
		}
	}
	if !bytes.Contains(checkJSON, []byte("source could not be read")) {
		t.Fatalf("check does not carry the fixed legacy reason: %s", checkJSON)
	}
}
