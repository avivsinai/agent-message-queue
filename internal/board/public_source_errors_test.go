package board

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func TestPublicFixedReasonAllowlistRoundTrips(t *testing.T) {
	names := make([]string, 0, len(publicFixedSourceReasons))
	for name := range publicFixedSourceReasons {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, reason := range publicFixedSourceReasons[name] {
			t.Run(name+"/"+reason, func(t *testing.T) {
				source := name
				switch name {
				case "*":
					source = "amq"
				case "ext:":
					source = "ext:allowlist"
				}
				if got := PublicSourceDetail(source, reason); got != reason {
					t.Fatalf("PublicSourceDetail(%q, %q) = %q", source, reason, got)
				}
			})
		}
	}
}

func TestBeadCommandDatabaseReasonPublicFaces(t *testing.T) {
	const reason = "beads command directory does not resolve to the acquired database"
	state := Snapshot{Input: Input{Results: []NamedResult{{Name: "beads", Result: Result{Status: StatusDegraded, ReadFailed: true, Detail: reason}}}}}
	model := publicErrorSnapshot(state).Project(DefaultConfig(), time.Now(), "test")
	if len(model.Sources) != 1 || model.Sources[0].Detail != reason {
		t.Fatalf("public sources = %+v, want the fixed Beads reason", model.Sources)
	}
	raw, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	var text, page bytes.Buffer
	if err := WriteViewText(&text, model, "sources"); err != nil {
		t.Fatal(err)
	}
	if err := WriteHTML(&page, model, ""); err != nil {
		t.Fatal(err)
	}
	for face, data := range map[string]string{"json": string(raw), "text": text.String()} {
		if !strings.Contains(data, reason) {
			t.Errorf("%s does not show the fixed Beads reason", face)
		}
	}
	// The page names the failure in plain words, never the reader's reason.
	if html := page.String(); strings.Contains(html, reason) || !strings.Contains(html, "The board could not read this source.") {
		t.Error("html shows the Beads reason or lacks the plain failure line")
	}
	for _, detail := range []string{reason + ": /private/beads.db", "/private/beads.db"} {
		if got := PublicSourceDetail("beads", detail); got != genericSourceFailure {
			t.Errorf("PublicSourceDetail(%q) = %q, want %q", detail, got, genericSourceFailure)
		}
	}
}

func TestPublicErrorSnapshotRejectsNearMissAllowlistValues(t *testing.T) {
	const home = "/private/claude"
	state := Snapshot{Input: Input{Results: []NamedResult{
		{Name: "claude-tasks", Result: Result{ReadFailed: true, Namespace: home, NativeScopes: map[string]NativeScope{ClaudeListKey(home, "list"): {Complete: false}}, Detail: "Claude home " + home + " unavailable"}},
		{Name: "codex-goals", Result: Result{ReadFailed: true, Detail: "format goals_private.sqlite not supported"}},
		{Name: "board-capacity", Result: Result{ReadFailed: true, Detail: "board snapshot capacity reached; ingestion stopped /private/board"}},
	}}}
	state = withLabelKeySnapshot(state, testLabelKey)
	got := publicErrorSnapshot(state)
	want := []string{"Claude home " + ClaudeHomeGapRef(testLabelKey, home) + " unavailable", genericSourceFailure, genericSourceFailure + "; " + genericSourceFailure}
	for i := range got.Input.Results {
		if got.Input.Results[i].Result.Detail != want[i] {
			t.Errorf("%s detail = %q, want %q", got.Input.Results[i].Name, got.Input.Results[i].Result.Detail, want[i])
		}
	}
}

func TestPublicGitHubCachedReasonRejectsRawSegments(t *testing.T) {
	for _, test := range []struct {
		name, detail, private string
	}{
		{name: "reason before cache stamp", detail: "GitHub refresh failed: /private/cache; showing data from 2026-12-09T00:00:00Z", private: "/private/cache"},
		{name: "reason after cache stamp", detail: "GitHub refresh failed: gh api graphql failed; showing data from 2026-12-09T00:00:00Z; /private/cache", private: "/private/cache"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if publicGitHubCachedReason(test.detail) {
				t.Fatalf("raw cached reason passed closed validation: %q", test.detail)
			}
			if got := PublicSourceDetail("github", test.detail); strings.Contains(got, test.private) {
				t.Fatalf("raw cached reason survived public projection: %q", got)
			}
		})
	}
}

func TestPublicErrorSnapshotPreservesFreshResults(t *testing.T) {
	state := Snapshot{Input: Input{Results: []NamedResult{
		{Name: "amq", Result: Result{Detail: "env failed (exit 1); doctor reported an error for session base root", Coverage: Coverage{Detail: "2 mailboxes not counted: base root/worker, s1/helper; 3 unreadable messages"}, Roster: []RosterEntry{{CountError: "unread count unavailable"}}}},
		{Name: "beads", Result: Result{Detail: "beads backend changed during acquisition", Coverage: Coverage{Detail: "2 beads with an invalid id; 3 mentioned bead ids not resolved (exit 2); 4 mentioned bead ids over the lookup cap"}}},
		{Name: "github", Result: Result{Detail: "3 repos configured; at most 100", Coverage: Coverage{Detail: "merged PRs and closed issues before 2026-12-01T00:00:00Z; 2 more PRs not fetched", Window: "merged PRs and closed issues since 2026-12-01T00:00:00Z"}}},
		{Name: "github", Result: Result{Detail: "GitHub refresh failed at 2026-12-10T00:00:00Z: review request search failed (exit 2); showing data from 2026-12-09T00:00:00Z"}},
		{Name: "ext:demo", Result: Result{Detail: "provider reported degraded status", Coverage: Coverage{Detail: "2 items over the 2000 cap"}}},
		{Name: "codex-goals", Result: Result{Detail: "codex goals database could not be read; the next sync reads it again", Coverage: Coverage{Detail: "no eligible native goal containers; payload scope not assessed"}}},
		{Name: "claude-tasks", Result: Result{Detail: "Claude home container:0123456789ab unavailable", Coverage: Coverage{Scope: "filesystem task lists; storageV5 is not read", Detail: "unbound native task list container:0123456789ab in container:ba9876543210"}}},
		{Name: "amq-history", Result: Result{Detail: "message history publication stopped: " + errEvidenceBound.Error(), Coverage: Coverage{Detail: "history export failed (exit 2)"}}},
		{Name: "board-capacity", Result: Result{Detail: "board snapshot capacity reached; ingestion stopped", Coverage: Coverage{Detail: "board snapshot capacity reached; ingestion stopped"}}},
	}}, Usage: &UsageView{Accounts: []AccountUsage{{Limits: []usage.Limit{
		{Reason: usage.SessionFormatUnknown}, {Reason: usage.ClaudeRelayOff}, {Reason: "plan facts not read (usage cache unreadable)"},
		{Reason: "last app-server read failed (command timed out)"}, {Reason: "windows not reported by this plan"},
	}}}}}
	before := publicErrorSnapshot(state)
	if !reflect.DeepEqual(before, state) {
		t.Fatalf("fresh result changed:\nbefore %#v\nafter  %#v", state, before)
	}
	before.Usage.Accounts[0].Limits[0].Reason = "changed"
	if state.Usage.Accounts[0].Limits[0].Reason != usage.SessionFormatUnknown {
		t.Fatal("usage guard shared its account limits with private evidence")
	}
}

func TestPublicSourceDetailPreservesGitHubReplayReasons(t *testing.T) {
	for _, detail := range []string{
		"GitHub GraphQL query failed", "review request search failed", "3 repos configured; at most 100",
		"GitHub refresh failed: gh api graphql failed; no cached data",
		"GitHub refresh failed: gh api graphql failed; showing data from 2026-12-09T00:00:00Z; failure not recorded: permission denied",
	} {
		if got := PublicSourceDetail("github", detail); got != detail {
			t.Errorf("fresh GitHub detail %q became %q", detail, got)
		}
	}
}

func TestGuardRejectsMalformedCachedNativeAndSeatReasons(t *testing.T) {
	const codexFormat = "format goals_7.sqlite not supported"
	if got := PublicSourceDetail("codex-goals", codexFormat); got != codexFormat {
		t.Fatalf("current Codex format reason became %q", got)
	}
	const cached = "GitHub refresh failed: gh api graphql failed; no cached data"
	if !publicGitHubCachedReason(cached) || publicGitHubCachedReason("GitHub refresh failed: root=/private; no cached data") {
		t.Fatal("cached reason validator accepted raw text or rejected a current reason")
	}
	for _, detail := range []string{
		"Claude home container:ABCDEF012345 unavailable",
		"Claude home /private unavailable",
	} {
		if got := PublicSourceDetail("claude-tasks", detail); got != legacyClaudePublicDetail {
			t.Errorf("invalid native ref %q became %q", detail, got)
		}
	}
	for _, test := range []struct{ detail, want string }{
		{"1 mailbox not counted: s1/worker", "1 mailbox not counted: s1/worker"},
		{"1 mailbox not counted: s1/INVALID", genericCoverageFailure},
		{"1 mailbox not counted: s1/worker/extra", genericCoverageFailure},
	} {
		if got := publicSourceCoverage("amq", test.detail); got != test.want {
			t.Errorf("seat coverage %q became %q, want %q", test.detail, got, test.want)
		}
	}
}

func TestLegacyDoctorReasonKeepsBaseRootLabel(t *testing.T) {
	for _, test := range []struct{ detail, want string }{
		{"doctor reported an error for session base root", "doctor reported an error for session base root"},
		{"doctor reported an error for session base root: open /private/agents", "doctor reported an error for session base root"},
		{"doctor failed for session s1: open /private/agents", "doctor failed for session s1"},
		{"doctor failed for session /private: open /private/agents", "source could not be read"},
	} {
		if got := PublicSourceDetail("amq", test.detail); got != test.want {
			t.Errorf("detail %q became %q, want %q", test.detail, got, test.want)
		}
	}
}

func TestLegacyBeadsCoverageRequiresNumericCount(t *testing.T) {
	for _, test := range []struct{ detail, want string }{
		{"3 mentioned bead ids over the lookup cap", "3 mentioned bead ids over the lookup cap"},
		{"/private mentioned bead ids over the lookup cap", "source coverage unavailable"},
	} {
		if got := publicSourceCoverage("beads", test.detail); got != test.want {
			t.Errorf("coverage %q became %q, want %q", test.detail, got, test.want)
		}
	}
}

func TestLegacySnapshotErrorsAreGuardedBeforeProjection(t *testing.T) {
	const private = "/private/project/.agent-mail"
	rawDetail := "who failed: root=" + private
	rawCount := "open " + private + "/inbox/new: permission denied"
	now := time.Now()
	state := Snapshot{Input: Input{Results: []NamedResult{
		{Name: "amq", Result: Result{Status: StatusDegraded, ObservedAt: now, Detail: rawDetail, Coverage: Coverage{Detail: rawDetail}, AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "s1"}}}, Roster: []RosterEntry{{Session: "s1", Handle: "worker", ValidHandle: true, CountError: rawCount}, {Session: "s1", Handle: "quiet", ValidHandle: true, CountError: rawCount}}}},
		{Name: "amq-history", Result: Result{Status: StatusDegraded, ReadFailed: true, ObservedAt: now, Detail: rawDetail, Coverage: Coverage{Unresolved: 1, Detail: rawDetail}}},
		{Name: "github", Result: Result{Status: StatusDegraded, Detail: "cache not written: open " + private}},
		{Name: "ext:demo", Result: Result{Status: StatusDegraded, ReadFailed: true, Detail: "provider failed: " + private}},
		{Name: "beads", Result: Result{Coverage: Coverage{Unresolved: 2, Detail: "2 mentioned bead ids not resolved: " + private}}},
		{Name: "future-source", Result: Result{Status: StatusDegraded, Detail: rawDetail}},
	}}, Usage: &UsageView{Accounts: []AccountUsage{{Limits: []usage.Limit{
		{Reason: "plan facts not read (open " + private + ")"},
		{Reason: "limit unknown (open " + private + ")"},
		{Reason: usage.ClaudeRelayOff},
	}}}}}
	loaded := publicErrorSnapshot(state) // simulate the Store load boundary
	model := loaded.Project(DefaultConfig(), now, "test")
	model.PublishedAt = now
	if state.Input.Results[0].Result.Detail != rawDetail || state.Input.Results[0].Result.Roster[0].CountError != rawCount || strings.Contains(state.Usage.Accounts[0].Limits[0].Reason, private) == false {
		t.Fatal("projection changed private snapshot evidence")
	}
	wantDetails := []string{"who failed", genericSourceFailure, "cache not written", "provider failed", "", genericSourceFailure}
	for i, want := range wantDetails {
		if model.Sources[i].Detail != want {
			t.Errorf("source %s detail = %q, want %q", model.Sources[i].Name, model.Sources[i].Detail, want)
		}
	}
	if model.RosterNote != "" {
		t.Fatal("fixture with a roster unexpectedly has a roster note")
	}
	for _, session := range model.Roster {
		for _, agent := range append(append([]RosterAgent{}, session.Agents...), session.Quiet...) {
			if agent.CountError != genericCountFailure {
				t.Errorf("agent %s count error = %q", agent.Handle, agent.CountError)
			}
		}
	}
	coders := readCoders(model, TeamView{}, nil)
	if len(coders.ReadNotes) == 0 || strings.Contains(strings.Join(coders.ReadNotes, " "), private) {
		t.Fatalf("coder read notes = %q", coders.ReadNotes)
	}
	limits := model.Usage.Accounts[0].Limits
	if limits[0].Reason != "plan facts not read (collection failed)" || limits[1].Reason != "limit unknown (reason unavailable)" || limits[2].Reason != usage.ClaudeRelayOff {
		t.Fatalf("saved limits = %+v", limits)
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
		t.Fatal("legacy projection is not idempotent")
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
}

func TestLoadedLegacyHistoryErrorStaysOutOfRetro(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	const private = "/private/project/.agent-mail"
	now := time.Now()
	raw := "history enumeration failed: amq: open " + private + "/agents: permission denied; root=" + private
	input := Input{Now: now, Results: []NamedResult{{Name: "amq-history", Result: Result{Status: StatusDegraded, ReadFailed: true, ObservedAt: now, Detail: raw, Coverage: Coverage{Unresolved: 1, Detail: raw}}}}}
	if err := store.Commit(context.Background(), Acquisition{ProjectID: projectID, Input: input}); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	view := RetroView{Since: now.Add(-time.Hour), Requests: 1}
	var retro bytes.Buffer
	if err := loaded.WriteRetroText(&retro, view, "1h"); err != nil {
		t.Fatal(err)
	}
	comparison := RetroComparison{
		Current:  RetroWindow{Since: view.Since, Until: now, Retro: &view},
		Previous: RetroWindow{Since: view.Since.Add(-time.Hour), Until: view.Since, Retro: &view},
	}
	var compared bytes.Buffer
	if err := loaded.WriteRetroComparison(&compared, comparison, "1h"); err != nil {
		t.Fatal(err)
	}
	for face, text := range map[string]string{"retro": retro.String(), "compare": compared.String()} {
		if strings.Contains(text, private) || !strings.Contains(text, "history enumeration failed") {
			t.Errorf("%s exposes or loses the legacy history reason: %s", face, text)
		}
	}
}

func TestLegacyRosterNoteUsesGuardedDetail(t *testing.T) {
	const private = "/private/project/.agent-mail"
	now := time.Now()
	state := Snapshot{Input: Input{Results: []NamedResult{{Name: "amq", Result: Result{Status: StatusDegraded, Detail: "thread open failed: " + private, AMQ: &AMQContext{Sessions: []SessionInfo{}}}}}}}
	state = publicErrorSnapshot(state) // simulate the Store load boundary
	model := state.Project(DefaultConfig(), now, "test")
	if model.RosterNote != "AMQ unavailable: roster, liveness, and agent mapping not shown (thread open failed)" || strings.Contains(model.RosterNote, private) {
		t.Fatalf("roster note = %q", model.RosterNote)
	}
}
