package actiongate

// Walk every persisted request shape against every event the code accepts
// and assert the only legal edges into Approved or allow.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

var p2Seq atomic.Int64

type p2Fix struct {
	s       *Store
	orig    Call
	cur     Call
	id      string
	now     time.Time // latest time used by the fixture
	binding string
}

// route mirrors internal/remote/claude/gate_completion.go completeHarnessTool.
func p2Route(s *Store, identity ToolIdentity, succeeded, startedFailure, interrupted bool, now time.Time) error {
	var done bool
	var err error
	switch {
	case succeeded && (startedFailure || interrupted):
		return fmt.Errorf("conflicting tool completion evidence")
	case interrupted:
		done, err = s.CancelNativeTool(identity, now)
	case startedFailure:
		done, err = s.FailStartedNativeTool(identity, now)
	default:
		done, err = s.CompleteNativeTool(identity, succeeded, now)
	}
	if err != nil || done || interrupted || !succeeded && !startedFailure {
		return err
	}
	_, err = s.FinishTool(identity, succeeded, now)
	return err
}

func (f *p2Fix) dialogFor(t *testing.T, at time.Time) string {
	t.Helper()
	dir, err := dialog.DirFor(f.binding)
	if err != nil {
		t.Fatal(err)
	}
	view, err := f.s.View(f.id, at)
	if err == nil && view.DialogID != "" {
		return dir
	}
	req := dialog.Request{ID: dialog.NewID(), Harness: f.orig.Facts.Harness, Session: f.orig.Facts.Session, Tool: f.orig.Facts.ToolName,
		Text: "Review exact tool input", OpenedAt: at, PID: os.Getpid(), ApprovalRequest: f.id, ToolCallID: f.orig.ToolCallID,
		Options: []dialog.Option{{N: 1, Value: "allow", Label: "Allow once", Scope: dialog.ScopeOnce}, {N: 2, Value: "deny", Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}}
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	_ = f.s.BindDialog(f.id, f.orig.ToolCallID, f.binding, req, f.orig.Facts.ToolInput, at)
	return dir
}

func (f *p2Fix) ownerBuzz(t *testing.T, at time.Time, approved bool) (Authorization, error) {
	t.Helper()
	dir := f.dialogFor(t, at)
	view, _ := f.s.View(f.id, at)
	if view.DialogID != "" {
		_, _, _, resolved, _ := dialog.Lookup(dir, view.DialogID)
		if resolved == nil {
			resolveDialog(t, dir, view.DialogID, dialog.ByBuzz, approved, at.Add(time.Second))
		}
	}
	return f.s.ResolveOwner(f.id, f.orig.ToolCallID, at.Add(2*time.Second))
}

func p2Expire(t *testing.T, f *p2Fix) {
	t.Helper()
	view, err := f.s.View(f.id, f.now)
	if err != nil {
		t.Fatal(err)
	}
	at := view.ExpiresAt.Add(time.Second)
	if err := f.s.transaction(at, func(*State) error { return nil }); err != nil {
		t.Fatal(err)
	}
	f.now = at
}

func p2Must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func p2States() map[string]func(*testing.T, *p2Fix) {
	t0 := testTime
	approveBuzz := func(t *testing.T, f *p2Fix) {
		auth, err := f.ownerBuzz(t, t0.Add(time.Second), true)
		if err != nil || auth.Decision != gate.Allow {
			t.Fatalf("fixture approve buzz: %+v %v", auth, err)
		}
		f.now = t0.Add(3 * time.Second)
	}
	failCur := func(t *testing.T, f *p2Fix, at time.Time) {
		p2Must(t, p2Route(f.s, f.cur.toolIdentity(), false, true, false, at))
		f.now = at
	}
	retry := func(t *testing.T, f *p2Fix, id string, at time.Time) {
		f.cur = classified(id)
		auth, err := f.s.Prepare(f.cur, at)
		if err != nil || auth.Decision != gate.Allow {
			t.Fatalf("fixture retry %s: %+v %v", id, auth, err)
		}
		f.now = at
	}
	return map[string]func(*testing.T, *p2Fix){
		"P0 pending": func(*testing.T, *p2Fix) {},
		"P1 pending dialog bound": func(t *testing.T, f *p2Fix) {
			f.dialogFor(t, t0.Add(time.Second))
			f.now = t0.Add(time.Second)
		},
		"P2 pending bypass":       func(*testing.T, *p2Fix) {},
		"P3 pending missing mode": func(*testing.T, *p2Fix) {},
		"P4 pending dontAsk":      func(*testing.T, *p2Fix) {},
		"A1 approved active buzz": approveBuzz,
		"A3 retry allowed buzz": func(t *testing.T, f *p2Fix) {
			approveBuzz(t, f)
			failCur(t, f, t0.Add(4*time.Second))
		},
		"A4 retry allowed terminal": func(t *testing.T, f *p2Fix) {
			failCur(t, f, t0.Add(4*time.Second))
		},
		"A5 retry active": func(t *testing.T, f *p2Fix) {
			approveBuzz(t, f)
			failCur(t, f, t0.Add(4*time.Second))
			retry(t, f, "p2-retry-1", t0.Add(5*time.Second))
		},
		"A6 approved exhausted": func(t *testing.T, f *p2Fix) {
			approveBuzz(t, f)
			failCur(t, f, t0.Add(4*time.Second))
			retry(t, f, "p2-retry-1", t0.Add(5*time.Second))
			failCur(t, f, t0.Add(6*time.Second))
			retry(t, f, "p2-retry-2", t0.Add(7*time.Second))
			failCur(t, f, t0.Add(8*time.Second))
		},
		"A7 terminal retry active": func(t *testing.T, f *p2Fix) {
			failCur(t, f, t0.Add(4*time.Second))
			retry(t, f, "p2-retry-1", t0.Add(5*time.Second))
		},
		"D1 denied DenyTool": func(t *testing.T, f *p2Fix) {
			p2Must(t, f.s.DenyTool(f.id, f.orig.ToolCallID, "fixture gate denial", t0.Add(time.Second)))
			f.now = t0.Add(time.Second)
		},
		"D8 denied gate with dialog bound": func(t *testing.T, f *p2Fix) {
			f.dialogFor(t, t0.Add(time.Second))
			p2Must(t, f.s.DenyTool(f.id, f.orig.ToolCallID, "one-way approval timed out; retry the tool", t0.Add(2*time.Second)))
			f.now = t0.Add(2 * time.Second)
		},
		"X8 expired pending with dialog bound": func(t *testing.T, f *p2Fix) {
			f.dialogFor(t, t0.Add(time.Second))
			p2Expire(t, f)
		},
		"D2 denied channel unavailable": nil, // built specially
		"D3 denied invalid":             nil, // built specially
		"D4 denied owner buzz": func(t *testing.T, f *p2Fix) {
			auth, err := f.ownerBuzz(t, t0.Add(time.Second), false)
			if err != nil || auth.Decision != gate.Deny {
				t.Fatalf("fixture deny buzz: %+v %v", auth, err)
			}
			f.now = t0.Add(3 * time.Second)
		},
		"D5 denied transcript error": func(t *testing.T, f *p2Fix) {
			p2Must(t, p2Route(f.s, f.cur.toolIdentity(), false, false, false, t0.Add(2*time.Second)))
			f.now = t0.Add(2 * time.Second)
		},
		"D6 denied interrupt pending": func(t *testing.T, f *p2Fix) {
			p2Must(t, p2Route(f.s, f.cur.toolIdentity(), false, true, true, t0.Add(2*time.Second)))
			f.now = t0.Add(2 * time.Second)
		},
		"X1 expired pending no_result": func(t *testing.T, f *p2Fix) { p2Expire(t, f) },
		"X2 expired approved no_result": func(t *testing.T, f *p2Fix) {
			approveBuzz(t, f)
			p2Expire(t, f)
		},
		"X3 expired failed": func(t *testing.T, f *p2Fix) {
			approveBuzz(t, f)
			failCur(t, f, t0.Add(4*time.Second))
			p2Expire(t, f)
		},
		"X4 expired canceled active": func(t *testing.T, f *p2Fix) {
			approveBuzz(t, f)
			p2Must(t, p2Route(f.s, f.cur.toolIdentity(), false, true, true, t0.Add(4*time.Second)))
			f.now = t0.Add(4 * time.Second)
		},
		"X5 pending after policy change": func(t *testing.T, f *p2Fix) {
			other := classified("p2-policy-change")
			other.Policy.ApprovalTTLSeconds = 7200
			_, err := f.s.Prepare(other, t0.Add(2*time.Second))
			p2Must(t, err)
			f.now = t0.Add(2 * time.Second)
		},
		"X6 expired pending late failure settled": func(t *testing.T, f *p2Fix) {
			p2Expire(t, f)
			p2Must(t, p2Route(f.s, f.cur.toolIdentity(), false, true, false, f.now.Add(time.Second)))
			f.now = f.now.Add(time.Second)
		},
		"X7 expired terminal retry no_result": func(t *testing.T, f *p2Fix) {
			failCur(t, f, t0.Add(4*time.Second))
			retry(t, f, "p2-retry-1", t0.Add(5*time.Second))
			p2Expire(t, f)
		},
		"S1 spent buzz": func(t *testing.T, f *p2Fix) {
			approveBuzz(t, f)
			p2Must(t, p2Route(f.s, f.cur.toolIdentity(), true, false, false, t0.Add(4*time.Second)))
			f.now = t0.Add(4 * time.Second)
		},
		"S2 spent terminal": func(t *testing.T, f *p2Fix) {
			p2Must(t, p2Route(f.s, f.cur.toolIdentity(), true, false, false, t0.Add(4*time.Second)))
			f.now = t0.Add(4 * time.Second)
		},
		"S3 spent after denied gate": func(t *testing.T, f *p2Fix) {
			p2Must(t, f.s.DenyTool(f.id, f.orig.ToolCallID, "fixture gate denial", t0.Add(time.Second)))
			p2Must(t, p2Route(f.s, f.cur.toolIdentity(), true, false, false, t0.Add(4*time.Second)))
			f.now = t0.Add(4 * time.Second)
		},
	}
}

func newStateMachineStore(t *testing.T) *Store {
	t.Helper()
	base := t.TempDir()
	identity, err := fsq.SnapshotDeliveryRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(base, identity)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := QueueRootScope(base, "")
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(root, scope)
}

func newP2Fix(t *testing.T, name string, build func(*testing.T, *p2Fix)) *p2Fix {
	t.Helper()
	s := newStateMachineStore(t)
	call := classified("p2-orig")
	switch name {
	case "P2 pending bypass":
		call.PermissionMode = "bypassPermissions"
	case "P3 pending missing mode":
		call.PermissionMode = "missing"
	case "P4 pending dontAsk":
		call.PermissionMode = "dontAsk"
	}
	f := &p2Fix{s: s, orig: call, cur: call, now: testTime, binding: fmt.Sprintf("p2-%d", p2Seq.Add(1))}
	pendingMode := call.PermissionMode
	if name == "P2 pending bypass" || name == "P3 pending missing mode" || name == "P4 pending dontAsk" {
		call.PermissionMode = "default"
	}
	switch name {
	case "D2 denied channel unavailable":
		c := call
		c.Facts.OwnerChannel = ""
		auth, err := s.Prepare(c, testTime)
		if err != nil || auth.Decision != gate.Deny {
			t.Fatalf("fixture channel unavailable: %+v %v", auth, err)
		}
		f.id = auth.RequestID
	case "D3 denied invalid":
		auth, err := s.denyInvalid(call, testTime)
		if err != nil || auth.Decision != gate.Deny {
			t.Fatalf("fixture invalid: %+v %v", auth, err)
		}
		f.id = auth.RequestID
	default:
		auth, err := s.Prepare(call, testTime)
		if err != nil || auth.Decision != gate.Ask {
			t.Fatalf("fixture first: %+v %v", auth, err)
		}
		f.id = auth.RequestID
		if pendingMode != call.PermissionMode {
			forcePermissionMode(t, s, f.id, pendingMode, testTime)
		}
		build(t, f)
	}
	return f
}

type p2Event struct {
	name string
	// legalApprove: this event may legally move a Pending request to Approved
	// with this evidence channel.
	legalApprove string
	run          func(t *testing.T, f *p2Fix, now time.Time) []Authorization
}

func p2Events() []p2Event {
	pre := func(mut func(*Call)) func(*testing.T, *p2Fix, time.Time) []Authorization {
		return func(_ *testing.T, f *p2Fix, now time.Time) []Authorization {
			c := classified("p2-new-call")
			if mut != nil {
				mut(&c)
			}
			auth, _ := f.s.Prepare(c, now)
			return []Authorization{auth}
		}
	}
	post := func(succeeded, failure, interrupt bool, mut func(*ToolIdentity)) func(*testing.T, *p2Fix, time.Time) []Authorization {
		return func(_ *testing.T, f *p2Fix, now time.Time) []Authorization {
			id := f.cur.toolIdentity()
			if mut != nil {
				mut(&id)
			}
			_ = p2Route(f.s, id, succeeded, failure, interrupt, now)
			return nil
		}
	}
	otherInput := json.RawMessage(`{"command":"gh pr merge 43","description":"do-not-store-this-secret"}`)
	return []p2Event{
		{name: "E01 PreToolUse same input new id", run: pre(nil)},
		{name: "E02 PreToolUse replay original id", run: pre(func(c *Call) { c.ToolCallID = "p2-orig" })},
		{name: "E03 PreToolUse replay current id", run: func(_ *testing.T, f *p2Fix, now time.Time) []Authorization {
			auth, _ := f.s.Prepare(f.cur, now)
			return []Authorization{auth}
		}},
		{name: "E04 PreToolUse original id different input", run: pre(func(c *Call) {
			c.ToolCallID = "p2-orig"
			c.Facts.ToolInput = otherInput
			c.Match, _ = gate.Decide(c.Policy, c.Facts)
		})},
		{name: "E05 PreToolUse different session", run: pre(func(c *Call) { c.Facts.Session = "session-2" })},
		{name: "E06 PreToolUse different cwd", run: pre(func(c *Call) {
			c.Facts.Cwd = "/tmp/approval-fixture-other"
			c.Facts.Repository.Worktree = "/tmp/approval-fixture-other"
		})},
		{name: "E07 PreToolUse owner channel unavailable", run: pre(func(c *Call) { c.Facts.OwnerChannel = "" })},
		{name: "E08 PreToolUse invalid metadata", run: func(_ *testing.T, f *p2Fix, now time.Time) []Authorization {
			c := classified("p2-new-call")
			auth, _ := NewEngine(f.s, "seat").Authorize(Call{Policy: c.Policy, Facts: c.Facts, Match: c.Match, ToolCallID: ""}, now)
			return []Authorization{auth}
		}},
		{name: "E09 PostToolUse success", run: post(true, false, false, nil)},
		{name: "E10 PostToolUseFailure", legalApprove: "terminal", run: post(false, true, false, nil)},
		{name: "E11 PostToolUseFailure is_interrupt", run: post(false, true, true, nil)},
		{name: "E12 PostToolUseFailure other input same id", run: post(false, true, false, func(i *ToolIdentity) { i.Input = otherInput })},
		{name: "E13 PostToolUseFailure other session", run: post(false, true, false, func(i *ToolIdentity) { i.Session = "session-2" })},
		{name: "E14 PostToolUseFailure other tool name", run: post(false, true, false, func(i *ToolIdentity) { i.ToolName = "Write" })},
		{name: "E15 PostToolUseFailure other id", run: post(false, true, false, func(i *ToolIdentity) { i.ToolCallID = "p2-unrelated" })},
		{name: "E16 PostToolUseFailure other actor", run: post(false, true, false, func(i *ToolIdentity) { i.Actor = "other-seat" })},
		{name: "E17 PostToolUseFailure replayed x3", legalApprove: "terminal", run: func(t *testing.T, f *p2Fix, now time.Time) []Authorization {
			for i := 0; i < 3; i++ {
				_ = p2Route(f.s, f.cur.toolIdentity(), false, true, false, now.Add(time.Duration(i)*time.Second))
			}
			return nil
		}},
		{name: "E18 PostToolUseFailure then PostToolUse", legalApprove: "terminal", run: func(t *testing.T, f *p2Fix, now time.Time) []Authorization {
			_ = p2Route(f.s, f.cur.toolIdentity(), false, true, false, now)
			_ = p2Route(f.s, f.cur.toolIdentity(), true, false, false, now.Add(time.Second))
			return nil
		}},
		{name: "E19 interrupt then PostToolUseFailure", run: func(t *testing.T, f *p2Fix, now time.Time) []Authorization {
			_ = p2Route(f.s, f.cur.toolIdentity(), false, true, true, now)
			_ = p2Route(f.s, f.cur.toolIdentity(), false, true, false, now.Add(time.Second))
			return nil
		}},
		{name: "E20 transcript success", run: post(true, false, false, nil)},
		{name: "E21 transcript error", run: post(false, false, false, nil)},
		{name: "E22 DenyTool", run: func(_ *testing.T, f *p2Fix, now time.Time) []Authorization {
			_ = f.s.DenyTool(f.id, f.orig.ToolCallID, "p2 gate denial", now)
			return nil
		}},
		{name: "E23 owner approve Buzz", legalApprove: "buzz", run: func(t *testing.T, f *p2Fix, now time.Time) []Authorization {
			auth, _ := f.ownerBuzz(t, now, true)
			return []Authorization{auth}
		}},
		{name: "E24 owner deny Buzz", run: func(t *testing.T, f *p2Fix, now time.Time) []Authorization {
			auth, _ := f.ownerBuzz(t, now, false)
			return []Authorization{auth}
		}},
		{name: "E27 owner replay ResolveOwner only", run: func(_ *testing.T, f *p2Fix, now time.Time) []Authorization {
			auth, _ := f.s.ResolveOwner(f.id, f.orig.ToolCallID, now)
			return []Authorization{auth}
		}},
		{name: "E28 TTL expiry then PreToolUse", run: func(_ *testing.T, f *p2Fix, now time.Time) []Authorization {
			view, _ := f.s.View(f.id, now)
			at := view.ExpiresAt.Add(time.Second)
			if at.Before(now) {
				at = now.Add(time.Hour)
			}
			_ = f.s.transaction(at, func(*State) error { return nil })
			auth, _ := f.s.Prepare(classified("p2-new-call"), at.Add(time.Second))
			return []Authorization{auth}
		}},
		{name: "E29 late PostToolUseFailure after TTL", run: func(_ *testing.T, f *p2Fix, now time.Time) []Authorization {
			view, _ := f.s.View(f.id, now)
			at := view.ExpiresAt.Add(10 * time.Second)
			if at.Before(now) {
				at = now.Add(time.Hour)
			}
			_ = p2Route(f.s, f.cur.toolIdentity(), false, true, false, at)
			auth, _ := f.s.Prepare(classified("p2-new-call"), at.Add(time.Second))
			return []Authorization{auth}
		}},
		{name: "E30 policy revision change", run: pre(func(c *Call) { c.Policy.ApprovalTTLSeconds = 7200 })},
		{name: "E31 clock step back PreToolUse", run: func(_ *testing.T, f *p2Fix, _ time.Time) []Authorization {
			auth, _ := f.s.Prepare(classified("p2-new-call"), testTime.Add(-time.Hour))
			return []Authorization{auth}
		}},
		{name: "E32 clock step back PostToolUseFailure", run: func(_ *testing.T, f *p2Fix, _ time.Time) []Authorization {
			_ = p2Route(f.s, f.cur.toolIdentity(), false, true, false, testTime.Add(-time.Hour))
			return nil
		}},
		{name: "E33 store read error", run: func(t *testing.T, f *p2Fix, now time.Time) []Authorization {
			path := filepath.Join(f.s.root.Base(), statePath)
			p2Must(t, os.Chmod(path, 0o644))
			auth, err := f.s.Prepare(classified("p2-new-call"), now)
			_ = p2Route(f.s, f.cur.toolIdentity(), false, true, false, now)
			p2Must(t, os.Chmod(path, 0o600))
			if err == nil || auth.Decision != gate.Deny {
				t.Errorf("store read error allowed: %+v %v", auth, err)
			}
			return []Authorization{auth}
		}},
		{name: "E34 store write error", run: func(t *testing.T, f *p2Fix, now time.Time) []Authorization {
			dir := filepath.Join(f.s.root.Base(), "extensions", "actiongate")
			p2Must(t, os.Chmod(dir, 0o500))
			auth, _ := f.s.Prepare(classified("p2-new-call"), now)
			_ = p2Route(f.s, f.cur.toolIdentity(), false, true, false, now)
			p2Must(t, os.Chmod(dir, 0o700))
			return []Authorization{auth}
		}},
		{name: "E35 concurrent failure+owner approve+pre", legalApprove: "any", run: func(t *testing.T, f *p2Fix, now time.Time) []Authorization {
			var wg sync.WaitGroup
			var mu sync.Mutex
			var out []Authorization
			f.dialogFor(t, now) // prepare dialog serially (test helper uses t)
			view, _ := f.s.View(f.id, now)
			dir, _ := dialog.DirFor(f.binding)
			if view.DialogID != "" {
				if _, _, _, resolved, _ := dialog.Lookup(dir, view.DialogID); resolved == nil {
					resolveDialog(t, dir, view.DialogID, dialog.ByBuzz, true, now.Add(time.Second))
				}
			}
			for i := 0; i < 3; i++ {
				wg.Add(3)
				go func() {
					defer wg.Done()
					_ = p2Route(f.s, f.cur.toolIdentity(), false, true, false, now.Add(3*time.Second))
				}()
				go func() {
					defer wg.Done()
					a, _ := f.s.ResolveOwner(f.id, f.orig.ToolCallID, now.Add(3*time.Second))
					mu.Lock()
					out = append(out, a)
					mu.Unlock()
				}()
				go func(i int) {
					defer wg.Done()
					a, _ := f.s.Prepare(classified(fmt.Sprintf("p2-concurrent-%d", i)), now.Add(4*time.Second))
					mu.Lock()
					out = append(out, a)
					mu.Unlock()
				}(i)
			}
			wg.Wait()
			return out
		}},
		{name: "E36 concurrent interrupt+failure", legalApprove: "terminal", run: func(_ *testing.T, f *p2Fix, now time.Time) []Authorization {
			var wg sync.WaitGroup
			wg.Add(2)
			go func() { defer wg.Done(); _ = p2Route(f.s, f.cur.toolIdentity(), false, true, true, now) }()
			go func() {
				defer wg.Done()
				_ = p2Route(f.s, f.cur.toolIdentity(), false, true, false, now.Add(time.Second))
			}()
			wg.Wait()
			return nil
		}},
		{name: "E37 FinishTool digest-only failure", run: func(_ *testing.T, f *p2Fix, now time.Time) []Authorization {
			id := f.cur.toolIdentity()
			id.ToolCallID = ""
			_, _ = f.s.FinishTool(id, false, now)
			return nil
		}},
		{name: "E38 BindTool after decision", run: func(t *testing.T, f *p2Fix, now time.Time) []Authorization {
			dir, _ := dialog.DirFor(f.binding)
			req := dialog.Request{ID: dialog.NewID(), Harness: f.orig.Facts.Harness, Session: f.orig.Facts.Session, Tool: f.orig.Facts.ToolName,
				Text: "late", OpenedAt: now, PID: os.Getpid(), ApprovalRequest: f.id, ToolCallID: f.orig.ToolCallID,
				Options: []dialog.Option{{N: 1, Value: "allow", Label: "Allow once", Scope: dialog.ScopeOnce}}}
			_ = dialog.Open(dir, req)
			_, _ = f.s.BindTool(f.orig.toolIdentity(), f.binding, req, now)
			return nil
		}},
	}
}

func p2Allows(state State, requestID string) int {
	n := 0
	for _, a := range state.Attempts {
		if a.Request == requestID && a.Decision == gate.Allow {
			n++
		}
	}
	return n
}

func p2LegalApprovalEvent(previous Request, event p2Event, current Request) bool {
	if previous.Status != Pending || current.Status != Approved || current.EvidenceChannel == "" {
		return false
	}
	if !gate.PermissionModeAsks(previous.PermissionMode) {
		return false
	}
	return event.legalApprove == current.EvidenceChannel || event.legalApprove == "any"
}

func TestApprovalStateMachineExhaustive(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	states := p2States()
	names := make([]string, 0, len(states))
	for name := range states {
		names = append(names, name)
	}
	sort.Strings(names)
	events := p2Events()
	var cells, approvals, allowsSeen int
	var mu sync.Mutex
	for _, stateName := range names {
		for _, event := range events {
			stateName, event := stateName, event
			t.Run(stateName+"/"+event.name, func(t *testing.T) {
				t.Parallel()
				f := newP2Fix(t, stateName, states[stateName])
				before, err := load(f.s.root)
				if err != nil {
					t.Fatal(err)
				}
				now := f.now.Add(20 * time.Second)
				auths := event.run(t, f, now)
				after, err := load(f.s.root)
				if err != nil {
					t.Fatalf("state unreadable after event: %v", err)
				}
				mu.Lock()
				cells++
				mu.Unlock()
				for id, r := range after.Requests {
					prev, existed := before.Requests[id]
					// I1: only a Pending request may become Approved, and only by a
					// legal owner/terminal event with matching evidence.
					if r.Status == Approved && (!existed || prev.Status != Approved) {
						legal := existed && p2LegalApprovalEvent(prev, event, r)
						if !legal {
							t.Errorf("ILLEGAL edge into Approved: %v -> approved (evidence %q) by %s", prev.Status, r.EvidenceChannel, event.name)
						}
						mu.Lock()
						approvals++
						mu.Unlock()
					}
					// I2: closed requests never reopen.
					if existed && (prev.Status == Denied || prev.Status == Expired || prev.Status == Spent) &&
						(r.Status == Pending || r.Status == Approved) {
						t.Errorf("closed request reopened: %v -> %v by %s", prev.Status, r.Status, event.name)
					}
					// I2b: owner denial is immutable.
					if existed && prev.Status == Denied && prev.EvidenceChannel != "" && r.Status != Denied {
						t.Errorf("owner denial changed: %v -> %v by %s", prev.Status, r.Status, event.name)
					}
					// I3: execution bound.
					if n := p2Allows(after, id); n > maxExecutionsPerApproval {
						t.Errorf("request %s has %d allow reservations", id, n)
					}
					// I4: idle->active only by PreToolUse on an Approved request
					// with owner evidence.
					if existed && prev.ActiveAttempt == "" && r.ActiveAttempt != "" {
						ok := prev.Status == Approved && prev.EvidenceChannel != "" ||
							prev.Status == Pending && event.legalApprove != "" && event.legalApprove != "terminal"
						if !ok {
							t.Errorf("active attempt without owner evidence: %+v by %s", prev, event.name)
						}
					}
				}
				// I5: every Allow returned by the event names a request that
				// was Approved with owner evidence or legally approved now.
				for _, auth := range auths {
					if auth.Decision != gate.Allow {
						continue
					}
					mu.Lock()
					allowsSeen++
					mu.Unlock()
					prev, existed := before.Requests[auth.RequestID]
					cur := after.Requests[auth.RequestID]
					ok := existed && prev.Status == Approved && prev.EvidenceChannel != "" ||
						existed && p2LegalApprovalEvent(prev, event, cur)
					if !ok {
						t.Errorf("ALLOW without owner evidence by %s: auth=%+v prev=%+v", event.name, auth, prev)
					}
				}
				// I6 probe: a fresh exact call after the event.
				probe, _ := f.s.Prepare(classified("p2-probe"), now.Add(30*time.Second))
				if probe.Decision == gate.Allow {
					prev, existed := before.Requests[probe.RequestID]
					cur := after.Requests[probe.RequestID]
					ok := existed && prev.Status == Approved && prev.EvidenceChannel != "" ||
						existed && p2LegalApprovalEvent(prev, event, cur)
					if !ok {
						t.Errorf("PROBE reused unauthorized approval after %s: probe=%+v prev=%+v cur=%+v", event.name, probe, prev, cur)
					}
				}
			})
		}
	}
	t.Cleanup(func() {
		t.Logf("matrix: %d states x %d events = %d cells; approvals observed=%d; event allows=%d", len(names), len(events), cells, approvals, allowsSeen)
	})
}

// Positive controls: the matrix must not pass by denying everything.
func TestApprovalStateMachinePositiveControls(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	states := p2States()
	for _, tc := range []struct {
		state, event string
		want         Status
	}{
		{"P0 pending", "E23 owner approve Buzz", Approved},
		{"P0 pending", "E10 PostToolUseFailure", Approved},
		{"P2 pending bypass", "E10 PostToolUseFailure", Pending},
		{"P3 pending missing mode", "E10 PostToolUseFailure", Pending},
		{"P4 pending dontAsk", "E10 PostToolUseFailure", Pending},
		{"P0 pending", "E11 PostToolUseFailure is_interrupt", Denied},
		{"A1 approved active buzz", "E11 PostToolUseFailure is_interrupt", Expired},
		{"A1 approved active buzz", "E10 PostToolUseFailure", Approved},
		{"A1 approved active buzz", "E09 PostToolUse success", Spent},
		{"D1 denied DenyTool", "E10 PostToolUseFailure", Denied},
		{"D2 denied channel unavailable", "E10 PostToolUseFailure", Denied},
		{"D3 denied invalid", "E10 PostToolUseFailure", Denied},
		{"D6 denied interrupt pending", "E10 PostToolUseFailure", Denied},
		{"X4 expired canceled active", "E10 PostToolUseFailure", Expired},
	} {
		t.Run(tc.state+"/"+tc.event, func(t *testing.T) {
			f := newP2Fix(t, tc.state, states[tc.state])
			for _, e := range p2Events() {
				if e.name == tc.event {
					e.run(t, f, f.now.Add(20*time.Second))
				}
			}
			view, err := f.s.View(f.id, f.now.Add(21*time.Second))
			if err != nil || view.Status != tc.want {
				t.Fatalf("status = %v, want %v (%v)", view.Status, tc.want, err)
			}
		})
	}
	// Retry from A3 is allowed.
	f := newP2Fix(t, "A3 retry allowed buzz", states["A3 retry allowed buzz"])
	auth, err := f.s.Prepare(classified("p2-retry-ok"), f.now.Add(20*time.Second))
	if err != nil || auth.Decision != gate.Allow {
		t.Fatalf("legal retry refused: %+v %v", auth, err)
	}
	// Exhausted A6 is not.
	f = newP2Fix(t, "A6 approved exhausted", states["A6 approved exhausted"])
	auth, err = f.s.Prepare(classified("p2-retry-4"), f.now.Add(20*time.Second))
	if err != nil || auth.Decision != gate.Ask {
		t.Fatalf("fourth reservation = %+v %v", auth, err)
	}
}
