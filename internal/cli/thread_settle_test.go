package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

type testOpener struct{ id, from, to, kind, subject, created string }

// Bead dtyx.3: `amq thread settle` runs the same fixture in two real
// modes, back to back, before `--dry-run`. First invocation is REAL --json,
// second is text; this is how we pin the stream shape the live run broke.
func TestThreadSettleSendsOneMarkerPerThreadAndOwner(t *testing.T) {
	for _, jsonMode := range []bool{true, false} {
		root, openers := buildSettleFixture(t)
		if jsonMode {
			stdout, _ := captureOutput(t, func() error {
				return runThread([]string{"settle", "--root", root, "--me", "alpha", "--older-than", "24h", "--json"})
			})
			var result threadSettleResult
			if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &result); err != nil {
				t.Fatalf("real --json emitted text or noise alongside the object: %v\nstdout first 15 lines:\n%s", err, firstNLines(stdout, 15))
			}
			if len(result.Settled) != 1 {
				t.Fatalf("real --json must group exactly one sender/owner pair: got %d", len(result.Settled))
			}
			entry := result.Settled[0]
			if entry.Count != 3 || entry.MessageID == "" {
				t.Fatalf("real --json does not name the same three old requests or carry a real id: %+v", entry)
			}
			assertSettleDeliveryProves(t, root, openers, entry.MessageID)
			// The new obligations are still owed.
			expectOnlyNewObligation(t, root, openers[3].id)
		} else {
			stdout, _ := captureOutput(t, func() error {
				return runThread([]string{"settle", "--root", root, "--me", "alpha", "--older-than", "24h"})
			})
			if strings.Contains(stdout, "{") {
				t.Fatalf("text output includes JSON prefix:\n%s", stdout)
			}
			if !strings.Contains(stdout, "settled 3 requests to beta in p2p/alpha__beta through "+openers[2].id+" (\"review 1\") as ") {
				t.Fatalf("text shape wrong:\n%s", stdout)
			}
			if !strings.Contains(stdout, "kept: 1 request newer than 24h") {
				t.Fatalf("singular kept form expected: %s", stdout)
			}
			assertSettleDeliveryProves(t, root, openers, "")
			expectOnlyNewObligation(t, root, openers[3].id)
		}
	}
}

func firstNLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}

// assertSettleDeliveryProves checks the marker is physically written in the
// two documented places, receipt status doesn't matter on an explicit route.
func TestThreadSettleOwnerWithdrawal(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	root, openers := buildOwnerWithdrawalFixture(t)
	stdout, errout := captureOutput(t, func() error {
		return runThread([]string{"settle", "--root", root, "--me", "user", "--requester", "alpha", "--thread", "p2p/alpha__beta", "--owed-by", "beta", "--older-than", "0", "--reason", "both seats retired"})
	})
	if errout != "" {
		t.Fatalf("stderr: %s", errout)
	}
	var markerID string
	if _, err := fmt.Sscanf(strings.TrimSpace(stdout), "settled 1 request to beta in p2p/alpha__beta through "+openers[0].id+" (%q) as %s", new(string), &markerID); err != nil {
		t.Fatalf("settle output: %q: %v", stdout, err)
	}
	raw, err := os.ReadFile(filepath.Join(fsq.AgentInboxNew(root, "beta"), markerID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	marker, err := format.ParseMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if marker.Header.Context["settled_for"] != "alpha" || marker.Header.Context["settlement_reason"] != "both seats retired" || marker.Header.Notify != format.NotifyPassive || !strings.Contains(marker.Body, "Owner withdrawn by user: both seats retired") {
		t.Fatalf("withdrawal evidence: %+v body=%q", marker.Header, marker.Body)
	}

	stdout, errout = captureOutput(t, func() error {
		return runThread([]string{"open", "--root", root, "--json", "--max-age", "336h"})
	})
	var remaining threadOpenResult
	if err := json.Unmarshal([]byte(stdout), &remaining); err != nil {
		t.Fatal(err)
	}
	// Exactly beta was selected: gamma keeps its sibling ask and the
	// separate human-owned question remains open in its original scope.
	if errout != "" || len(remaining.Obligations) != 3 || remaining.Obligations[0].OwedBy.Handle != "gamma" || remaining.Obligations[1].OwedBy.Handle != "user" || remaining.Obligations[2].OwedBy.Handle != "user" {
		t.Fatalf("withdrawal did not settle exactly the addressed pair: %s; stderr: %s", stdout, errout)
	}
	for _, ob := range remaining.Obligations {
		if ob.State == "acknowledged" || ob.LastActivity != nil {
			t.Fatalf("unselected sibling changed on withdrawal: %+v", ob)
		}
	}
	// Ordinary user requests settle without --requester or --reason.
	userRoot, _ := buildSettleFixture(t)
	if err := fsq.EnsureAgentDirs(userRoot, "user"); err != nil {
		t.Fatal(err)
	}
	id := settleTestID(time.Now().UTC().Add(-time.Hour), 0, "pid_user_self")
	userMessage := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: id, From: "user", To: []string{"beta"},
		Thread: "p2p/alpha__beta", Subject: "owner changed my mind", Created: time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano),
		Priority: format.PriorityNormal, Kind: format.KindTodo,
	}}
	raw, err = userMessage.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(fsq.AgentInboxNew(userRoot, "beta"), id+".md"),
		filepath.Join(fsq.AgentOutboxSent(userRoot, "user"), id+".md"),
	} {
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stdout, errout = captureOutput(t, func() error {
		return runThread([]string{"settle", "--root", userRoot, "--me", "user", "--older-than", "0"})
	})
	if errout != "" || !strings.Contains(stdout, "settled 1 request to beta") {
		t.Fatalf("ordinary user self-settlement: %s; stderr: %s", stdout, errout)
	}
	for _, selfArgs := range [][]string{
		{"settle", "--root", root, "--me", "user", "--older-than", "0"},
		{"settle", "--root", root, "--me", "user", "--requester", "user", "--older-than", "0"},
	} {
		userOut, userErr := captureOutput(t, func() error { return runThread(selfArgs) })
		if userOut != "Nothing to settle.\n" || userErr != "" {
			t.Fatalf("ordinary user self-settlement without owner withdrawal changed: %s; stderr: %s", userOut, userErr)
		}
	}
	stdout, _ = captureOutput(t, func() error {
		return runThread([]string{"--root", root, "--id", "p2p/alpha__beta", "--agents", "user,beta"})
	})
	if !strings.Contains(stdout, "withdrawn by owner for alpha: both seats retired") {
		t.Fatalf("thread missing withdrawal reason: %s", stdout)
	}
	stdout, _ = captureOutput(t, func() error {
		return runTrace([]string{"--root", root, "--json", openers[0].id})
	})
	var tr traceResult
	if err := json.Unmarshal([]byte(stdout), &tr); err != nil {
		t.Fatal(err)
	}
	for _, ev := range tr.Legs["thread"].Evidence {
		if ev.Relation != nil && ev.Relation.MessageID == markerID {
			if ev.Relation.Withdrawal == nil || ev.Relation.Withdrawal.Requester != "alpha" || ev.Relation.Withdrawal.Reason != "both seats retired" {
				t.Fatalf("trace lost the named owner withdrawal: %+v", ev)
			}
			return
		}
	}
	t.Fatalf("trace does not contain withdrawal marker: %s", stdout)
}

func TestThreadSettleAllRequestersIsDryRunUntilYes(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	root, openers := buildOwnerWithdrawalFixture(t)
	// A different requester in another thread and another seat's ask keep
	// bulk withdrawal from reusing one requester or owner for the whole root.
	extra := openers[1]
	extra.id = settleTestID(time.Now().UTC().Add(-2*time.Hour), 0, "pid_other_requester")
	extra.from, extra.to = "gamma", "beta"
	writeSettleTestOpener(t, root, extra, "p2p/beta__gamma")
	otherOwner := openers[2]
	otherOwner.id = settleTestID(time.Now().UTC().Add(-2*time.Hour), 0, "pid_other_owner")
	otherOwner.from, otherOwner.to = "alpha", "gamma"
	writeSettleTestOpener(t, root, otherOwner, "p2p/alpha__gamma")

	preview, errout := captureOutput(t, func() error {
		return runThread([]string{"settle", "--root", root, "--me", "user", "--owed-by", "beta", "--all-requesters", "--reason", "seat retired"})
	})
	for _, id := range []string{openers[0].id, extra.id} {
		if !strings.Contains(preview, id) {
			t.Fatalf("dry run omits %s: %s", id, preview)
		}
	}
	if errout != "" || !strings.Contains(preview, "p2p/alpha__beta") || !strings.Contains(preview, "p2p/beta__gamma") || strings.Contains(preview, otherOwner.id) {
		t.Fatalf("bulk dry-run selection: %s; stderr: %s", preview, errout)
	}
	files, err := filepath.Glob(filepath.Join(fsq.AgentInboxNew(root, "beta"), "*.md"))
	if err != nil || len(files) != 2 {
		t.Fatalf("dry run wrote a withdrawal: %d files, %v", len(files), err)
	}

	setOptionalEnv(t, envMe, "", false)
	written, errout := captureOutput(t, func() error {
		return runThread([]string{"settle", "--root", root, "--me", "user", "--owed-by", "beta", "--all-requesters", "--yes", "--reason", "seat retired"})
	})
	if errout != "" || !strings.Contains(written, openers[0].id) || !strings.Contains(written, extra.id) {
		t.Fatalf("bulk write results: %s; stderr: %s", written, errout)
	}
	stdout, _ := captureOutput(t, func() error {
		return runThread([]string{"open", "--root", root, "--json", "--max-age", "336h"})
	})
	var remaining threadOpenResult
	if err := json.Unmarshal([]byte(stdout), &remaining); err != nil {
		t.Fatal(err)
	}
	var betaOpen, otherOwnerOpen int
	for _, ob := range remaining.Obligations {
		if ob.OwedBy.Handle == "beta" {
			betaOpen++
		}
		if ob.Opener.ID == otherOwner.id {
			otherOwnerOpen++
		}
	}
	if betaOpen != 0 || otherOwnerOpen != 1 {
		t.Fatalf("bulk withdrawal left selected=%d other owner=%d: %s", betaOpen, otherOwnerOpen, stdout)
	}
	for _, requester := range []string{"alpha", "gamma"} {
		var found bool
		for _, path := range []string{fsq.AgentInboxNew(root, "beta"), fsq.AgentOutboxSent(root, "user")} {
			matches, err := filepath.Glob(filepath.Join(path, "*.md"))
			if err != nil {
				t.Fatal(err)
			}
			for _, match := range matches {
				raw, err := os.ReadFile(match)
				if err != nil {
					t.Fatal(err)
				}
				msg, err := format.ParseMessage(raw)
				if err != nil {
					t.Fatal(err)
				}
				if msg.Header.Context["settled_for"] == requester && msg.Header.Context["settlement_reason"] == "seat retired" {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("no withdrawal evidence for %s", requester)
		}
	}
}

func writeSettleTestOpener(t *testing.T, root string, opener testOpener, threadID string) {
	t.Helper()
	created, err := time.Parse(time.RFC3339Nano, opener.created)
	if err != nil {
		t.Fatal(err)
	}
	message := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: opener.id, From: opener.from, To: []string{opener.to},
		Thread: threadID, Subject: opener.subject, Created: created.Format(time.RFC3339Nano),
		Priority: format.PriorityNormal, Kind: opener.kind,
	}}
	raw, err := message.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(fsq.AgentInboxNew(root, opener.to), opener.id+".md"),
		filepath.Join(fsq.AgentOutboxSent(root, opener.from), opener.id+".md"),
	} {
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestThreadSettleRejectsSeatRequesterOverride(t *testing.T) {
	t.Setenv("AM_ME", "beta")
	err := runThread([]string{"settle", "--me", "user", "--requester", "alpha", "--thread", "p2p/alpha__beta", "--older-than", "0", "--reason", "not an owner"})
	if !strings.Contains(err.Error(), "refusing to act as reserved owner handle") || exitcode.GetExitCode(err) != exitcode.ExitContextMismatch {
		t.Fatalf("seat bypassed owner identity: %v (exit %d)", err, exitcode.GetExitCode(err))
	}
	setOptionalEnv(t, envMe, "", false)
	root, _ := buildOwnerWithdrawalFixture(t)
	err = runThread([]string{"settle", "--root", root, "--me", "beta", "--requester", "alpha", "--thread", "p2p/alpha__beta", "--older-than", "0"})
	if !strings.Contains(err.Error(), "requires --me user") || exitcode.GetExitCode(err) != exitcode.ExitUsage {
		t.Fatalf("seat could narrow another requester: %v", err)
	}
	paths, err := filepath.Glob(filepath.Join(fsq.AgentInboxNew(root, "beta"), "*.md"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("invalid requester command delivered %d files: %v", len(paths), err)
	}
}

func TestThreadSettleOwnerProofRejectsAgentSession(t *testing.T) {
	operations := []struct {
		name  string
		setup func(*testing.T) (string, []string)
	}{
		{name: "self", setup: func(t *testing.T) (string, []string) {
			root := initializedSendMailboxRoot(t, reservedHumanHandle, "beta")
			runSendJSONForTest(t, "--root", root, "--me", reservedHumanHandle, "--to", "beta", "--thread", "owner-self", "--kind", "todo", "--body", "owner request", "--json")
			return root, []string{"settle", "--root", root, "--me", reservedHumanHandle, "--older-than", "0"}
		}},
		{name: "supersede", setup: func(t *testing.T) (string, []string) {
			root := initializedSendMailboxRoot(t, "alpha", "beta", reservedHumanHandle)
			runSendJSONForTest(t, "--root", root, "--me", "alpha", "--to", "beta", "--thread", "old-work", "--kind", "todo", "--body", "old request", "--json")
			successor := runSendJSONForTest(t, "--root", root, "--me", "alpha", "--to", "beta", "--thread", "new-work", "--kind", "todo", "--body", "new request", "--json")
			return root, []string{"settle", "--root", root, "--me", reservedHumanHandle, "--requester", "alpha", "--thread", "old-work", "--superseded-by", successor["id"].(string), "--reason", "work moved"}
		}},
		{name: "chat settlement", setup: func(t *testing.T) (string, []string) {
			root := initializedSendMailboxRoot(t, "alpha", reservedHumanHandle)
			runSendJSONForTest(t, "--root", root, "--me", "alpha", "--to", reservedHumanHandle, "--thread", "choose", "--kind", "question", "--body", "Which path?", "--json")
			chat := runSendJSONForTest(t, "--root", root, "--me", reservedHumanHandle, "--to", "alpha", "--thread", "terminal-chat", "--kind", "status", "--notify", "passive", "--body", "Use the existing path.", "--json")
			return root, []string{"settle", "--root", root, "--me", reservedHumanHandle, "--requester", "alpha", "--thread", "choose", "--superseded-by", chat["id"].(string), "--reason", "answered in the terminal"}
		}},
		{name: "withdraw", setup: func(t *testing.T) (string, []string) {
			root, _ := buildOwnerWithdrawalFixture(t)
			return root, []string{"settle", "--root", root, "--me", reservedHumanHandle, "--requester", "alpha", "--thread", "p2p/alpha__beta", "--owed-by", "beta", "--older-than", "0", "--reason", "both seats retired"}
		}},
	}
	for _, operation := range operations {
		t.Run(operation.name, func(t *testing.T) {
			clearSendMailboxTestEnv(t)
			root, args := operation.setup(t)
			setOptionalEnv(t, envMe, "", false)
			before := threadSettleOwnerWriteSnapshot(t, root)
			for _, marker := range ownerProofAgentMarkers() {
				t.Run(marker, func(t *testing.T) {
					t.Setenv(marker, "plain-agent-session")
					err := runThread(args)
					if err == nil || GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), "outside an agent session") {
						t.Fatalf("agent settlement error = %v (exit %d)", err, GetExitCode(err))
					}
					if after := threadSettleOwnerWriteSnapshot(t, root); after != before {
						t.Fatalf("agent settlement changed owner files:\nbefore: %s\nafter:  %s", before, after)
					}
				})
			}
		})
	}
}

func threadSettleOwnerWriteSnapshot(t *testing.T, root string) string {
	t.Helper()
	var files []string
	for _, dir := range []string{fsq.AgentInboxNew(root, "beta"), fsq.AgentOutboxSent(root, reservedHumanHandle)} {
		matches, err := filepath.Glob(filepath.Join(dir, "*.md"))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, matches...)
	}
	return strings.Join(files, "\n")
}

func buildOwnerWithdrawalFixture(t *testing.T) (string, []testOpener) {
	t.Helper()
	root, openers := buildSettleFixture(t)
	for _, id := range []string{openers[1].id, openers[2].id, openers[3].id} {
		for _, folder := range []string{fsq.AgentInboxNew(root, "beta"), fsq.AgentOutboxSent(root, "alpha")} {
			if err := os.Remove(filepath.Join(folder, id+".md")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := fsq.EnsureAgentDirs(root, "user"); err != nil {
		t.Fatal(err)
	}
	// Review of o7s6: the owner is also an ordinary requester. Withdrawing
	// one agent's request must not settle a separate question owed by user.
	humanAsk := openers[3]
	humanAsk.id = settleTestID(time.Now().UTC().Add(-time.Hour), 0, "pid_human_ask")
	humanAsk.from, humanAsk.to = "alpha", "user"
	humanAsk.kind, humanAsk.subject = format.KindQuestion, "retain this owner decision"
	message := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: humanAsk.id, From: humanAsk.from, To: []string{humanAsk.to},
		Thread: "p2p/alpha__beta", Subject: humanAsk.subject, Created: time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano),
		Priority: format.PriorityNormal, Kind: humanAsk.kind,
	}}
	raw, err := message.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, "user"), humanAsk.id+".md"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root, "alpha"), humanAsk.id+".md"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// One opener has two addressees. Beta's withdrawal must leave its
	// sibling gamma obligation open (codex-lead review of o7s6 round 2).
	if err := fsq.EnsureAgentDirs(root, "gamma"); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(filepath.Join(fsq.AgentInboxNew(root, "beta"), openers[0].id+".md"))
	if err != nil {
		t.Fatal(err)
	}
	message, err = format.ParseMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	message.Header.To = []string{"beta", "gamma", "user"}
	message.Header.Kind = format.KindQuestion
	raw, err = message.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{
		fsq.AgentInboxNew(root, "beta"), fsq.AgentInboxNew(root, "gamma"), fsq.AgentOutboxSent(root, "alpha"),
	} {
		if err := os.WriteFile(filepath.Join(folder, openers[0].id+".md"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root, openers[:3]
}

func assertSettleDeliveryProves(t *testing.T, root string, openers []testOpener, wantID string) {
	t.Helper()
	ownerFiles, err := filepath.Glob(filepath.Join(fsq.AgentInboxNew(root, "beta"), "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	wantLen := len(openers) + 1
	if len(ownerFiles) != wantLen {
		t.Fatalf("owner inbox count = %d; want %d (the four todos + the marker)", len(ownerFiles), wantLen)
	}
	for _, path := range ownerFiles {
		if wantID != "" && filepath.Base(path) != wantID+".md" {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var header format.Message
		parsed, err := format.ParseMessage(raw)
		if err != nil {
			t.Fatal(err)
		}
		header = parsed
		if header.Header.Kind == format.KindDecision && strings.Contains(string(raw), "settled-through") {
			if header.Header.Notify != format.NotifyPassive {
				t.Fatalf("settlement wakes the owner: %q", header.Header.Notify)
			}
			return
		}
		_ = header
	}
	t.Fatal("no settled-through decision in beta/inbox/new")
}

func expectOnlyNewObligation(t *testing.T, root, id string) {
	t.Helper()
	stdout, errout := captureOutput(t, func() error {
		return runThread([]string{"open", "--json", "--root", root, "--max-age", "336h"})
	})
	var opened threadOpenResult
	if err := json.Unmarshal([]byte(stdout), &opened); err != nil {
		t.Fatalf("thread open output: %v\nstdout=%s\nstderr=%s", err, stdout, errout)
	}
	for _, ob := range opened.Obligations {
		if ob.OwedBy.Handle == "beta" && ob.Thread == "p2p/alpha__beta" {
			if ob.Opener.ID != id && ob.State != "closed" {
				t.Fatalf("unexpected survivor: %+v", ob)
			}
		}
	}
}

// settleTestID names a fixture message by a time relative to now. A message
// id carries its time, and a scan skips ids older than the obligation window,
// so a fixed date in an id makes the fixture disappear on a later day.
func settleTestID(base time.Time, second int, tail string) string {
	at := base.UTC().Truncate(time.Minute).Add(time.Duration(second) * time.Second)
	return at.Format("2006-01-02T15-04-05.000Z") + "_" + tail
}

func buildSettleFixture(t *testing.T) (root string, openers []testOpener) {
	t.Helper()
	root = filepath.Join(t.TempDir(), "queue")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"alpha", "beta"} {
		if err := fsq.EnsureAgentDirs(root, h); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().UTC().Add(-48 * time.Hour)
	fresh := time.Now().UTC().Add(-time.Second)
	type in struct {
		id, kind, subject string
		createdAt         time.Time
	}
	openers = []testOpener{}
	wants := []in{
		{settleTestID(old, 0, "pid1_t1"), format.KindTodo, "todo 1", old},
		{settleTestID(old, 1, "pid2_t2"), format.KindTodo, "todo 2", old},
		{settleTestID(old, 2, "pid3_t3"), format.KindReviewRequest, "review 1", old},
		{settleTestID(old, 3, "pid4_t4"), format.KindTodo, "todo 4", fresh},
	}
	for _, in := range wants {
		e := format.Message{Header: format.Header{
			Schema: format.CurrentSchema,
			ID:     in.id, From: "alpha", To: []string{"beta"}, Thread: "p2p/alpha__beta",
			Subject: in.subject, Created: in.createdAt.UTC().Format(time.RFC3339Nano),
			Priority: format.PriorityNormal, Kind: in.kind}}
		raw, err := e.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "agents", "beta", "inbox", "new", in.id+".md"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "agents", "alpha", "outbox", "sent", in.id+".md"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		openers = append(openers, testOpener{id: in.id, from: "alpha", to: "beta", kind: in.kind, subject: in.subject, created: in.createdAt.UTC().Format(time.RFC3339Nano)})
	}
	return root, openers
}

// Bead dtyx.3 lead ruling 1: the plaintext thread-open view summarizes
// ambiguous replies once per sender with a count.
func TestThreadOpenPlaintextAmbiguousBySenderOneLine(t *testing.T) {
	root := filepath.Join(t.TempDir(), defaultCoopRoot, "s1")
	messages := []threadOpenMessage{
		{name: "p", from: "beta@s1", to: "alpha@s1", thread: "x", kind: format.KindTodo, refs: []string{"l"}, at: 20 * time.Second},
		{name: "s1", from: "alpha@s1", to: "beta@s1", kind: format.KindTodo, refs: []string{"p"}, thread: "x", at: 21 * time.Second},
		{name: "s2", from: "alpha@s1", to: "beta@s1", kind: format.KindTodo, refs: []string{"p"}, thread: "x", at: 22 * time.Second},
		{name: "s3", from: "alpha@s1", to: "beta@s1", kind: format.KindTodo, refs: []string{"p"}, thread: "x", at: 23 * time.Second},
		{name: "l", from: "beta@s1", to: "alpha@s1", thread: "x", kind: format.KindTodo, at: 40 * time.Second},
	}
	writeThreadOpenMessages(t, filepath.Dir(root), messages, func(i int, m threadOpenMessage) time.Time {
		return time.Now().UTC().Add(m.at)
	})
	sout, _ := captureOutput(t, func() error {
		return runThread([]string{"open", "--root", root})
	})
	got := 0
	for _, line := range strings.Split(sout, "\n") {
		if strings.HasPrefix(line, "ambiguous:") {
			got++
		}
	}
	if got != 2 {
		t.Fatalf("ambiguous summary lines = %d; want 2 (one for each sender)\n%s", got, sout)
	}
	if !strings.Contains(sout, "3 messages from alpha") || !strings.Contains(sout, "1 messages from beta") {
		t.Fatalf("summary lines must carry the sender and its count:\n%s", sout)
	}
	if !strings.Contains(sout, "see --json") {
		t.Fatalf("summary line must point at the JSON output:\n%s", sout)
	}
}

// A request from another project's agent that has my handle is not mine to
// settle. Seen in the live run of 0.146.0 on 2026-11-15: the command
// selected by handle alone and offered to settle requests that an agent
// named like the caller, in two other projects, had asked.
func TestThreadSettleLeavesAnotherProjectsRequestsWithMyHandle(t *testing.T) {
	root := filepath.Join(t.TempDir(), "queue")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"alpha", "beta"} {
		if err := fsq.EnsureAgentDirs(root, h); err != nil {
			t.Fatal(err)
		}
	}
	id := settleTestID(time.Now().UTC().Add(-72*time.Hour), 0, "pid1_other")
	msg := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: id, From: "alpha", To: []string{"beta"},
		ReplyProject: "other-project", Thread: "p2p/other-project:alpha__beta",
		Subject:  "asked by the other project's alpha",
		Created:  time.Now().UTC().Add(-72 * time.Hour).Format(time.RFC3339Nano),
		Priority: format.PriorityNormal, Kind: format.KindTodo,
	}}
	raw, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	inbox := fsq.AgentInboxNew(root, "beta")
	if err := os.WriteFile(filepath.Join(inbox, id+".md"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// The request is open, and its requester is the other project's alpha.
	openOut, _ := captureOutput(t, func() error { return runThread([]string{"open", "--json", "--root", root}) })
	var open threadOpenResult
	if err := json.Unmarshal([]byte(openOut), &open); err != nil {
		t.Fatalf("thread open: %v\n%s", err, openOut)
	}
	if len(open.Obligations) != 1 || open.Obligations[0].OwedTo.Project != "other-project" {
		t.Fatalf("fixture: want one open request owed to other-project's alpha, got %s", openOut)
	}

	stdout, _ := captureOutput(t, func() error {
		return runThread([]string{"settle", "--root", root, "--me", "alpha", "--older-than", "0"})
	})
	if stdout != "Nothing to settle.\n" {
		t.Fatalf("settle stdout = %q, want %q", stdout, "Nothing to settle.\n")
	}
	if sent, _ := filepath.Glob(filepath.Join(fsq.AgentOutboxSent(root, "alpha"), "*.md")); len(sent) != 0 {
		t.Fatalf("alpha sent %d messages, want none", len(sent))
	}
	if got, _ := filepath.Glob(filepath.Join(inbox, "*.md")); len(got) != 1 {
		t.Fatalf("beta's inbox holds %d messages, want only the request", len(got))
	}
}

func TestThreadSettleRejectsReplacementFromAnotherRequester(t *testing.T) {
	root := initializedSendMailboxRoot(t, "alpha", "beta")
	runSendJSONForTest(t, "--root", root, "--me", "alpha", "--to", "beta", "--thread", "old-work", "--kind", "todo", "--subject", "old work", "--body", "old work", "--json")
	b := runSendJSONForTest(t, "--root", root, "--me", "beta", "--to", "alpha", "--thread", "new-work", "--kind", "todo", "--subject", "new work", "--body", "new work", "--json")
	err := runThread([]string{"settle", "--root", root, "--me", "alpha", "--thread", "old-work", "--superseded-by", b["id"].(string), "--reason", "work moved"})
	if exitcode.GetExitCode(err) != exitcode.ExitUsage || !strings.Contains(err.Error(), "from alpha") {
		t.Fatalf("foreign successor: %v", err)
	}
	for _, dir := range []string{fsq.AgentOutboxSent(root, "alpha"), fsq.AgentInboxNew(root, "beta")} {
		files, err := os.ReadDir(dir)
		if err != nil || len(files) != 1 {
			t.Fatalf("expected only the original request in %s, got %v: %v", dir, files, err)
		}
	}
}
