package board

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

func clearInstructionOwnerEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range []string{"AM_ME", "AM_ROOT", "AM_BASE_ROOT", "AM_ROOT_ID", "AM_BASE_ROOT_ID", "AM_SESSION",
		"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_HOST_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION",
		"AI_AGENT", "CODEX_THREAD_ID", "AMQ_PI_SESSION_ID", "AMQ_MANAGED_SESSION"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInstructionOwnerSnapshotRedactsNonOwnerFaces(t *testing.T) {
	clearInstructionOwnerEnvironment(t)
	store, _ := acquisitionTestStore(t)
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	const words = "Owner-only release wording must stay private."
	const captureTime = "2001-02-03T04:05:06Z"
	state.Input.Results = []NamedResult{
		{Name: "amq", Result: Result{Status: StatusOK, InstructionsRead: true, UnrecordedRead: true, Unrecorded: []OwnerCapture{{Created: captureTime}}, Instructions: []OwnerInstruction{{
			ID: "owner-order", Type: "instruction", State: "open", Created: time.Now().UTC().Format(time.RFC3339Nano), Words: words,
		}}}},
		{Name: "amq-history", Result: Result{Status: StatusOK}},
	}
	if err := store.publish(&state, document{}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(store.Dir, "snapshot.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), words) || strings.Contains(string(raw), "owner-order") || strings.Contains(string(raw), captureTime) {
		t.Fatal("shared snapshot contains owner instruction evidence")
	}
	ownerSnapshot, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ownerModel := ownerSnapshot.Project(DefaultConfig(), time.Now().UTC(), "test")
	if !ownerModel.InstructionsRead || !ownerModel.UnrecordedRead || len(ownerModel.Instructions) != 1 || ownerModel.Instructions[0].Words != words ||
		len(ownerModel.Unrecorded) != 1 || ownerModel.Unrecorded[0].Created != captureTime {
		t.Fatalf("owner cannot read the owner publication: %#v", ownerModel.Instructions)
	}

	t.Setenv("CLAUDECODE", "1")
	nonOwner, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	model := nonOwner.Project(DefaultConfig(), now, "test")
	if len(model.Unrecorded) != 0 || model.UnrecordedRead {
		t.Fatal("non-owner model contains capture state")
	}
	encoded, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), words) || strings.Contains(string(encoded), "owner-order") {
		t.Fatal("non-owner JSON contains owner instruction evidence")
	}
	var view *ViewSpec
	for i := range boardViews {
		if boardViews[i].ID == "instructions" {
			view = &boardViews[i]
			break
		}
	}
	if view == nil {
		t.Fatal("owner instructions view is not registered")
	}
	var html strings.Builder
	if err := writePage(&html, model, buildPage(model, ""), viewRegistry{*view}, pageTemplate()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(html.String(), words) || strings.Contains(html.String(), "owner-order") {
		t.Fatal("non-owner static HTML contains owner instruction evidence")
	}

	t.Setenv("CLAUDECODE", "")
	if err := os.Unsetenv("CLAUDECODE"); err != nil {
		t.Fatal(err)
	}
	for i := range ownerSnapshot.Input.Results {
		if ownerSnapshot.Input.Results[i].Name == "amq" {
			ownerSnapshot.Input.Results[i].Result.InstructionsRead = false
			ownerSnapshot.Input.Results[i].Result.Instructions = nil
			ownerSnapshot.Input.Results[i].Result.Unrecorded = nil
			ownerSnapshot.Input.Results[i].Result.UnrecordedRead = false
		}
	}
	if err := store.publish(&ownerSnapshot, document{}); err != nil {
		t.Fatal(err)
	}
	afterFailure, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	failedModel := afterFailure.Project(DefaultConfig(), time.Now().UTC(), "test")
	if failedModel.InstructionsRead || failedModel.UnrecordedRead || len(failedModel.Instructions) != 0 || len(failedModel.Unrecorded) != 0 {
		t.Fatalf("failed source retained stale instructions: %#v", failedModel.Instructions)
	}
}

func TestWatchStateKeepsOwnerInstructionProblems(t *testing.T) {
	// Compact watch reads must retain every owner-instruction row, including
	// rows with no promise records and quiet same-generation updates.
	for _, tt := range []struct {
		name       string
		promotedAt time.Time
		promises   []instruction.Promise
		wantKind   ProblemKind
		wantID     string
	}{
		{name: "instruction overdue", promotedAt: time.Now().Add(-25 * time.Hour), wantKind: ProblemInstructionOverdue, wantID: "instruction-watch"},
		{name: "promise overdue", promotedAt: time.Now().Add(-time.Minute), wantKind: ProblemPromiseOverdue, wantID: "promise-watch#1",
			promises: []instruction.Promise{{Number: 1, Text: "watch promise", State: instruction.PromiseStateOpen, Due: time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clearInstructionOwnerEnvironment(t)
			store, _ := acquisitionTestStore(t)
			state, err := store.Read()
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			promotedAt := tt.promotedAt.UTC()
			instructionID := "instruction-watch"
			if tt.wantKind == ProblemPromiseOverdue {
				instructionID = "promise-watch"
			}
			state.Input.Results = []NamedResult{
				{Name: "amq", Result: Result{Status: StatusOK, InstructionsRead: true, Instructions: []OwnerInstruction{{
					Root: store.BaseRoot, ID: instructionID, Type: "instruction", State: "open",
					Created: promotedAt.Format(time.RFC3339Nano), PromotionID: "promote-" + instructionID,
					CurrentID: "current-" + instructionID, PromotedAt: promotedAt.Format(time.RFC3339Nano), Assignee: "lead", Promises: tt.promises,
				}}}},
				{Name: "amq-history", Result: Result{Status: StatusOK}},
			}
			if err := store.publish(&state, document{}); err != nil {
				t.Fatal(err)
			}
			full, err := store.ReadContext(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			watch, err := store.ReadWatchState(t.Context(), Snapshot{})
			if err != nil {
				t.Fatal(err)
			}
			fullModel := full.ProjectCheck(DefaultConfig(), now, store.Freshness())
			watchModel := watch.ProjectCheck(DefaultConfig(), now, store.Freshness())
			if len(fullModel.Instructions) != 1 || len(watchModel.Instructions) != 1 {
				t.Fatalf("owner instructions: full=%d watch=%d", len(fullModel.Instructions), len(watchModel.Instructions))
			}
			problems, err := Check(watchModel, DefaultConfig(), now)
			if err != nil {
				t.Fatal(err)
			}
			if len(problems) != 1 || problems[0].Kind != tt.wantKind || problems[0].Request != tt.wantID {
				t.Fatalf("watch problems = %#v, want %s %s", problems, tt.wantKind, tt.wantID)
			}
			for index := range state.Input.Results {
				if state.Input.Results[index].Name == "amq" {
					state.Input.Results[index].Result.Instructions[0].State = instruction.StateDone
				}
			}
			state.Generation = watch.Generation
			if err := store.publishOwnerInstructions(&state); err != nil {
				t.Fatal(err)
			}
			reused, err := store.ReadWatchState(t.Context(), watch)
			if err != nil {
				t.Fatal(err)
			}
			fullReused, err := store.ReadPublication(t.Context(), full)
			if err != nil {
				t.Fatal(err)
			}
			reusedProblems, err := Check(reused.ProjectCheck(DefaultConfig(), now, store.Freshness()), DefaultConfig(), now)
			if err != nil {
				t.Fatal(err)
			}
			fullProblems, err := Check(fullReused.ProjectCheck(DefaultConfig(), now, store.Freshness()), DefaultConfig(), now)
			if err != nil {
				t.Fatal(err)
			}
			if len(reusedProblems) != 0 || len(fullProblems) != 0 {
				t.Fatalf("quiet resolution: compact=%#v full=%#v", reusedProblems, fullProblems)
			}
			if watch.Input.Results[0].Result.Instructions[0].State != instruction.StateOpen {
				t.Fatal("compact reuse mutated the caller's owner rows")
			}
		})
	}
}

func TestWatchStateCorruptOwnerSidecarFailsClosed(t *testing.T) {
	clearInstructionOwnerEnvironment(t)
	store, _ := acquisitionTestStore(t)
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	state.Input.Results = []NamedResult{
		{Name: "amq", Result: Result{Status: StatusOK, InstructionsRead: true, Instructions: []OwnerInstruction{{
			Root: store.BaseRoot, ID: "corrupt-watch", Type: "instruction", State: "open",
			Created: now.Add(-25 * time.Hour).Format(time.RFC3339Nano), PromotionID: "promote-corrupt-watch",
			CurrentID: "current-corrupt-watch", PromotedAt: now.Add(-25 * time.Hour).Format(time.RFC3339Nano), Assignee: "lead",
		}}}},
		{Name: "amq-history", Result: Result{Status: StatusDegraded, ReadFailed: true, ObservedAt: now}},
	}
	if err := store.publish(&state, document{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, ownerInstructionStateFile), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	watch, err := store.ReadWatchState(t.Context(), Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	model := watch.ProjectCheck(DefaultConfig(), now, store.Freshness())
	if model.InstructionsRead || len(model.Instructions) != 0 {
		t.Fatalf("corrupt sidecar produced owner rows: %#v", model.Instructions)
	}
	problems, err := Check(model, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || problems[0].Kind != ProblemSourceFailed {
		t.Fatalf("corrupt sidecar hid another alert: %#v", problems)
	}
}

// A capped deviation history cannot discard the current open row or its overdue alert.
func TestOwnerInstructionLargeHistoryKeepsOpenAndOverdue(t *testing.T) {
	clearInstructionOwnerEnvironment(t)
	store, _ := acquisitionTestStore(t)
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	open := OwnerInstruction{Root: store.BaseRoot, ID: "open-current", Type: "instruction", State: "open",
		Created: now.Add(-48 * time.Hour).Format(time.RFC3339Nano), PromotionID: "promote-open", CurrentID: "promote-open",
		PromotedAt: now.Add(-48 * time.Hour).Format(time.RFC3339Nano), Assignee: "coder", Words: "Current open work"}
	rows := []OwnerInstruction{open}
	for i := 0; i < 128; i++ {
		rows = append(rows, OwnerInstruction{Root: store.BaseRoot, ID: "deviated-history", Type: "instruction", State: "deviated",
			Created: now.Add(-72 * time.Hour).Format(time.RFC3339Nano), PromotionID: "promote-history", Reason: strings.Repeat("x", 64<<10)})
	}
	state.Input.Results = []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, InstructionsRead: true,
		Instructions: rows, InstructionsTruncated: 172, InstructionHistoryUnread: true}}}
	if err := store.publish(&state, document{}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(store.Dir, ownerInstructionStateFile))
	if err != nil || info.Size() > ownerInstructionStateLimit {
		t.Fatalf("owner sidecar size = %d, err %v", info.Size(), err)
	}
	ownerSnapshot, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	model := ownerSnapshot.Project(DefaultConfig(), now, "test")
	if !model.InstructionsRead || model.InstructionsTruncated != 172 || !model.InstructionHistoryUnread || len(model.Instructions) != 129 || model.Instructions[0].ID != open.ID {
		t.Fatalf("large history model = read %v rows %d truncated %d", model.InstructionsRead, len(model.Instructions), model.InstructionsTruncated)
	}
	problems := ownerInstructionProblems(model, now)
	if len(problems) != 1 || problems[0].Kind != ProblemInstructionOverdue || problems[0].Request != open.ID {
		t.Fatalf("large history overdue problems = %#v", problems)
	}
	var text strings.Builder
	if err := WriteViewText(&text, model, "instructions"); err != nil || !strings.Contains(text.String(), "172 omitted") || !strings.Contains(text.String(), "Deviation history not read") {
		t.Fatalf("large history text = %q, err %v", text.String(), err)
	}
}

// Unstable sidecar metadata must use bounded validated content, not a metadata-only identity.
func TestOwnerInstructionRevisionReadsUnstableContent(t *testing.T) {
	clearInstructionOwnerEnvironment(t)
	store, _ := acquisitionTestStore(t)
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	state.Input.Results = []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, InstructionsRead: true,
		Instructions: []OwnerInstruction{{ID: "unstable-order", Root: store.BaseRoot, Type: "instruction", State: "open", Words: "first"}}}}}
	if err := store.publish(&state, document{}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.Dir, ownerInstructionStateFile)
	before, err := store.OwnerInstructionStateRevision()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc ownerInstructionState
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	doc.Instructions[0].Words = "other"
	changed, err := json.Marshal(doc)
	if err != nil || len(changed) != len(data) {
		t.Fatalf("changed sidecar length = %d, want %d (%v)", len(changed), len(data), err)
	}
	if err := os.WriteFile(path, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := os.Chtimes(path, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	after, err := store.OwnerInstructionStateRevision()
	if err != nil || after == before || !strings.Contains(after, "content:") {
		t.Fatalf("unstable content revision = %q before %q, err %v", after, before, err)
	}
	// Same-size invalid JSON must not inherit the valid content identity.
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), len(data)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if invalid, err := store.OwnerInstructionStateRevision(); err != nil || invalid != "unavailable" {
		t.Fatalf("invalid unstable JSON revision = %q, err %v", invalid, err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
		if unreadable, err := store.OwnerInstructionStateRevision(); err != nil || unreadable != "unavailable" {
			t.Fatalf("unreadable unstable revision = %q, err %v", unreadable, err)
		}
	}
}

func TestInstructionOwnerQuietPassRefreshesOwnerState(t *testing.T) {
	clearInstructionOwnerEnvironment(t)
	store, projectID := acquisitionTestStore(t)
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	pass := func(read bool, held Snapshot) Snapshot {
		t.Helper()
		amq := Result{Status: StatusOK}
		if read {
			amq.InstructionsRead = true
			amq.Instructions = []OwnerInstruction{{ID: "quiet-order", Root: store.BaseRoot, Type: "instruction", State: "open", Created: now.Format(time.RFC3339Nano), Words: "Quiet owner wording."}}
		}
		state, err := store.PublishPass(t.Context(), Acquisition{ProjectID: projectID, Input: Input{Now: now, Config: DefaultConfig(),
			Results: []NamedResult{{Name: "amq", Result: amq}, {Name: "amq-history", Result: Result{Status: StatusOK}}}}}, held, clock)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	rows := func() (bool, int) {
		t.Helper()
		view, err := store.ReadView(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		m := view.Project(DefaultConfig(), now, "test")
		return m.InstructionsRead, len(m.Instructions)
	}
	first := pass(true, Snapshot{})
	if read, n := rows(); !read || n != 1 {
		t.Fatalf("owner rows after publish = %v %d", read, n)
	}
	revision := func() string {
		t.Helper()
		value, err := store.OwnerInstructionStateRevision()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	beforeIdle := revision()
	first = pass(true, first)
	if afterIdle := revision(); afterIdle != beforeIdle {
		t.Fatalf("identical quiet pass changed owner revision %q to %q", beforeIdle, afterIdle)
	}
	t.Setenv("CLAUDECODE", "1")
	if quiet := pass(false, first); quiet.Generation != first.Generation {
		t.Fatalf("non-owner pass published %d after %d", quiet.Generation, first.Generation)
	}
	t.Setenv("CLAUDECODE", "")
	if err := os.Unsetenv("CLAUDECODE"); err != nil {
		t.Fatal(err)
	}
	if read, n := rows(); !read || n != 1 {
		t.Fatalf("non-owner quiet pass changed owner rows = %v %d", read, n)
	}
	failed := pass(false, first)
	beforeIdle = revision()
	failed = pass(false, failed)
	if afterIdle := revision(); afterIdle != beforeIdle {
		t.Fatalf("identical unreadable pass changed owner revision %q to %q", beforeIdle, afterIdle)
	}
	if failed.Generation != first.Generation {
		t.Fatalf("instruction-only change published %d after %d", failed.Generation, first.Generation)
	}
	if read, n := rows(); read || n != 0 {
		t.Fatalf("failed read kept stale rows = %v %d", read, n)
	}
	pass(true, failed)
	if read, n := rows(); !read || n != 1 {
		t.Fatalf("owner read after a failed read = %v %d", read, n)
	}
}

// Capture times are not in the reader's history budget, so a full budget plus
// many legal captures must still keep the instruction rows and overdue alert.
func TestOwnerInstructionUnrecordedCannotDropInstructions(t *testing.T) {
	clearInstructionOwnerEnvironment(t)
	now := time.Now().UTC()
	open := OwnerInstruction{ID: "open-current", Type: "instruction", State: "open", Created: now.Add(-48 * time.Hour).Format(time.RFC3339Nano),
		PromotionID: "promote-open", CurrentID: "promote-open", PromotedAt: now.Add(-48 * time.Hour).Format(time.RFC3339Nano), Assignee: "coder", Words: "Current open work"}
	deviated := func(reason string) OwnerInstruction {
		return OwnerInstruction{ID: "deviated-history", Type: "instruction", State: "deviated", Created: now.Add(-72 * time.Hour).Format(time.RFC3339Nano),
			PromotionID: "promote-history", CurrentID: "deviate-history", Reason: reason}
	}
	rowBytes := func(row OwnerInstruction) int { data, _ := json.Marshal(row); return len(data) + len(`""`) + 2 }
	// Fill the reader's budget (limit - 64 KiB - current rows) with 127 legal rows.
	budget := OwnerInstructionStateLimit - (64 << 10) - rowBytes(open)
	base := rowBytes(deviated("<")) - 6
	reason := strings.Repeat("<", (budget/127-base)/6)
	for _, tc := range []struct {
		name     string
		captures int
		wantRead bool
	}{{"captures fit", 10, true}, {"captures overflow", 2000, false}} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []OwnerInstruction{open}
			for i := 0; i < 127; i++ {
				rows = append(rows, deviated(reason))
			}
			captures := make([]OwnerCapture, tc.captures)
			for i := range captures {
				captures[i] = OwnerCapture{Created: now.Add(-time.Hour + time.Duration(i)*time.Millisecond).Format(time.RFC3339Nano)}
			}
			store, _ := acquisitionTestStore(t)
			state, err := store.Read()
			if err != nil {
				t.Fatal(err)
			}
			state.Input.Results = []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, InstructionsRead: true, Instructions: rows,
				Unrecorded: captures, UnrecordedRead: true}}, {Name: "amq-history", Result: Result{Status: StatusOK}}}
			if err := store.publish(&state, document{}); err != nil {
				t.Fatal(err)
			}
			snap, err := store.ReadView(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			model := snap.Project(DefaultConfig(), now, "test")
			if !model.InstructionsRead || len(model.Instructions) != 128 || model.Instructions[0].ID != open.ID {
				t.Fatalf("instructions read=%v rows=%d", model.InstructionsRead, len(model.Instructions))
			}
			problems, err := Check(model, DefaultConfig(), now)
			if err != nil {
				t.Fatal(err)
			}
			overdue := false
			for _, problem := range problems {
				if problem.Kind == ProblemInstructionOverdue && problem.Request == open.ID {
					overdue = true
				}
			}
			if !overdue {
				t.Fatal("open instruction lost its overdue alert")
			}
			if model.UnrecordedRead != tc.wantRead || (tc.wantRead && len(model.Unrecorded) != tc.captures) || (!tc.wantRead && len(model.Unrecorded) != 0) {
				t.Fatalf("unrecorded read=%v captures=%d, want read=%v", model.UnrecordedRead, len(model.Unrecorded), tc.wantRead)
			}
		})
	}
}
