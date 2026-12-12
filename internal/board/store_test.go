package board

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestApplyRefusesUnknownMessageKeys(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	t.Setenv("HOME", base)
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	before, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"dismiss", "cancel"} {
		for _, key := range []string{base + "#missing", "0123456789ab#missing"} {
			if _, err := store.Apply(ctx, OwnerAction{Kind: kind, Scope: "action", MessageKey: key}); err == nil || !strings.Contains(err.Error(), "message not found") {
				t.Fatalf("%s with unknown key %q: %v", kind, key, err)
			}
			after, err := store.Read()
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(after, before) {
				t.Fatalf("%s with unknown key %q wrote a snapshot", kind, key)
			}
		}
	}
}

func TestHistoryPublicationDetailRefusesWrappedFilesystemErrors(t *testing.T) {
	const private = "/private/project/evidence.json"
	err := fmt.Errorf("read %s: %w", private, evidenceBoundError{excess: 1})
	if got := historyPublicationDetail(err); got != "message history publication stopped" || strings.Contains(got, private) {
		t.Fatalf("history publication detail = %q", got)
	}
	if got := historyPublicationDetail(evidenceBoundError{excess: 1}); !strings.Contains(got, errEvidenceBound.Error()) {
		t.Fatalf("safe evidence-bound reason was lost: %q", got)
	}
}

// The first reconciliation slice publishes permanent tasks and exact owner
// corrections. The old source-per-refresh model had no durable admission or
// cancellation state, so replay restored withdrawn asks and replaced identity.
func TestPublishedTasksKeepIdentityAndOwnerCorrections(t *testing.T) {
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", base)
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	ref, _ := Bead("demo-a1b")
	ask := Message{Namespace: base, Copies: []MessageCopy{{Root: base}}, Key: base + "#ask", Root: base, ID: "ask", Thread: "feature", Subject: "Review feature", Kind: "review_request", Body: "Review the result"}
	withdrawal := Message{Namespace: base, Copies: []MessageCopy{{Root: base}}, Key: base + "#withdrawal", Root: base, ID: "withdrawal", Thread: "feature", Kind: "decision", Body: "Withdraw this review request"}
	var evidence [][]byte
	for _, target := range []*Message{&ask, &withdrawal} {
		entry := thread.Entry{ID: target.ID, Thread: target.Thread, Subject: target.Subject, Kind: target.Kind, Body: target.Body}
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		target.EvidenceHash = hex.EncodeToString(sum[:])
		evidence = append(evidence, raw)
	}
	acquisition := Acquisition{ProjectID: initial.ProjectID, Evidence: evidence, Input: Input{Dir: base, Known: map[string]string{"demo-a1b": "in_progress"}, Results: []NamedResult{{Name: "beads", Result: Result{Status: StatusOK, Namespace: filepath.Join(base, ".beads"), ObservedAt: now, Items: []Item{{Ref: ref, Title: "Deliver feature", State: StateActive, Owner: Owner{Kind: OwnerAgent, Handle: "worker"}, Structural: true}}}}}}, Messages: []Message{ask, withdrawal}}
	if err = store.Commit(ctx, acquisition); err != nil {
		t.Fatal(err)
	}
	first, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Tasks) != 1 {
		t.Fatalf("native task count = %d", len(first.Tasks))
	}
	var nativeID string
	for id := range first.Tasks {
		nativeID = id
	}
	model := first.Project(DefaultConfig(), now, "test")
	// Live board: relative source ages used the old publication time.
	if !model.GeneratedAt.Equal(now) || !model.PublishedAt.Equal(first.PublishedAt) {
		t.Fatal("projection time and snapshot publication time must remain separate")
	}
	if requestCount(model) != 1 {
		t.Fatalf("request count = %d", requestCount(model))
	}
	// A path-free public message key resolves to its exact private source key.
	if _, err = store.Apply(ctx, OwnerAction{Kind: "attach", TaskID: nativeID, MessageKey: publicMessageKey(ask.Key)}); err != nil {
		t.Fatal(err)
	}
	// Wave1 review: one message may support independent outcomes. Record the
	// two admitted outcomes as a stored story; anchors, not attachment
	// membership, own permanent identity. The retire-list response from
	// Store.Apply explicitly rejects a new admit write.
	firstOutcome := "task-correction-outcome-a"
	secondOutcome := "task-correction-outcome-b"
	if err = store.update(ctx, func(s *Snapshot) error {
		for _, rec := range []struct{ id, anchor, title string }{{firstOutcome, "operator:outcome-a", "Deliver related outcome"}, {secondOutcome, "operator:outcome-b", "Deliver other outcome"}} {
			s.Anchors[rec.anchor] = rec.id
			s.Tasks[rec.id] = Task{ID: rec.id, Title: rec.title, Authority: "operator", AdmissionAnchors: []string{rec.anchor}, OwnerFact: Item{Title: rec.title, State: StateRequested, Owner: Owner{Kind: OwnerNone}, Structural: true, Source: "operator", UpdatedAt: time.Now().UTC(), Reason: Reason{Field: "admission", Text: "Explicitly admitted; next action needs owner assignment", Since: time.Now().UTC()}}, Attachments: []string{ask.Key}}
		}
		s.Dismissed[ask.Key] = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Apply(ctx, OwnerAction{Kind: "admit", MessageKey: ask.Key}); err == nil {
		t.Fatal("retired admit writer still creates task admissions")
	}
	for _, kind := range []string{"cancel", "reopen"} {
		if _, err = store.Apply(ctx, OwnerAction{Kind: kind, Scope: "task", TaskID: nativeID}); err == nil {
			t.Fatalf("retired %s writer still mutates a task", kind)
		}
	}
	if firstOutcome == nativeID || secondOutcome == nativeID || firstOutcome == secondOutcome {
		t.Fatal("stored anchors collided")
	}
	bound, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{nativeID, firstOutcome, secondOutcome} {
		if len(bound.Tasks[id].Attachments) != 1 {
			t.Fatal("attachment removed another task binding")
		}
	}
	if _, err = store.Apply(ctx, OwnerAction{Kind: "detach", TaskID: firstOutcome, MessageKey: publicMessageKey(ask.Key)}); err != nil {
		t.Fatal(err)
	}
	// Review of owner writer retirement: Apply itself must reject move; the
	// replacement write sequence is detach then attach to the same exact key.
	if _, err = store.Apply(ctx, OwnerAction{Kind: "move", MessageKey: ask.Key}); err == nil {
		t.Fatal("retired move write still mutates attachments")
	}
	if _, err = store.Apply(ctx, OwnerAction{Kind: "detach", TaskID: secondOutcome, MessageKey: ask.Key}); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Apply(ctx, OwnerAction{Kind: "attach", TaskID: firstOutcome, MessageKey: ask.Key}); err != nil {
		t.Fatal(err)
	}
	corrected, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(corrected.Tasks[nativeID].Attachments) != 1 || len(corrected.Tasks[firstOutcome].Attachments) != 1 || len(corrected.Tasks[secondOutcome].Attachments) != 0 {
		t.Fatal("scoped correction changed another binding")
	}
	if err = store.update(ctx, func(s *Snapshot) error {
		for _, id := range []string{firstOutcome, secondOutcome} {
			t := s.Tasks[id]
			t.Cancelled = true
			s.Tasks[id] = t
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A worktree change with the same database namespace reuses native identity.
	acquisition.Input.Dir = filepath.Join(base, "another-worktree")
	if err = store.Commit(ctx, acquisition); err != nil {
		t.Fatal(err)
	}
	replayed, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(replayed.Tasks) != 3 {
		t.Fatal("worktree created a second native task")
	}
	otherStore := acquisition
	otherStore.Input.Results = append([]NamedResult(nil), acquisition.Input.Results...)
	otherStore.Input.Results[0].Result.Namespace = filepath.Join(base, "different-database")
	if err = store.Commit(ctx, otherStore); err != nil {
		t.Fatal(err)
	}
	distinct, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(distinct.Tasks) != 4 {
		t.Fatal("distinct databases merged by bead ID")
	}
	if err = store.update(ctx, func(s *Snapshot) error {
		for id, task := range s.Tasks {
			if id != nativeID && task.Authority != "operator" {
				task.Cancelled = true
				s.Tasks[id] = task
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Keep the existing withdrawal's read assertions as a stored record.
	if err = store.update(ctx, func(s *Snapshot) error {
		s.Withdrawals[ask.Key] = withdrawal.Key
		s.ActionCancelled[ask.Key] = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = store.update(ctx, func(s *Snapshot) error { t := s.Tasks[nativeID]; t.Cancelled = true; s.Tasks[nativeID] = t; return nil }); err != nil {
		t.Fatal(err)
	}
	if err = store.Commit(ctx, acquisition); err != nil {
		t.Fatal(err)
	}
	replay, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(replay.Tasks) != 4 || !replay.Tasks[nativeID].Cancelled || !replay.ActionCancelled[ask.Key] {
		t.Fatal("source replay changed identity or owner cancellations")
	}
	if err = store.update(ctx, func(s *Snapshot) error {
		t := s.Tasks[nativeID]
		t.Cancelled = false
		s.Tasks[nativeID] = t
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	model = reopened.Project(DefaultConfig(), now, "test")
	cards := 0
	for _, column := range model.Columns {
		for _, card := range column.Cards {
			cards++
			if card.ID != nativeID || len(card.Attachments) != 1 || !card.Attachments[0].Cancelled {
				t.Fatalf("wrong unified task card: %+v", card)
			}
			if !strings.Contains(strings.Join(card.Marks, " "), "execution not observed") {
				t.Fatal("tracker progress presented as observed execution")
			}
		}
	}
	if cards != 1 || requestCount(model) != 0 {
		t.Fatalf("cards=%d requests=%d", cards, requestCount(model))
	}
	for _, render := range []func(*bytes.Buffer) error{func(b *bytes.Buffer) error { return WriteCardText(b, model, model.FlowCards()[nativeID], "") }, func(b *bytes.Buffer) error { return WriteHTML(b, model, "") }, func(b *bytes.Buffer) error { return json.NewEncoder(b).Encode(model) }} {
		var output bytes.Buffer
		if err = render(&output); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(output.String(), "Deliver feature") || !strings.Contains(output.String(), "Review feature") || !strings.Contains(output.String(), nativeID) {
			t.Fatal("face omitted unified task or exact attachment")
		}
	}
	checkNativeAdmission(t, ctx)
	checkLegacyIdentityMigration(t, store, ctx, ask.Key)
	// Snapshot capacity reserves room for a coverage-only publication and
	// leaves all previously acknowledged corrections and IDs intact.
	oversized := acquisition
	oversized.Input.Results = append([]NamedResult{}, acquisition.Input.Results...)
	oversized.Input.Results = append(oversized.Input.Results, NamedResult{Name: "large-source", Result: Result{Detail: strings.Repeat("x", snapshotLimit-snapshotReserve)}})
	if err = store.Commit(ctx, oversized); !errors.Is(err, errSnapshotBound) {
		t.Fatalf("snapshot capacity: %v", err)
	}
	capacityState, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(capacityState.Tasks) != 4 || !capacityState.ActionCancelled[ask.Key] {
		t.Fatal("snapshot capacity lost IDs or corrections")
	}
	gap := false
	for _, source := range capacityState.Input.Results {
		if source.Name == "board-capacity" && source.Result.Coverage.Partial() {
			gap = true
		}
	}
	if !gap {
		t.Fatal("snapshot capacity kept healthy coverage")
	}
	// A live writer's pending marker is not an abandoned publication. Readers
	// wait cancellably on the lock before they classify the store.
	release, ok, err := lock.TryExclusive(filepath.Join(store.Dir, "writer.lock"))
	if err != nil || !ok {
		t.Fatalf("lock: %v", err)
	}
	if err = os.WriteFile(filepath.Join(store.Dir, "write-pending"), []byte("pending"), 0o600); err != nil {
		release()
		t.Fatal(err)
	}
	waiting, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	_, err = store.ReadContext(waiting)
	cancel()
	release()
	if !errors.Is(err, lock.ErrStopped) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("busy reader returned %v", err)
	}
	if err = os.Remove(filepath.Join(store.Dir, "write-pending")); err != nil {
		t.Fatal(err)
	}
	// Wave1 review: a full evidence store must publish incomplete coverage
	// while retaining task IDs and corrections, then stop autonomous ingestion.
	// Review of the disk bounds, round 3, finding 5: one blob past the
	// snapshot bound reaches the evidence bound without filling the disk.
	over := acquisition
	over.Evidence = append(append([][]byte{}, acquisition.Evidence...), bytes.Repeat([]byte("x"), snapshotLimit+1))
	var privateLogs bytes.Buffer
	previousLog, previousFlags := log.Writer(), log.Flags()
	log.SetOutput(&privateLogs)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(previousLog); log.SetFlags(previousFlags) })
	if err = store.Commit(ctx, over); !errors.Is(err, errEvidenceBound) {
		t.Fatalf("full evidence store: %v", err)
	}
	if !strings.Contains(privateLogs.String(), errEvidenceBound.Error()) {
		t.Fatalf("private history publication log lost the raw cause: %q", privateLogs.String())
	}
	bounded, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(bounded.Tasks) != 4 || !bounded.ActionCancelled[ask.Key] {
		t.Fatal("evidence bound lost identities or correction")
	}
	foundGap := false
	for _, result := range bounded.Input.Results {
		if result.Name == "amq-history" && result.Result.Status == StatusDegraded && result.Result.Coverage.Partial() {
			foundGap = true
		}
	}
	if !foundGap {
		t.Fatal("evidence bound kept healthy coverage")
	}
	// Inline body text cannot hide missing or corrupted immutable evidence.
	evidencePath := filepath.Join(store.Dir, "evidence", ask.EvidenceHash+".json")
	original, err := os.ReadFile(evidencePath)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(evidencePath); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Read(); err == nil {
		t.Fatal("missing evidence accepted")
	}
	if _, err = store.Apply(ctx, OwnerAction{Kind: "reopen", Scope: "task", TaskID: nativeID}); err == nil {
		t.Fatal("owner correction accepted unverified evidence")
	}
	if err = os.WriteFile(evidencePath, []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Read(); err == nil {
		t.Fatal("corrupt evidence accepted")
	}
	if err = os.WriteFile(evidencePath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Read(); err != nil {
		t.Fatal(err)
	}
	// Authority review: a captured acquisition and long-lived reader must stop
	// when an explicitly initialized replacement has a different project ID.
	pinned := store
	pinned.ProjectID = initial.ProjectID
	preserved := store.Dir + "-preserved"
	if err = os.Rename(store.Dir, preserved); err != nil {
		t.Fatal(err)
	}
	if err = store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = pinned.ReadContext(ctx); !errors.Is(err, ErrProjectChanged) {
		t.Fatalf("pinned reader accepted replacement project: %v", err)
	}
	if err = store.Commit(ctx, acquisition); !errors.Is(err, ErrProjectChanged) {
		t.Fatalf("old evidence acquisition accepted replacement project: %v", err)
	}
	withoutEvidence := acquisition
	withoutEvidence.Evidence = nil
	if err = store.Commit(ctx, withoutEvidence); !errors.Is(err, ErrProjectChanged) {
		t.Fatalf("old acquisition committed into replacement project: %v", err)
	}
	replacement, err := store.ReadContext(ctx)
	if err != nil || replacement.ProjectID == initial.ProjectID || replacement.Generation != 1 || len(replacement.Tasks) != 0 {
		t.Fatalf("replacement project changed after rejected acquisition: %v", err)
	}
	if _, err = os.Stat(filepath.Join(store.Dir, "evidence")); !os.IsNotExist(err) {
		t.Fatal("old acquisition staged evidence into replacement project")
	}
	preservedStore := store
	preservedStore.Dir = preserved
	prior, err := preservedStore.ReadContext(ctx)
	if err != nil || len(prior.Tasks) != 4 || !prior.ActionCancelled[ask.Key] {
		t.Fatalf("replacement lost preserved task identities or correction: %v", err)
	}
}

// Seen in the live run of PR #1548 on 2026-11-18: the old snapshot's
// message had no reply_by, but its evidence had one. The checked evidence
// supplies that field instead of rejecting the entire old snapshot.
func TestOldSnapshotWithoutReplyByReadsDeadlineFromEvidence(t *testing.T) {
	base := t.TempDir()
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	const deadline = "2026-11-18T17:35:00Z"
	now := time.Date(2026, 11, 18, 18, 0, 0, 0, time.UTC)
	state.PublishedAt = now
	entry := thread.Entry{ID: "clock", Thread: "clock", Subject: "a question", Kind: "question", From: "lead", To: []string{"worker"}, Created: now.Add(-time.Hour).Format(time.RFC3339), ReplyBy: deadline}
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:])
	message := MessageFromEntry(state.BaseRoot, base, "", entry, hash)
	message.ReplyBy = ""
	state.Messages = map[string]Message{message.Key: message}
	if err = os.MkdirAll(filepath.Join(store.Dir, "evidence"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(store.Dir, "evidence", message.EvidenceHash+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	stateBytes, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(store.Dir, "snapshot.json"), stateBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	read, err := store.Read()
	if err != nil {
		t.Fatalf("old snapshot with a deadline only in evidence: %v", err)
	}
	if got := read.Messages[message.Key].ReplyBy; got != deadline {
		t.Fatalf("reply_by = %q, want %q from evidence", got, deadline)
	}
	// r414: check lost this timed agent obligation when the read became lazy.
	view, err := store.ReadView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	model := view.ProjectCheck(cfg, now, Freshness{})
	if err := view.EvidenceError(); err != nil {
		t.Fatal(err)
	}
	problems, err := Check(model, cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		if problem.Kind == ProblemReplyOverdue && problem.Request == message.Key {
			return
		}
	}
	t.Fatalf("check omitted overdue request %s: %v", message.Key, problems)
}

// The ratified design review observed that cache loss would allocate fresh
// task IDs. An initialized store with missing state must require recovery.
func TestMissingPublishedStateRequiresRecovery(t *testing.T) {
	base := t.TempDir()
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(store.Dir, "snapshot.json")); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Read(); err == nil {
		t.Fatal("missing published state accepted")
	}
	if err = store.Init(context.Background()); err == nil {
		t.Fatal("initialized store silently reset")
	}
}

// Native-wave review: a grant removed during acquisition cannot admit tasks;
// goal replacement and identical task IDs in separate lists keep identities.
func checkNativeAdmission(t *testing.T, ctx context.Context) {
	t.Helper()
	base := t.TempDir()
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	key, err := store.BindClaudeList(ctx, home, "team", false)
	if err != nil {
		t.Fatal(err)
	}
	before, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	grant := before.ClaudeLists[key]
	item := Item{Ref: Ref{Kind: "claude-task", ID: "1"}, Namespace: key, Container: "team", BindingRevision: grant.Revision, Title: "Deliver Claude task", State: StateActive, Owner: Owner{Kind: OwnerUnmapped, Display: "native-owner"}, Structural: true}
	acquisition := Acquisition{ProjectID: before.ProjectID, Input: Input{Results: []NamedResult{{Name: "claude-tasks", Result: Result{Status: StatusOK, Items: []Item{item}, NativeScopes: map[string]NativeScope{key: {Complete: true, BindingRevision: grant.Revision}}}}}}}
	if _, err = store.BindClaudeList(ctx, home, "team", true); err != nil {
		t.Fatal(err)
	}
	if err = store.Commit(ctx, acquisition); err != nil {
		t.Fatal(err)
	}
	rejected, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(rejected.Tasks) != 0 {
		t.Fatal("removed native binding admitted task")
	}
	if _, err = store.BindClaudeList(ctx, home, "team", false); err != nil {
		t.Fatal(err)
	}
	bound, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	item.BindingRevision = bound.ClaudeLists[key].Revision
	acquisition.Input.Results[0].Result.Items = []Item{item}
	acquisition.Input.Results[0].Result.NativeScopes[key] = NativeScope{Complete: true, BindingRevision: item.BindingRevision}
	if err = store.Commit(ctx, acquisition); err != nil {
		t.Fatal(err)
	}
	goal := Item{Ref: Ref{Kind: "codex-goal", ID: "119f0000-0000-4000-8000-000000000001"}, Container: "019f0000-0000-7000-8000-000000000001", Namespace: home, Title: "Deliver Codex goal", State: StateActive, Structural: true}
	native := Acquisition{ProjectID: before.ProjectID, Input: Input{Results: []NamedResult{{Name: "codex-goals", Result: Result{Status: StatusOK, Items: []Item{goal}, NativeScopes: map[string]NativeScope{home: {Complete: true}}}}, {Name: "amq", Result: Result{Status: StatusOK, Items: []Item{{Ref: Ref{Kind: "bead", ID: "fake-a1"}, Namespace: home, Title: "Unadmitted request", Structural: true}}}}}}}
	if err = store.Commit(ctx, native); err != nil {
		t.Fatal(err)
	}
	first, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Tasks) != 2 {
		t.Fatal("native allowlist admitted a generic structural row")
	}
	var goalID string
	for id, task := range first.Tasks {
		if task.Fact.Source == "codex-goals" {
			goalID = id
		}
	}
	goal.Ref.ID = "119f0000-0000-4000-8000-000000000002"
	native.Input.Results[0].Result.Items = []Item{goal}
	if err = store.Commit(ctx, native); err != nil {
		t.Fatal(err)
	}
	replaced, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(replaced.Tasks) != 3 || replaced.Tasks[goalID].Cancelled || !replaced.Tasks[goalID].SourceMissing {
		t.Fatal("goal replacement changed permanent identity or cancellation")
	}
	model := replaced.Project(DefaultConfig(), time.Now(), "test")
	if len(model.Historical) != 1 || model.Historical[0].ID != goalID || model.Historical[0].Items[0].State != StateActive {
		t.Fatal("uncancelled replaced goal did not retain its historical source fact")
	}
	for _, column := range model.Columns {
		for _, card := range column.Cards {
			if card.ID == goalID {
				t.Fatal("historical goal counted as current work")
			}
		}
	}
	for _, next := range model.Next {
		if next.CardID == goalID {
			t.Fatal("historical goal selected as Next")
		}
	}
	// A pending task with only owner corrections does not offer cancellation as
	// a context action or promote itself into Next.
	item.State = StateOpenUnowned
	acquisition.Input.Results[0].Result.Items = []Item{item}
	if err = store.Commit(ctx, acquisition); err != nil {
		t.Fatal(err)
	}
	pending, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	model = pending.Project(DefaultConfig(), time.Now(), "test")
	for _, column := range model.Columns {
		for _, card := range column.Cards {
			if card.Items[0].Source != "claude-tasks" {
				continue
			}
			if hasCopyAction(card) {
				t.Fatal("owner-only correction treated as useful context")
			}
			for _, next := range model.Next {
				if next.CardID == card.ID {
					t.Fatal("mutation-only pending native task selected as Next")
				}
			}
		}
	}
	var page bytes.Buffer
	if err = WriteHTML(&page, model, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), "source no longer reports this task") || !strings.Contains(page.String(), "No context command available") || strings.Contains(page.String(), "Copy context command") {
		t.Fatal("native historical/context status missing from rendered face")
	}
	// A home below a symlinked parent remains revocable after it disappears.
	parent := t.TempDir()
	actual := filepath.Join(parent, "actual")
	alias := filepath.Join(parent, "alias")
	homePath := filepath.Join(alias, "missing-home")
	if err = os.MkdirAll(filepath.Join(actual, "missing-home"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(actual, alias); err != nil {
		t.Fatal(err)
	}
	storedKey, err := store.BindClaudeList(ctx, homePath, "missing", false)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(actual, "missing-home")); err != nil {
		t.Fatal(err)
	}
	if _, err = store.BindClaudeList(ctx, homePath, "missing", true); err != nil {
		t.Fatal(err)
	}
	revoked, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := revoked.ClaudeLists[storedKey]; ok {
		t.Fatal("canonical missing-home binding survived revocation")
	}
}

// The authority slice migrates the published v1 shape without replacing any
// identity, cancellation, action disposition, attachment or native-list grant.
func checkLegacyIdentityMigration(t *testing.T, store Store, ctx context.Context, actionKey string) {
	t.Helper()
	if _, err := store.BindClaudeList(ctx, t.TempDir(), "migration-list", false); err != nil {
		t.Fatal(err)
	}
	before, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	data, err := snapshotBytes(&before)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err = json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	document["schema"] = json.RawMessage(`"amq/board-state/v1"`)
	delete(document, "source_facts")
	var tasks map[string]map[string]json.RawMessage
	if err = json.Unmarshal(document["tasks"], &tasks); err != nil {
		t.Fatal(err)
	}
	for id, fields := range tasks {
		task := before.Tasks[id]
		fields["source_fact"], _ = json.Marshal(task.Fact)
		fields["source_observed_at"], _ = json.Marshal(task.ObservedAt)
		fields["source_missing"], _ = json.Marshal(task.SourceMissing)
		delete(fields, "owner_fact")
		delete(fields, "admission_anchors")
	}
	document["tasks"], _ = json.Marshal(tasks)
	legacy, _ := json.Marshal(document)
	if _, err = fsq.WriteFileAtomicFollowLinks(store.Dir, "snapshot.json", legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	// A v1 store is one snapshot file with no journal.
	if err = os.Remove(filepath.Join(store.Dir, journalName)); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	migrated, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if migrated.Schema != SnapshotSchema || migrated.Generation != before.Generation || migrated.ProjectID != before.ProjectID || migrated.HostID != before.HostID || !reflect.DeepEqual(migrated.Tasks, before.Tasks) || !reflect.DeepEqual(migrated.Anchors, before.Anchors) || !reflect.DeepEqual(migrated.ActionCancelled, before.ActionCancelled) || !reflect.DeepEqual(migrated.Withdrawals, before.Withdrawals) || !reflect.DeepEqual(migrated.ClaudeLists, before.ClaudeLists) {
		t.Fatal("v1 migration changed durable identity or owner decisions")
	}
	if _, ok := migrated.Messages[actionKey]; !ok {
		t.Fatal("legacy migration lost the action evidence needed for this check")
	}
	// v1 migration still persists a surviving write into the upgraded store.
	if _, err = store.Apply(ctx, OwnerAction{Kind: "cancel", Scope: "action", MessageKey: actionKey}); err != nil {
		t.Fatal(err)
	}
	upgraded, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if upgraded.Schema != SnapshotSchema || len(upgraded.Tasks) != len(before.Tasks) || !upgraded.ActionCancelled[actionKey] {
		t.Fatal("migration publication replaced tasks")
	}
}

// The final-wave contract keeps old discoveries outside NEW work, binds model
// selections to exact source ranges, and requires an explicit owner adoption.

// requestCount is every request the projection shows, in any age partition.
func requestCount(m Model) int {
	return len(m.Requests.Recent) + len(m.Requests.Older) + len(m.Requests.Undated)
}

func TestRequestRowCarriesFirstSentenceAfterPublish(t *testing.T) {
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ask := Message{Namespace: base, Copies: []MessageCopy{{Root: base}}, Key: base + "#ask", Root: base, ID: "ask", Thread: "feature", Subject: "Review feature", Kind: "review_request", Body: "## Ask\n\nPlease review the board change. It touches three files."}
	raw, _ := json.Marshal(thread.Entry{ID: ask.ID, Thread: ask.Thread, Subject: ask.Subject, Kind: ask.Kind, Body: ask.Body})
	sum := sha256.Sum256(raw)
	ask.EvidenceHash = hex.EncodeToString(sum[:])
	if err = store.Commit(ctx, Acquisition{ProjectID: initial.ProjectID, Evidence: [][]byte{raw}, Input: Input{Dir: base}, Messages: []Message{ask}}); err != nil {
		t.Fatal(err)
	}
	got, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	v := got.RequestView(time.Now())
	rows := append(append(v.Recent, v.Older...), v.Undated...)
	if len(rows) != 1 || rows[0].Summary != "Please review the board change." {
		t.Fatalf("requests after publish and read = %+v", rows)
	}
}

// Field regression (2026-11-09): after a macOS update reboot the base root
// kept its path and inode but got another st_dev, and every board read failed
// with "board identity or state invalid; recovery required".
func TestBoardAcceptsBaseRootRenumberedByReboot(t *testing.T) {
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(identity, ":")
	parts[2] = "fffe"
	beforeReboot := strings.Join(parts, ":")
	if err = lock.WithExclusiveFileLock(filepath.Join(store.Dir, "commit.lock"), func() error {
		state, _, err := store.readUnlocked(ctx)
		if err != nil {
			return err
		}
		state.BaseRootID = beforeReboot
		return store.publish(&state, document{})
	}); err != nil {
		t.Fatal(err)
	}

	state, err := store.Read()
	if err != nil {
		t.Fatalf("read after reboot: %v", err)
	}
	if err = store.Commit(ctx, Acquisition{ProjectID: state.ProjectID, Input: Input{Dir: base}}); err != nil {
		t.Fatalf("sync after reboot: %v", err)
	}
	doc, err := store.readPendingDocument()
	if err != nil {
		t.Fatal(err)
	}
	var published struct {
		BaseRootID string `json:"base_root_id"`
	}
	if err = json.Unmarshal(doc.data, &published); err != nil || published.BaseRootID != identity {
		t.Fatalf("published base_root_id = %q, want %q (%v)", published.BaseRootID, identity, err)
	}
}

// Board snapshot read overhead: an empty journal must not decode the same
// base document once for its header and again for its state.
func TestEmptyJournalReadReusesDecodedBase(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	doc, err := store.readPendingDocument()
	if err != nil {
		t.Fatal(err)
	}
	if doc.state.Generation == 0 || doc.journalBytes != 0 || !doc.reuseState {
		t.Fatalf("document state/journal/reuse = %d/%d/%v", doc.state.Generation, doc.journalBytes, doc.reuseState)
	}
	for _, presentEmpty := range []bool{false, true} {
		if presentEmpty {
			if err = os.WriteFile(filepath.Join(store.Dir, journalName), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		state, err := store.Read()
		if err != nil {
			t.Fatalf("Read present-empty=%v: %v", presentEmpty, err)
		}
		if state.Generation != doc.state.Generation || state.Schema != doc.state.Schema || state.BaseRootID != doc.state.BaseRootID {
			t.Fatalf("Read present-empty=%v changed decoded base", presentEmpty)
		}
	}
}

// Regression for agent-message-queue-2arp: a complete beads pass marks beads
// namespaces outside the board's configured tracker sources Missing (retaining
// permanent task IDs as historical), keeps multi-project configured namespaces
// active, excludes Missing beads from epic child counts, and raises no floor
// alert for a closed bead whose stale-namespace copy stayed in_progress.
func TestCompleteBeadsPassMarksUnconfiguredNamespaceMissingAndSuppressesAlerts(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	initial, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	since := now.Add(-45 * time.Minute)
	nsLive := "/repo/.beads/embeddeddolt"
	nsCopy := "/scratch/copy/.beads/embeddeddolt"
	nsOther := "/other-project/.beads/embeddeddolt"

	epicRef, _ := Bead("demo-epic")
	childRef, _ := Bead("demo-2677")
	otherRef, _ := Bead("other-1")

	makeBead := func(ref Ref, title string, state State, owner Owner, parent *Ref) Item {
		it := Item{
			Source:     "beads",
			Ref:        ref,
			Title:      title,
			State:      state,
			Owner:      owner,
			Structural: true,
			UpdatedAt:  since,
			Reason:     Reason{Since: since},
			Evidence:   []Evidence{{Field: "issue_type", Value: "task", At: since}},
		}
		if state == StateActive {
			it.Evidence = append(it.Evidence, Evidence{Field: "status", Value: "in_progress", At: since})
		}
		if parent != nil {
			it.Relations = []Relation{{Kind: RelationRelated, Basis: "parent-child", To: *parent}}
		}
		return it
	}
	idleOwner := Owner{Kind: OwnerAgent, Handle: "coder", Session: "session1"}
	amqResult := NamedResult{
		Name: "amq",
		Result: Result{
			Status:     StatusOK,
			ObservedAt: now,
			AMQ:        &AMQContext{Sessions: []SessionInfo{{Name: "session1", Path: filepath.Join(base, "session1")}}},
			Roster:     []RosterEntry{{Session: "session1", Handle: "coder", ValidHandle: true}},
		},
	}

	// 1. Seed a stale-copy namespace where demo-2677 is still in_progress on idle coder,
	// plus a second legitimate project namespace nsOther.
	if err := store.Commit(ctx, Acquisition{
		ProjectID: initial.ProjectID,
		Input: Input{
			Now:    now,
			Config: DefaultConfig(),
			Results: []NamedResult{
				amqResult,
				{Name: "beads", Result: Result{
					Status: StatusOK, ObservedAt: now.Add(-2 * time.Minute), Namespace: nsCopy,
					Items: []Item{
						makeBead(epicRef, "Epic", StateActive, Owner{}, nil),
						makeBead(childRef, "Live memory fix", StateActive, idleOwner, &epicRef),
					},
				}},
				{Name: "beads", Result: Result{
					Status: StatusOK, ObservedAt: now.Add(-2 * time.Minute), Namespace: nsOther,
					Items: []Item{makeBead(otherRef, "Other project task", StateOpenUnowned, Owner{}, nil)},
				}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. An incomplete/degraded pass for nsLive must NOT retire nsCopy or nsOther,
	// even if NativeScopes claims nsLive is complete despite degraded coverage.
	incompleteAcq := Acquisition{
		ProjectID: initial.ProjectID,
		Input: Input{
			Now:    now,
			Config: DefaultConfig(),
			Results: []NamedResult{
				amqResult,
				{Name: "beads", Result: Result{
					Status: StatusDegraded, ObservedAt: now.Add(-time.Minute), Namespace: nsLive,
					Coverage:     Coverage{Unresolved: 1},
					NativeScopes: map[string]NativeScope{nsLive: {Complete: true}},
					Items: []Item{
						makeBead(epicRef, "Epic", StateActive, Owner{}, nil),
						makeBead(childRef, "Live memory fix", StateDone, idleOwner, &epicRef),
					},
				}},
			},
		},
	}
	if err := store.Commit(ctx, incompleteAcq); err != nil {
		t.Fatal(err)
	}
	afterIncomplete, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if afterIncomplete.hasUnconfiguredBeadsNamespaces(incompleteAcq.Input.Results, map[string]bool{}) {
		t.Fatal("incomplete degraded pass with NativeScopes bypassed PublishPass quiet shortcut")
	}
	copyAlias := "beads:" + nsCopy + ":demo-2677"
	otherAlias := "beads:" + nsOther + ":other-1"
	if afterIncomplete.Facts[copyAlias].Missing || afterIncomplete.Facts[otherAlias].Missing {
		t.Fatalf("incomplete pass retired another namespace: copy=%v other=%v",
			afterIncomplete.Facts[copyAlias].Missing, afterIncomplete.Facts[otherAlias].Missing)
	}

	// 3. A complete multi-project pass configured for BOTH nsLive and nsOther
	// keeps both active, while marking unconfigured nsCopy Missing (permanent IDs kept).
	completeAcq := Acquisition{
		ProjectID: initial.ProjectID,
		Input: Input{
			Now:    now,
			Config: DefaultConfig(),
			Results: []NamedResult{
				amqResult,
				{Name: "beads", Result: Result{
					Status: StatusOK, ObservedAt: now, Namespace: nsLive,
					Items: []Item{
						makeBead(epicRef, "Epic", StateActive, Owner{}, nil),
						makeBead(childRef, "Live memory fix", StateDone, idleOwner, &epicRef),
					},
				}},
				{Name: "beads", Result: Result{
					Status: StatusOK, ObservedAt: now, Namespace: nsOther,
					Items: []Item{makeBead(otherRef, "Other project task", StateOpenUnowned, Owner{}, nil)},
				}},
			},
		},
	}
	if err := store.Commit(ctx, completeAcq); err != nil {
		t.Fatal(err)
	}
	afterComplete, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if !afterComplete.Facts[copyAlias].Missing {
		t.Fatal("complete beads pass did not mark unconfigured stale namespace Missing")
	}
	if afterComplete.Facts[otherAlias].Missing {
		t.Fatal("complete multi-project pass retired a second configured namespace")
	}
	if _, kept := afterComplete.Tasks[afterComplete.Aliases[copyAlias]]; !kept {
		t.Fatal("first complete pass dropped a newly historical task")
	}
	if got, total := afterComplete.CurrentTaskCount(), len(afterComplete.Tasks); got != 3 || total != 5 {
		t.Fatalf("CurrentTaskCount=%d total=%d, want 3 current and 5 before the second complete pass", got, total)
	}

	// 4. Verify projection: no ProblemNotWorked alert for closed demo-2677, and
	// epic child count counts demo-2677 once (not twice).
	model := afterComplete.ProjectCheck(DefaultConfig(), now, store.Freshness())
	for i := range model.Stations {
		if model.Stations[i].Handle == "coder" {
			model.Stations[i].State = StationQuiet
			model.Stations[i].LastActivity = since
			model.Stations[i].WorkActivity = since
			model.Stations[i].WorkMeasured = true
		}
	}
	for _, col := range model.Columns {
		for _, card := range col.Cards {
			if card.Authority == copyAlias {
				t.Fatalf("stale-namespace bead remained in current column %s: %+v", col.ID, card.ID)
			}
			for _, it := range card.Items {
				if it.Ref == childRef && card.Epic != nil && card.Epic.Of != 1 {
					t.Fatalf("epic child count included stale missing namespace: %+v", card.Epic)
				}
			}
		}
	}
	for _, card := range model.Historical {
		if card.Authority == "beads:"+nsLive+":demo-2677" && card.Epic != nil && card.Epic.Of != 1 {
			t.Fatalf("closed live bead epic count = %+v, want Of=1 Done=1", card.Epic)
		}
	}
	problems, err := CheckDispatch(model, DefaultConfig(), now, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		if p.Kind == ProblemNotWorked && strings.Contains(p.Text, "Live memory fix") {
			t.Fatalf("closed bead in stale namespace raised false floor alert: %+v", p)
		}
	}

	// 5. Existing store whose FactsDigest already matches the current pass must
	// still bypass the PublishPass quiet shortcut once to retire stale namespaces.
	if err := store.update(ctx, func(state *Snapshot) error {
		fact := state.Facts[copyAlias]
		fact.Missing = false
		state.Facts[copyAlias] = fact
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	preUpgrade, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	reconciled, err := store.PublishPass(ctx, completeAcq, preUpgrade, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if !reconciled.Facts[copyAlias].Missing {
		t.Fatal("PublishPass quiet shortcut skipped retiring unconfigured namespace on unchanged digest")
	}
	reconciledAgain, err := store.PublishPass(ctx, completeAcq, reconciled, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reconciledAgain.Tasks[reconciledAgain.Aliases[copyAlias]]; ok {
		t.Fatal("second complete pass retained the unprotected historical task")
	}
	quiet, err := store.PublishPass(ctx, completeAcq, reconciledAgain, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if quiet.Generation != reconciledAgain.Generation {
		t.Fatalf("second unchanged PublishPass published generation %d, want quiet %d", quiet.Generation, reconciledAgain.Generation)
	}
}

// CI review #2677: protection is all-or-nothing across the complete identity.
func TestUnconfiguredTaskProtection(t *testing.T) {
	const stale = "/2677-copy/.beads/embeddeddolt"
	base := func() (Snapshot, Task, map[string]bool) {
		ref, _ := Bead("agent-message-queue-demo")
		alias := "beads:" + stale + ":agent-message-queue-demo"
		task := Task{ID: "task", Authority: alias, Aliases: []string{alias}}
		fact := AliasFact{Alias: alias, Fact: Item{Source: "beads", Namespace: stale, Ref: ref, State: StateDone}, Missing: true}
		return Snapshot{Tasks: map[string]Task{task.ID: task}, Facts: map[string]AliasFact{alias: fact}}, task, map[string]bool{alias: true}
	}
	tests := []struct {
		name     string
		mutate   func(*Snapshot, *Task, map[string]bool)
		eligible bool
	}{
		{name: "old historical beads row", eligible: true},
		{name: "newly historical", mutate: func(_ *Snapshot, _ *Task, missing map[string]bool) {
			for alias := range missing {
				delete(missing, alias)
			}
		}},
		{name: "configured namespace", mutate: func(state *Snapshot, task *Task, _ map[string]bool) {
			fact := state.Facts[task.Authority]
			fact.Fact.Namespace = "/live/.beads/embeddeddolt"
			state.Facts[task.Authority] = fact
		}},
		{name: "attachment", mutate: func(_ *Snapshot, task *Task, _ map[string]bool) { task.Attachments = []string{"evidence"} }},
		{name: "model attachment", mutate: func(_ *Snapshot, task *Task, _ map[string]bool) {
			task.ModelAttachments = []ModelAttachment{{Unit: EvidenceUnit{MessageKey: "evidence"}}}
		}},
		{name: "cancelled", mutate: func(_ *Snapshot, task *Task, _ map[string]bool) { task.Cancelled = true }},
		{name: "operator", mutate: func(_ *Snapshot, task *Task, _ map[string]bool) { task.Authority = "operator" }},
		{name: "inferred", mutate: func(_ *Snapshot, task *Task, _ map[string]bool) { task.Inferred = true }},
		{name: "redirect source", mutate: func(_ *Snapshot, task *Task, _ map[string]bool) { task.RedirectTo = "target" }},
		{name: "redirect target", mutate: func(state *Snapshot, _ *Task, _ map[string]bool) {
			state.Tasks["source"] = Task{ID: "source", RedirectTo: "task"}
		}},
		{name: "cancelled decision", mutate: func(state *Snapshot, task *Task, _ map[string]bool) {
			task.Attachments = []string{"decision"}
			state.ActionCancelled = map[string]bool{"decision": true}
		}},
		{name: "withdrawal decision", mutate: func(state *Snapshot, task *Task, _ map[string]bool) {
			task.Attachments = []string{"decision"}
			state.Withdrawals = map[string]string{"decision": "decision"}
		}},
		{name: "dismissed decision", mutate: func(state *Snapshot, task *Task, _ map[string]bool) {
			task.Attachments = []string{"decision"}
			state.Dismissed = map[string]bool{"decision": true}
		}},
		{name: "message admission anchor", mutate: func(_ *Snapshot, task *Task, _ map[string]bool) { task.AdmissionAnchors = []string{"message-key"} }},
		{name: "other source alias", mutate: func(state *Snapshot, task *Task, missing map[string]bool) {
			alias := "claude-tasks:list:task"
			task.Aliases = append(task.Aliases, alias)
			state.Facts[alias] = AliasFact{Alias: alias, Fact: Item{Source: "claude-tasks", Namespace: "list", Ref: Ref{Kind: "claude-task", ID: "task"}}}
			missing[alias] = true
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			state, task, missing := base()
			if tc.mutate != nil {
				tc.mutate(&state, &task, missing)
			}
			redirectTarget, decisions := state.unconfiguredTaskProtection()
			configured := map[string]bool{"/live/.beads/embeddeddolt": true}
			if got := state.droppableUnconfiguredTask(task.ID, task, configured, missing, redirectTarget, decisions); got != tc.eligible {
				t.Fatalf("droppable=%v, want %v", got, tc.eligible)
			}
		})
	}
}

// CI review #2677: deleting historical rows must not mutate a shared held snapshot.
func TestUnconfiguredTaskDropCopiesSharedState(t *testing.T) {
	const namespace = "/2677-copy/.beads/embeddeddolt"
	ref, _ := Bead("agent-message-queue-demo")
	alias := "beads:" + namespace + ":agent-message-queue-demo"
	task := Task{ID: "task", Authority: alias, Aliases: []string{alias}}
	fact := AliasFact{Alias: alias, Fact: Item{Source: "beads", Namespace: namespace, Ref: ref}, Missing: true}
	held := Snapshot{Tasks: map[string]Task{task.ID: task}, Facts: map[string]AliasFact{alias: fact}, Aliases: map[string]string{alias: task.ID}, Anchors: map[string]string{alias: task.ID}, sharedTasks: true}
	next := held
	if dropped := next.dropUnprotectedUnconfiguredTasks(map[string]bool{"/live/.beads/embeddeddolt": true}, map[string]bool{alias: true}); dropped != 1 {
		t.Fatalf("dropped=%d, want 1", dropped)
	}
	if _, ok := held.Tasks[task.ID]; !ok {
		t.Fatal("attempted drop mutated held tasks")
	}
	if _, ok := held.Facts[alias]; !ok {
		t.Fatal("attempted drop mutated held facts")
	}
	if _, ok := next.Tasks[task.ID]; ok {
		t.Fatal("next snapshot retained dropped task")
	}
}
