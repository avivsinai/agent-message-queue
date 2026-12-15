package actiongate

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/gatefacts"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func fingerprintFixture() (gate.Policy, string, gate.Facts) {
	return gate.Policy{Enabled: true}, "seat-a", gate.Facts{
		Session: "session-1", Harness: "claude", Cwd: "/workspace/seat/subdir",
		ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"gh pr merge 42 --repo github.com/example/project --match-head-commit 0123456789abcdef0123456789abcdef01234567","description":"merge"}`),
		OwnerChannel: "terminal", PullRequestTarget: "42", PullRequestRepo: "github.com/example/project", PullRequestHead: testPullRequestHead,
		Repository: gate.Repository{
			Worktree: "/workspace/seat", CurrentBranch: "feature",
			Remotes:         map[string]string{"origin": "git@example.test:seat/project.git"},
			DefaultBranches: map[string]string{"origin": "main"},
			Tags:            map[string]bool{"v1.2.3": true}, TagsComplete: true,
		},
	}
}

func checksum(t *testing.T, policy gate.Policy, seat string, facts gate.Facts) (string, string) {
	t.Helper()
	scope := RootScope{BaseRoot: "/queue/base", QueueSession: "fleet"}
	revision, digest, err := Fingerprint(policy, seat, scope, facts)
	if err != nil {
		t.Fatal(err)
	}
	if len(digest) != 64 || len(revision) != 64 {
		t.Fatalf("digest lengths = %d, %d", len(digest), len(revision))
	}
	return digest, revision
}

func TestFingerprintBindsTheExactStepAndPolicy(t *testing.T) {
	policy, seat, facts := fingerprintFixture()
	digest, _ := checksum(t, policy, seat, facts)
	if again, againRevision := checksum(t, policy, seat, facts); digest != again {
		t.Fatalf("identical facts changed policy revision %q", againRevision)
	}
	mutations := map[string]func(*gate.Policy, *string, *gate.Facts){
		"policy":            func(p *gate.Policy, _ *string, _ *gate.Facts) { p.ApprovalTTLSeconds = 60 },
		"seat":              func(_ *gate.Policy, s *string, _ *gate.Facts) { *s = "seat-b" },
		"session":           func(_ *gate.Policy, _ *string, f *gate.Facts) { f.Session = "session-2" },
		"harness":           func(_ *gate.Policy, _ *string, f *gate.Facts) { f.Harness = "pi" },
		"working directory": func(_ *gate.Policy, _ *string, f *gate.Facts) { f.Cwd = "/workspace/seat/other" },
		"worktree":          func(_ *gate.Policy, _ *string, f *gate.Facts) { f.Repository.Worktree = "/workspace/other" },
		"checkout kind":     func(_ *gate.Policy, _ *string, f *gate.Facts) { f.Checkout = gate.CheckoutPrimary },
		"seat presence":     func(_ *gate.Policy, _ *string, f *gate.Facts) { f.Seats = gate.SeatsPresent },
		"branch claims": func(_ *gate.Policy, _ *string, f *gate.Facts) {
			f.Repository.BranchWorktrees = map[string][]string{"claimed": {"/workspace/other"}}
		},
		"branch claim completeness": func(_ *gate.Policy, _ *string, f *gate.Facts) {
			f.Repository.BranchWorktreesComplete = true
		},
		"remote": func(_ *gate.Policy, _ *string, f *gate.Facts) {
			f.Repository.Remotes = maps.Clone(f.Repository.Remotes)
			f.Repository.Remotes["origin"] = "git@example.test:other/project.git"
		},
		"tool": func(_ *gate.Policy, _ *string, f *gate.Facts) { f.ToolName = "bash" },
		"input": func(_ *gate.Policy, _ *string, f *gate.Facts) {
			f.ToolInput = json.RawMessage(`{"command":"gh pr merge 43 --repo github.com/example/project --match-head-commit 0123456789abcdef0123456789abcdef01234567","description":"merge"}`)
		},
		"pull request target": func(_ *gate.Policy, _ *string, f *gate.Facts) {
			f.PullRequestTarget = "43"
		},
		"pull request repo": func(_ *gate.Policy, _ *string, f *gate.Facts) {
			f.PullRequestRepo = "github.com/example/other"
		},
		"pull request host": func(_ *gate.Policy, _ *string, f *gate.Facts) {
			f.PullRequestRepo = "ghe.example.com/example/project"
		},
		"pull request head": func(_ *gate.Policy, _ *string, f *gate.Facts) {
			f.PullRequestHead = "1111111111111111111111111111111111111111"
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			candidatePolicy, candidateSeat, candidateFacts := policy, seat, facts
			mutate(&candidatePolicy, &candidateSeat, &candidateFacts)
			other, _ := checksum(t, candidatePolicy, candidateSeat, candidateFacts)
			if other == digest {
				t.Fatal("changed fact did not change the digest")
			}
		})
	}
}

func TestFingerprintBindsResolvedDirectoryIdentity(t *testing.T) {
	policy, seat, facts := fingerprintFixture()
	facts.ToolInput = json.RawMessage(`{"command":"rm -f ps/../x"}`)
	facts.Repository.ResolvedWorktree = "/workspace/seat"
	facts.DirectoryResolutionComplete = true
	key := "/workspace/seat/subdir/ps/.."
	facts.ResolvedDirectories = map[string]gate.ResolvedDirectory{
		key: {Logical: "/workspace/seat/subdir", Physical: "/workspace/seat/subdir/sub"},
	}
	inside, _ := checksum(t, policy, seat, facts)
	facts.ResolvedDirectories[key] = gate.ResolvedDirectory{Logical: "/workspace/seat", Physical: "/workspace/other"}
	outside, _ := checksum(t, policy, seat, facts)
	if inside == outside {
		t.Fatal("retargeting a raw deletion operand did not change the digest")
	}
}

func TestDirectoryEvidenceControlsApprovalReuse(t *testing.T) {
	for _, test := range []struct {
		name          string
		complete      bool
		finish        bool
		terminal      bool
		legacy        bool
		sameToolCall  bool
		before        Status
		after         Status
		decision      string
		sameRequestID bool
	}{
		{name: "incomplete after failure is one time", finish: true, before: Expired, after: Expired, decision: gate.Ask},
		{name: "incomplete replay requires a fresh call", sameToolCall: true, before: Approved, after: Expired, decision: gate.Deny, sameRequestID: true},
		{name: "incomplete fresh call gets a new request", before: Approved, after: Expired, decision: gate.Ask},
		{name: "incomplete after terminal failure is one time", terminal: true, before: Expired, after: Expired, decision: gate.Ask},
		{name: "legacy incomplete record is one time", legacy: true, finish: true, before: Approved, after: Expired, decision: gate.Ask},
		{name: "complete reuses after failure", complete: true, finish: true, before: Approved, after: Approved, decision: gate.Allow, sameRequestID: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			policy, seat, facts := fingerprintFixture()
			facts.Repository.ResolvedWorktree = facts.Repository.Worktree
			if test.complete {
				facts.ToolInput = json.RawMessage(`{"command":"rm -rf build/*"}`)
				key := "/workspace/seat/subdir/build"
				facts.ResolvedDirectories = map[string]gate.ResolvedDirectory{
					key: {Logical: "/workspace/seat/subdir/build", Physical: "/workspace/seat/subdir/build"},
				}
				facts.DirectoryResolutionComplete = true
			} else {
				facts.ToolInput = json.RawMessage(`{"command":"cd missing && rm -f ../x"}`)
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				facts = gatefacts.ResolveDirectories(ctx, facts)
			}
			call := Call{Actor: seat, Policy: policy, Facts: facts, ToolCallID: "tool-directory-1", PermissionMode: "default"}
			call.Match, _ = gate.Decide(policy, facts)
			s := newTestStore(t)
			first, err := s.Prepare(call, testTime)
			if err != nil || first.Decision != gate.Ask {
				t.Fatalf("first request = %+v, %v", first, err)
			}
			if test.terminal {
				if found, err := s.FailStartedNativeTool(call.toolIdentity(), testTime.Add(4*time.Second)); err != nil || !found {
					t.Fatalf("terminal failure = %t, %v", found, err)
				}
			} else {
				approve(t, s, call, first.RequestID, dialog.ByBuzz)
			}
			if test.legacy {
				if err := s.transaction(testTime.Add(3*time.Second), func(state *State) error {
					r := state.Requests[first.RequestID]
					r.DirectoryEvidenceIncomplete = false
					state.Requests[first.RequestID] = r
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if test.finish {
				if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(4*time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			original, err := s.View(first.RequestID, testTime.Add(5*time.Second))
			if err != nil || original.Status != test.before || !test.legacy && original.DirectoryEvidenceIncomplete == test.complete {
				t.Fatalf("original approval = %+v, %v; want %s", original, err, test.before)
			}
			retry := call
			if !test.sameToolCall {
				retry.ToolCallID = "tool-directory-2"
			}
			retry.Match, _ = gate.Decide(policy, retry.Facts)
			authorization, err := s.Prepare(retry, testTime.Add(5*time.Second))
			sameRequestID := authorization.RequestID == first.RequestID
			if err != nil || authorization.Decision != test.decision || sameRequestID != test.sameRequestID {
				t.Fatalf("retry = %+v, %v", authorization, err)
			}
			original, err = s.View(first.RequestID, testTime.Add(5*time.Second))
			if err != nil || original.Status != test.after {
				t.Fatalf("approval after retry = %+v, %v; want %s", original, err, test.after)
			}
			if test.sameToolCall {
				requests := 0
				if err := s.transaction(testTime.Add(5*time.Second), func(state *State) error {
					requests = len(state.Requests)
					return errReadOnly
				}); err != nil || requests != 1 {
					t.Fatalf("replay request count = %d, %v; want one", requests, err)
				}
			}
		})
	}
}

func TestFailedCompletionReplayAfterOneTimeExpiry(t *testing.T) {
	policy, seat, facts := fingerprintFixture()
	facts.Repository.ResolvedWorktree = facts.Repository.Worktree
	facts.ToolInput = json.RawMessage(`{"command":"cd missing && rm -f ../x"}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	facts = gatefacts.ResolveDirectories(ctx, facts)
	call := Call{Actor: seat, Policy: policy, Facts: facts, ToolCallID: "tool-directory-expiry", PermissionMode: "default"}
	call.Match, _ = gate.Decide(policy, facts)
	s := newTestStore(t)
	first, err := s.Prepare(call, testTime)
	if err != nil || first.Decision != gate.Ask {
		t.Fatalf("first request = %+v, %v", first, err)
	}
	approve(t, s, call, first.RequestID, dialog.ByBuzz)
	if _, err := s.Prepare(call, testTime.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	for replay := 0; replay < 2; replay++ {
		if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(6*time.Second)); err != nil {
			t.Fatalf("failed completion replay %d: %v", replay+1, err)
		}
	}
	original, err := s.View(first.RequestID, testTime.Add(7*time.Second))
	if err != nil || original.Status != Expired || original.ActiveAttempt != "" {
		t.Fatalf("expired completion = %+v, %v", original, err)
	}
}

func TestChangedFactsCannotReallocateActiveOneTimeIdentity(t *testing.T) {
	policy, seat, facts := fingerprintFixture()
	facts.Repository.ResolvedWorktree = facts.Repository.Worktree
	facts.ToolInput = json.RawMessage(`{"command":"cd missing && rm -f ../x"}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	facts = gatefacts.ResolveDirectories(ctx, facts)
	call := Call{Actor: seat, Policy: policy, Facts: facts, ToolCallID: "tool-active-one-time", PermissionMode: "default"}
	call.Match, _ = gate.Decide(policy, facts)
	s := newTestStore(t)
	first, err := s.Prepare(call, testTime)
	if err != nil || first.Decision != gate.Ask {
		t.Fatalf("first request = %+v, %v", first, err)
	}
	approve(t, s, call, first.RequestID, dialog.ByBuzz)
	changed := call
	changed.Facts.Repository.CurrentBranch = "different-branch"
	changed.Match, _ = gate.Decide(policy, changed.Facts)
	got, err := s.Prepare(changed, testTime.Add(4*time.Second))
	if err != nil || got.Decision != gate.Deny || got.RequestID != first.RequestID || requestCountAt(t, s, testTime.Add(4*time.Second)) != 1 {
		t.Fatalf("changed active replay = %+v, %v; want denial on original", got, err)
	}
	original, err := s.View(first.RequestID, testTime.Add(4*time.Second))
	if err != nil || original.Status != Approved || original.ActiveAttempt != original.Attempt {
		t.Fatalf("original active approval = %+v, %v", original, err)
	}
	fresh := changed
	fresh.ToolCallID = "tool-active-one-time-fresh"
	if got, err := s.Prepare(fresh, testTime.Add(5*time.Second)); err != nil || got.Decision != gate.Ask || got.RequestID == first.RequestID {
		t.Fatalf("fresh call with changed facts = %+v, %v", got, err)
	}
}

func TestChangedFactsCannotReallocatePendingOrDeniedOneTimeIdentity(t *testing.T) {
	for _, status := range []Status{Pending, Denied} {
		for _, change := range []string{"branch", "worktree", "policy"} {
			t.Run(strings.ToLower(string(status))+" "+change, func(t *testing.T) {
				policy, seat, facts := fingerprintFixture()
				facts.Repository.ResolvedWorktree = facts.Repository.Worktree
				facts.ToolInput = json.RawMessage(`{"command":"cd missing && rm -f ../x"}`)
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				facts = gatefacts.ResolveDirectories(ctx, facts)
				call := Call{Actor: seat, Policy: policy, Facts: facts, ToolCallID: "tool-live-one-time", PermissionMode: "default"}
				call.Match, _ = gate.Decide(policy, facts)
				s := newTestStore(t)
				first, err := s.Prepare(call, testTime)
				if err != nil || first.Decision != gate.Ask {
					t.Fatalf("first request = %+v, %v", first, err)
				}
				if status == Denied {
					dir := openDialog(t, s, call, first.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
					request, _ := s.View(first.RequestID, testTime)
					resolveDialog(t, dir, request.DialogID, dialog.ByBuzz, false, testTime.Add(2*time.Second))
					if decision, err := s.ResolveOwner(first.RequestID, call.ToolCallID, testTime.Add(3*time.Second)); err != nil || decision.Decision != gate.Deny {
						t.Fatalf("owner denial = %+v, %v", decision, err)
					}
				}
				changed := call
				switch change {
				case "branch":
					changed.Facts.Repository.CurrentBranch = "different-branch"
				case "worktree":
					changed.Facts.Repository.ResolvedWorktree = "/workspace/seat-moved"
				case "policy":
					changed.Policy = gate.Policy{Enabled: true, ProtectedBranches: []string{"release"}}
				}
				changed.Match, _ = gate.Decide(changed.Policy, changed.Facts)
				got, err := s.Prepare(changed, testTime.Add(4*time.Second))
				if err != nil || got.Decision != gate.Deny || got.RequestID != first.RequestID || requestCountAt(t, s, testTime.Add(4*time.Second)) != 1 {
					t.Fatalf("changed %s = %+v, %v; want denial on original", change, got, err)
				}
				original, err := s.View(first.RequestID, testTime.Add(4*time.Second))
				if err != nil || original.Status != status {
					t.Fatalf("original status = %s, %v; want %s", original.Status, err, status)
				}
				fresh := changed
				fresh.ToolCallID = "tool-live-one-time-fresh"
				if got, err := s.Prepare(fresh, testTime.Add(5*time.Second)); err != nil || got.Decision != gate.Ask || got.RequestID == first.RequestID {
					t.Fatalf("fresh call with changed %s = %+v, %v", change, got, err)
				}
			})
		}
	}
	t.Run("complete evidence keeps fingerprint selection", func(t *testing.T) {
		policy, seat, facts := fingerprintFixture()
		facts.Repository.ResolvedWorktree = facts.Repository.Worktree
		facts.ToolInput = json.RawMessage(`{"command":"rm -rf build/*"}`)
		key := "/workspace/seat/subdir/build"
		facts.ResolvedDirectories = map[string]gate.ResolvedDirectory{key: {Logical: key, Physical: key}}
		facts.DirectoryResolutionComplete = true
		call := Call{Actor: seat, Policy: policy, Facts: facts, ToolCallID: "tool-complete-changed", PermissionMode: "default"}
		call.Match, _ = gate.Decide(policy, facts)
		s := newTestStore(t)
		first, err := s.Prepare(call, testTime)
		if err != nil || first.Decision != gate.Ask {
			t.Fatalf("first request = %+v, %v", first, err)
		}
		approve(t, s, call, first.RequestID, dialog.ByBuzz)
		changed := call
		changed.Facts.Repository.CurrentBranch = "different-branch"
		got, err := s.Prepare(changed, testTime.Add(4*time.Second))
		if err != nil || got.Decision != gate.Ask || got.RequestID == first.RequestID || requestCountAt(t, s, testTime.Add(4*time.Second)) != 2 {
			t.Fatalf("complete evidence with changed facts = %+v, %v; want new request", got, err)
		}
	})
}

func TestOneTimeReplayAfterSuccessStaysBound(t *testing.T) {
	for _, test := range []struct {
		name          string
		replayRunning bool
	}{
		{name: "normal success"},
		{name: "late success after replay expiry", replayRunning: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			policy, seat, facts := fingerprintFixture()
			facts.Repository.ResolvedWorktree = facts.Repository.Worktree
			facts.ToolInput = json.RawMessage(`{"command":"cd missing && rm -f ../x"}`)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			facts = gatefacts.ResolveDirectories(ctx, facts)
			call := Call{Actor: seat, Policy: policy, Facts: facts, ToolCallID: "tool-one-time-success", PermissionMode: "default"}
			call.Match, _ = gate.Decide(policy, facts)
			s := newTestStore(t)
			first, err := s.Prepare(call, testTime)
			if err != nil || first.Decision != gate.Ask {
				t.Fatalf("first request = %+v, %v", first, err)
			}
			approve(t, s, call, first.RequestID, dialog.ByBuzz)
			if test.replayRunning {
				if got, err := s.Prepare(call, testTime.Add(4*time.Second)); err != nil || got.Decision != gate.Deny {
					t.Fatalf("replay while running = %+v, %v", got, err)
				}
			}
			if err := s.Finish(first.RequestID, call.ToolCallID, true, testTime.Add(5*time.Second)); err != nil {
				t.Fatal(err)
			}
			got, err := s.Prepare(call, testTime.Add(6*time.Second))
			if err != nil || got.Decision != gate.Deny || got.RequestID != first.RequestID || requestCountAt(t, s, testTime.Add(6*time.Second)) != 1 {
				t.Fatalf("same-call replay after success = %+v, %v; want denial on original", got, err)
			}
			fresh := call
			fresh.ToolCallID = "tool-one-time-success-fresh"
			if got, err := s.Prepare(fresh, testTime.Add(7*time.Second)); err != nil || got.Decision != gate.Ask || got.RequestID == first.RequestID {
				t.Fatalf("fresh call after success = %+v, %v", got, err)
			}
		})
	}
}

func requestCountAt(t *testing.T, s *Store, now time.Time) int {
	t.Helper()
	count := 0
	if err := s.transaction(now, func(state *State) error {
		count = len(state.Requests)
		return errReadOnly
	}); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestUnresolvedDirectoryChangeCreatesOneTimeRequest(t *testing.T) {
	for _, test := range []struct {
		name     string
		complete bool
	}{
		{name: "discovered incomplete"},
		{name: "stale complete flag", complete: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			policy, seat, facts := fingerprintFixture()
			facts.Repository.ResolvedWorktree = facts.Repository.Worktree
			facts.DirectoryResolutionComplete = test.complete
			facts.ToolInput = json.RawMessage(`{"command":"cd ./one ./two"}`)
			call := Call{Actor: seat, Policy: policy, Facts: facts, ToolCallID: "tool-unresolved-directory", PermissionMode: "default"}
			call.Match, _ = gate.Decide(policy, facts)
			s := newTestStore(t)
			authorization, err := s.Prepare(call, testTime)
			if err != nil || authorization.Decision != gate.Ask {
				t.Fatalf("unresolved directory request = %+v, %v", authorization, err)
			}
			request, err := s.View(authorization.RequestID, testTime)
			if err != nil || !request.DirectoryEvidenceIncomplete {
				t.Fatalf("unresolved directory evidence = %+v, %v", request, err)
			}
		})
	}
}

func TestDistinctGatedCallsKeepSeparatePendingRequests(t *testing.T) {
	s := newTestStore(t)
	first, err := s.Prepare(classified("distinct-tool-1"), testTime)
	if err != nil {
		t.Fatal(err)
	}
	call := classified("distinct-tool-2")
	call.Facts.ToolInput = json.RawMessage(`{"command":"gh pr merge 43 --repo github.com/example/project --match-head-commit 0123456789abcdef0123456789abcdef01234567","description":"merge"}`)
	call.Facts.PullRequestTarget = "43"
	call.Match, _ = gate.Decide(call.Policy, call.Facts)
	second, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	if second.Decision != gate.Ask || second.RequestID == first.RequestID || second.Fingerprint == first.Fingerprint {
		t.Fatalf("distinct calls were conflated: first = %+v, second = %+v", first, second)
	}
	original, err := s.View(first.RequestID, testTime)
	if err != nil || original.Status != Pending {
		t.Fatalf("distinct call expired the first request: %+v, %v", original, err)
	}
}

func TestChangedPullRequestHeadNeedsNewApproval(t *testing.T) {
	s := newTestStore(t)
	call := classified("original-merge")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	approve(t, s, call, first.RequestID, dialog.ByBuzz)
	call.ToolCallID = "changed-head-merge"
	call.Facts.PullRequestHead = "1111111111111111111111111111111111111111"
	call.Facts.ToolInput = json.RawMessage(`{"command":"gh pr merge 42 --repo github.com/example/project --match-head-commit 1111111111111111111111111111111111111111","description":"do-not-store-this-secret"}`)
	call.Match, _ = gate.Decide(call.Policy, call.Facts)
	second, err := s.Prepare(call, testTime.Add(time.Second))
	if err != nil || second.Decision != gate.Ask || second.RequestID == first.RequestID || second.Fingerprint == first.Fingerprint {
		t.Fatalf("changed head = %+v, %v; want a new approval", second, err)
	}
}

func TestFingerprintCanonicalizesObjectsAndPreservesArrays(t *testing.T) {
	policy, seat, facts := fingerprintFixture()
	digest, _ := checksum(t, policy, seat, facts)
	facts.ToolInput = json.RawMessage(" { \"description\": \"merge\", \"command\": \"gh pr merge 42 --repo github.com/example/project --match-head-commit " + testPullRequestHead + "\" } \n")
	if again, _ := checksum(t, policy, seat, facts); again != digest {
		t.Fatal("insignificant JSON whitespace or key order changed the digest")
	}
	facts.ToolInput = json.RawMessage(`{"edits":[]}`)
	arrayDigest, _ := checksum(t, policy, seat, facts)
	facts.ToolInput = json.RawMessage(`{"edits":null}`)
	if nullDigest, _ := checksum(t, policy, seat, facts); nullDigest == arrayDigest {
		t.Fatal("an empty array was converted to null")
	}
}

func TestFingerprintRejectsAmbiguousInput(t *testing.T) {
	policy, seat, facts := fingerprintFixture()
	for _, input := range []string{"null", "", `{"a":1,"a":2}`, strings.Repeat(`{"a":`, 129) + "null" + strings.Repeat("}", 129)} {
		facts.ToolInput = json.RawMessage(input)
		if _, _, err := Fingerprint(policy, seat, RootScope{BaseRoot: "/queue/base", QueueSession: "fleet"}, facts); err == nil {
			t.Fatalf("ambiguous input %q was accepted", input)
		}
	}
	facts.Session = ""
	if _, _, err := Fingerprint(policy, seat, RootScope{BaseRoot: "/queue/base", QueueSession: "fleet"}, facts); err == nil {
		t.Fatal("missing session was accepted")
	}
	facts = actionFactsForFingerprint(`{"command":"gh pr merge 42"}`)
	facts.Repository.Remotes = map[string]string{"origin": "https://example.test/\xff/repo"}
	if _, _, err := Fingerprint(policy, seat, RootScope{BaseRoot: "/queue/base", QueueSession: "fleet"}, facts); err == nil {
		t.Fatal("invalid repository encoding was accepted")
	}
}

func actionFactsForFingerprint(input string) gate.Facts {
	_, _, facts := fingerprintFixture()
	facts.ToolInput = json.RawMessage(input)
	return facts
}

func TestFingerprintOwnerAvailabilityDoesNotChangeTheStep(t *testing.T) {
	policy, seat, facts := fingerprintFixture()
	digest, _ := checksum(t, policy, seat, facts)
	facts.OwnerChannel = "buzz"
	if buzzDigest, _ := checksum(t, policy, seat, facts); buzzDigest != digest {
		t.Fatal("owner-channel availability changed the action fingerprint")
	}
}

func TestApprovalTTLDefaultsAndValidation(t *testing.T) {
	for seconds, expected := range map[int64]int64{0: 3600, 60: 60} {
		policy, err := (gate.Policy{ApprovalTTLSeconds: seconds}).Normalize()
		if err != nil || policy.ApprovalTTLSeconds != expected {
			t.Fatalf("TTL %d = %+v, %v", seconds, policy, err)
		}
	}
	if _, err := (gate.Policy{ApprovalTTLSeconds: -1}).Normalize(); err == nil {
		t.Fatal("negative approval TTL was accepted")
	}
}
