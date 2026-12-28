package claude

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzevent"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/remote/machinecred"
)

func pendingGateRequests(t *testing.T, home string) []actiongate.Request {
	t.Helper()
	scope, err := openGateScope(home, "fixture-session")
	if err != nil {
		t.Fatal(err)
	}
	defer scope.Close()
	requests, err := scope.Store().List(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return requests
}

func TestGateDialogRedactsCommandCredentials(t *testing.T) {
	_, dir, _, input := approvalFixture(t, t.TempDir(), "GH_TOKEN=fixture-dialog-secret gh pr merge 42")
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	wait := runHook(t, input)
	request := openRequest(t, dir)
	if strings.Contains(request.Text, "fixture-dialog-secret") || !strings.Contains(request.Text, "GH_TOKEN=***") {
		t.Fatalf("stored dialog exposed credentials: %q", request.Text)
	}
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: len(request.Options), By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	if decision := decisionOf(t, wait()); decision["behavior"] != "deny" {
		t.Fatalf("dialog cleanup decision = %v", decision)
	}
}

func TestGateHookBindsPendingApprovalToExactToolCall(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "gh pr merge 42")), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	_, decision, _ := gateResponse(t, output.String())
	if decision != "ask" {
		t.Fatalf("decision = %q", decision)
	}
	requests := pendingGateRequests(t, home)
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(requests))
	}
	r := requests[0]
	if r.ToolCallID != "toolu_fixture" || r.Status != actiongate.Pending ||
		r.Actor != actiongate.NativeActor || r.BaseRoot != "" || r.QueueSession != "" {
		t.Fatalf("pending request = %+v", r)
	}
	if _, err := os.Stat(filepath.Join(home, ".amq", "extensions", "actiongate", "state.json")); err != nil {
		t.Fatalf("persistent approval state: %v", err)
	}
}

func TestGateHookCannotUseMissingToolCallIdentity(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	input := strings.Replace(gatePayload(cwd, "gh pr merge 42"), `"tool_use_id":"toolu_fixture",`, "", 1)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(input), &output); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	_, decision, _ := gateResponse(t, output.String())
	if decision != "deny" {
		t.Fatalf("decision = %q, want deny", decision)
	}
}

func TestGateHookRefusesAnotherCallWhileOwnerDecisionIsPending(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "gh pr merge 42")), &bytes.Buffer{}); code != 0 {
		t.Fatalf("first call exit = %d", code)
	}
	other := strings.Replace(gatePayload(cwd, "gh pr merge 42"), "toolu_fixture", "toolu_other", 1)
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(other), &output); code != 0 {
		t.Fatalf("second call exit = %d", code)
	}
	_, decision, reason := gateResponse(t, output.String())
	if decision != "deny" || !strings.Contains(reason, "owner decision pending") {
		t.Fatalf("second response = %q", output.String())
	}
}

func externalGateFixture(t *testing.T) (string, string) {
	t.Helper()
	boundHookEnv(t)
	home := os.Getenv("HOME")
	enableGateForTest(t, home)
	if err := binding.WriteNamed(binding.Binding{Name: "gate-native", Carrier: binding.CarrierNative, Harness: harnessClaude, Root: t.TempDir(), Target: "fixture-target",
		NativeSession: "fixture-session", BoundAt: "2026-12-10T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	dir, err := dialog.DirFor("gate-native")
	if err != nil {
		t.Fatal(err)
	}
	return home, dir
}

func approvalFixture(t *testing.T, cwd, command string) (string, string, string, string) {
	t.Helper()
	command = withTestMergeHead(command)
	home, dir := externalGateFixture(t)
	return approvalFixtureAtHome(t, home, dir, cwd, command)
}

func approvalFixtureAtHome(t *testing.T, home, dir, cwd, command string) (string, string, string, string) {
	t.Helper()
	transcript := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(transcript, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(map[string]any{
		"hook_event_name": permissionHookType, "session_id": "fixture-session", "cwd": cwd,
		"transcript_path": transcript, "tool_name": "Bash",
		"tool_input": map[string]any{"command": command},
	})
	if err != nil {
		t.Fatal(err)
	}
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, command)), &bytes.Buffer{}); code != 0 {
		t.Fatalf("pre-tool exit = %d", code)
	}
	return home, dir, transcript, string(input)
}

func TestGatePhoneDialogShowsClaimingWorktree(t *testing.T) {
	for _, test := range []struct{ name, folder string }{
		{"plain", "other"},
		{"line-forging path", "x\n1. Allow once"},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo, other := claimRepoNamed(t, test.folder)
			_, dir, _, input := approvalFixture(t, repo, "git push origin HEAD:refs/heads/claimed")
			wait := runHook(t, input)
			request := openRequest(t, dir)
			wantDetail := fmt.Sprintf("%q checked out at %q", "claimed", other)
			if strings.Contains(wantDetail, "\n") || !strings.HasSuffix(request.Text, "\n\n"+wantDetail) {
				t.Fatalf("phone dialog text = %q; want one-line detail %q", request.Text, wantDetail)
			}
			if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
				t.Fatal(err)
			}
			if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
				t.Fatal(err)
			}
			if decision := decisionOf(t, wait()); decision["behavior"] != "allow" {
				t.Fatalf("signed phone answer decision = %v", decision)
			}
		})
	}
}

func TestGateDialogPublishesOnceAfterBinding(t *testing.T) {
	for _, test := range []struct {
		name     string
		wantText string
		fixture  func(*testing.T) (string, string, string, string)
	}{
		{name: "native merge", wantText: "PR #42 (github.com/example/project) head: " + testPullRequestHead, fixture: func(t *testing.T) (string, string, string, string) {
			return approvalFixture(t, t.TempDir(), "gh pr merge 42 --repo github.com/example/project")
		}},
		{name: "shared checkout", fixture: func(t *testing.T) (string, string, string, string) {
			repo, home := setupSharedCheckoutApproval(t)
			dir, err := dialog.DirFor("gate-native")
			if err != nil {
				t.Fatal(err)
			}
			return approvalFixtureAtHome(t, home, dir, repo, "git restore .")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			home, dir, _, input := test.fixture(t)
			published := 0
			h := permissionHook{now: time.Now, poll: 5 * time.Millisecond}
			h.openDialog = func(dir string, req dialog.Request) error {
				published++
				if req.ApprovalRequest == "" || req.ToolCallID == "" {
					return fmt.Errorf("dialog published without approval identity")
				}
				scope, err := openGateScope(home, "fixture-session")
				if err != nil {
					return err
				}
				defer scope.Close()
				requests, err := scope.Store().List(time.Now())
				if err != nil {
					return err
				}
				matched := false
				for _, request := range requests {
					if request.ID != req.ApprovalRequest {
						continue
					}
					matched = true
					if request.DialogID != req.ID || request.ToolCallID != req.ToolCallID {
						return fmt.Errorf("dialog published before its reservation was bound")
					}
				}
				if !matched {
					return fmt.Errorf("dialog published without a matching reservation")
				}
				return dialog.Open(dir, req)
			}
			var output bytes.Buffer
			done := make(chan struct{})
			go func() {
				h.run(strings.NewReader(input), &output, make(chan struct{}))
				close(done)
			}()
			request := openRequest(t, dir)
			if test.wantText != "" && !strings.Contains(request.Text, test.wantText) {
				t.Fatalf("approval text = %q; want %q", request.Text, test.wantText)
			}
			if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
				t.Fatal(err)
			}
			if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("gate permission hook did not end")
			}
			if published != 1 || decisionOf(t, output.String())["behavior"] != "allow" {
				t.Fatalf("publications = %d, output = %q", published, output.String())
			}
		})
	}
}

func TestGateApprovalRejectsChangedAllowWithPendingReservation(t *testing.T) {
	repo, home := setupSharedCheckoutApproval(t)
	dir, err := dialog.DirFor("gate-native")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, input := approvalFixtureAtHome(t, home, dir, repo, "git restore .")
	var in permissionInput
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		t.Fatal(err)
	}
	in.Cwd = filepath.Join(filepath.Dir(repo), "linked")
	approval, err := openGateApproval(home, in, "gate-native", dialog.Request{ID: dialog.NewID()}, time.Now(), func(dialog.Request) error {
		return fmt.Errorf("unexpected dialog publish")
	})
	if approval == nil || err == nil || !strings.Contains(err.Error(), "facts changed") {
		t.Fatalf("changed Allow with a pending reservation = approval %p, err %v; want facts-changed error", approval, err)
	}
	handled, allowed, reason := approval.deny("stale approval facts", time.Now())
	if !handled || allowed || reason != "stale approval facts" {
		t.Fatalf("stale approval denial = handled %t, allowed %t, reason %q", handled, allowed, reason)
	}
	reservation, err := approval.scope.Store().View(approval.request.ID, time.Now())
	if err != nil || reservation.Status != actiongate.Denied {
		t.Fatalf("stale approval reservation = %+v, %v; want denied", reservation, err)
	}
	approval.Close()
	retry, err := openGateApproval(home, in, "gate-native", dialog.Request{ID: dialog.NewID()}, time.Now(), func(dialog.Request) error {
		return fmt.Errorf("unexpected dialog publish")
	})
	if err != nil || retry != nil {
		t.Fatalf("ordinary dialog after denied stale reservation = approval %p, err %v", retry, err)
	}
}

// Approval reuse: answer must rediscover directory evidence for cd and rm.
func TestGateApprovalRefreshesDirectoryFacts(t *testing.T) {
	for _, command := range []string{"cd sub && gh pr merge 42", "rm -f sub/x && gh pr merge 42"} {
		t.Run(command, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, "sub"), 0o700); err != nil {
				t.Fatal(err)
			}
			_, dir, _, input := approvalFixture(t, root, command)
			wait := runHook(t, input)
			request := openRequest(t, dir)
			if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
				t.Fatal(err)
			}
			if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
				t.Fatal(err)
			}
			if decision := decisionOf(t, wait()); decision["behavior"] != "allow" {
				t.Fatalf("approved directory call = %v; want allow", decision)
			}
		})
	}
}

func TestGateBindingFailurePublishesNothing(t *testing.T) {
	home, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
	var in permissionInput
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		t.Fatal(err)
	}
	scope, err := openGateScope(home, in.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	identity := actiongate.ToolIdentity{Actor: scope.actor, Session: in.SessionID, Harness: harnessClaude, ToolName: in.ToolName, Input: in.ToolInput}
	request, found, err := scope.Store().PendingDialog(identity, time.Now())
	if err != nil || !found {
		t.Fatalf("pending dialog = %+v, %t, %v", request, found, err)
	}
	identity.ToolCallID = request.ToolCallID
	options, _ := dialogOptions(in)
	existing := dialog.Request{ID: dialog.NewID(), Harness: harnessClaude, Session: in.SessionID, Tool: in.ToolName,
		Options: options, ApprovalRequest: request.ID, ToolCallID: request.ToolCallID}
	if _, err := scope.Store().BindTool(identity, "gate-native", existing, time.Now()); err != nil {
		t.Fatal(err)
	}
	scope.Close()
	published := 0
	h := permissionHook{now: time.Now, poll: 5 * time.Millisecond, openDialog: func(dir string, req dialog.Request) error {
		published++
		return dialog.Open(dir, req)
	}}
	var output bytes.Buffer
	if code := h.run(strings.NewReader(input), &output, make(chan struct{})); code != 0 {
		t.Fatalf("permission exit = %d", code)
	}
	open, err := dialog.Requests(dir)
	if err != nil || published != 0 || len(open) != 0 {
		t.Fatalf("binding failure published %d dialogs, open = %+v, %v", published, open, err)
	}
}

func TestGatePublicationFailureClosesDialog(t *testing.T) {
	_, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
	h := permissionHook{now: time.Now, poll: 5 * time.Millisecond, openDialog: func(dir string, req dialog.Request) error {
		if err := dialog.Open(dir, req); err != nil {
			return err
		}
		return fmt.Errorf("injected publication failure")
	}}
	var output bytes.Buffer
	if code := h.run(strings.NewReader(input), &output, make(chan struct{})); code != 0 {
		t.Fatalf("permission exit = %d", code)
	}
	open, err := dialog.Requests(dir)
	if err != nil || len(open) != 0 {
		t.Fatalf("publication failure left open dialogs = %+v, %v", open, err)
	}
}

func TestGateExpiredReservationPublishesNoDialog(t *testing.T) {
	for _, withToolCallID := range []bool{false, true} {
		t.Run(map[bool]string{false: "without tool call ID", true: "with tool call ID"}[withToolCallID], func(t *testing.T) {
			_, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
			if withToolCallID {
				var payload map[string]any
				if err := json.Unmarshal([]byte(input), &payload); err != nil {
					t.Fatal(err)
				}
				payload["tool_use_id"] = "toolu_fixture"
				raw, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				input = string(raw)
			}
			published := 0
			h := permissionHook{now: func() time.Time { return time.Now().Add(2 * time.Hour) }, poll: 5 * time.Millisecond,
				openDialog: func(dir string, req dialog.Request) error { published++; return dialog.Open(dir, req) }}
			var output bytes.Buffer
			h.run(strings.NewReader(input), &output, make(chan struct{}))
			if published != 0 || decisionOf(t, output.String())["behavior"] != "deny" {
				t.Fatalf("expired reservation published %d dialogs, output = %q", published, output.String())
			}
			requireNoGateDialog(t, dir)
		})
	}
}

func TestGateDialogExpiresWithReservation(t *testing.T) {
	home, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
	var offset atomic.Int64
	h := permissionHook{now: func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }, poll: 5 * time.Millisecond, maxPoll: 10 * time.Millisecond}
	var output bytes.Buffer
	done := make(chan struct{})
	go func() {
		h.run(strings.NewReader(input), &output, make(chan struct{}))
		close(done)
	}()
	request := openRequest(t, dir)
	offset.Store(int64(61 * time.Minute))
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("permission hook outlived its reservation")
	}
	resolved, ok, err := dialog.ReadResolved(dir, request.ID)
	if err != nil || !ok || resolved.Outcome != dialog.OutcomeExpired || resolved.Label != "one-way approval expired" {
		t.Fatalf("expired dialog resolution = %+v, %t, %v", resolved, ok, err)
	}
	if output.Len() != 0 {
		t.Fatalf("expired reservation output = %q", output.String())
	}
	requests := pendingGateRequests(t, home)
	if len(requests) != 1 || requests[0].Status != actiongate.Denied {
		t.Fatalf("expired reservation = %+v", requests)
	}
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	late, _, err := dialog.ReadResolved(dir, request.ID)
	if err != nil || late.Outcome != dialog.OutcomeExpired {
		t.Fatalf("late answer changed the expired outcome: %+v, %v", late, err)
	}
}

func TestGateLateAllowAcrossExpiryUsesStoreDecision(t *testing.T) {
	home, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	expires := pendingGateRequests(t, home)[0].ExpiresAt
	var dialogID atomic.Value
	dialogID.Store("")
	h := permissionHook{poll: 5 * time.Millisecond, maxPoll: 10 * time.Millisecond}
	h.now = func() time.Time {
		if id := dialogID.Load().(string); id != "" {
			if _, ok, _ := dialog.ReadOwnerDecision(dir, id); ok {
				return expires.Add(time.Millisecond)
			}
			return expires.Add(-time.Millisecond)
		}
		return time.Now()
	}
	var output bytes.Buffer
	done := make(chan struct{})
	go func() {
		h.run(strings.NewReader(input), &output, make(chan struct{}))
		close(done)
	}()
	request := openRequest(t, dir)
	dialogID.Store(request.ID)
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("late allow did not settle")
	}
	resolved, ok, err := dialog.ReadResolved(dir, request.ID)
	if err != nil || !ok || resolved.Outcome != dialog.OutcomeExpired || decisionOf(t, output.String())["behavior"] != "deny" {
		t.Fatalf("late allow resolution = %+v, output = %q, %v", resolved, output.String(), err)
	}
}

func TestGateMirrorWinsFinalWriteCancelsApproval(t *testing.T) {
	home, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	h := permissionHook{now: time.Now, poll: 5 * time.Millisecond, resolveDialog: func(resolved dialog.Resolved) (bool, error) {
		if resolved.Outcome == dialog.OutcomeAllowed {
			if _, err := dialog.Resolve(dir, dialog.Resolved{ID: resolved.ID, Outcome: dialog.OutcomeExpired,
				Label: "binding ended", By: dialog.ByTimeout, At: time.Now().UTC()}); err != nil {
				return false, err
			}
		}
		return dialog.Resolve(dir, resolved)
	}}
	var output bytes.Buffer
	done := make(chan struct{})
	go func() {
		h.run(strings.NewReader(input), &output, make(chan struct{}))
		close(done)
	}()
	request := openRequest(t, dir)
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("mirror race left the hook running")
	}
	resolved, _, err := dialog.ReadResolved(dir, request.ID)
	requests := pendingGateRequests(t, home)
	if err != nil || resolved.Outcome != dialog.OutcomeExpired || decisionOf(t, output.String())["behavior"] != "deny" ||
		len(requests) != 1 || requests[0].Status != actiongate.Expired || requests[0].ActiveAttempt != "" {
		t.Fatalf("mirror race resolution = %+v, requests = %+v, output = %q, %v", resolved, requests, output.String(), err)
	}
}

func TestGateOutcomeFailureClosesDialogAndCancelsApproval(t *testing.T) {
	home, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	h := permissionHook{now: time.Now, poll: 5 * time.Millisecond}
	h.resolveDialog = func(resolved dialog.Resolved) (bool, error) {
		if resolved.Outcome == dialog.OutcomeAllowed {
			return false, fmt.Errorf("injected outcome write failure")
		}
		return dialog.Resolve(dir, resolved)
	}
	var output bytes.Buffer
	done := make(chan struct{})
	go func() {
		h.run(strings.NewReader(input), &output, make(chan struct{}))
		close(done)
	}()
	request := openRequest(t, dir)
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("outcome failure left the hook running")
	}
	resolved, ok, err := dialog.ReadResolved(dir, request.ID)
	requests := pendingGateRequests(t, home)
	if err != nil || !ok || resolved.Outcome != dialog.OutcomeExpired || decisionOf(t, output.String())["behavior"] != "deny" ||
		len(requests) != 1 || requests[0].Status != actiongate.Expired || requests[0].ActiveAttempt != "" {
		t.Fatalf("outcome failure resolution = %+v, requests = %+v, output = %q, %v", resolved, requests, output.String(), err)
	}
	requireNoGateDialog(t, dir)
}

func TestGateParallelHooksKeepPublishedReservation(t *testing.T) {
	home, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	finished := make(chan int, 2)
	outputs := [2]bytes.Buffer{}
	for i := range outputs {
		h := permissionHook{now: time.Now, poll: 5 * time.Millisecond}
		go func(i int) {
			<-start
			h.run(strings.NewReader(input), &outputs[i], make(chan struct{}))
			finished <- i
		}(i)
	}
	close(start)
	request := openRequest(t, dir)
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("neither parallel hook lost its duplicate bind")
	}
	records := pendingGateRequests(t, home)
	if len(records) != 1 || records[0].Status != actiongate.Pending {
		t.Fatalf("parallel bind damaged the reservation: %+v", records)
	}
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("parallel owner answer did not settle")
	}
	allowed, denied := 0, 0
	for i := range outputs {
		switch decisionOf(t, outputs[i].String())["behavior"] {
		case "allow":
			allowed++
		case "deny":
			denied++
		}
	}
	resolved, _, _ := dialog.ReadResolved(dir, request.ID)
	if allowed != 1 || denied != 1 || resolved.Outcome != dialog.OutcomeAllowed {
		t.Fatalf("parallel outputs allow=%d deny=%d resolution=%+v", allowed, denied, resolved)
	}
}

func TestGateConcurrentAnswersApplyOnlyWinner(t *testing.T) {
	// Only the hook writes decisions/<its own dialog ID>, so two private
	// decisions cannot race in a normal run. The reachable race is answers/;
	// dialog.RecordOwnerDecision has its own exclusive-create coverage.
	for i := 0; i < 10; i++ {
		cwd := t.TempDir()
		learningGit(t, cwd, "init", "--quiet")
		home, dir, _, input := approvalFixture(t, cwd, "gh pr merge 42")
		if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
			t.Fatal(err)
		}
		h := permissionHook{now: time.Now, poll: 5 * time.Millisecond}
		var output bytes.Buffer
		done := make(chan struct{})
		go func() {
			h.run(strings.NewReader(input), &output, make(chan struct{}))
			close(done)
		}()
		request := openRequest(t, dir)
		var wg sync.WaitGroup
		var won [2]bool
		var errs [2]error
		start := make(chan struct{})
		for option := 1; option <= 2; option++ {
			wg.Add(1)
			go func(option int) {
				defer wg.Done()
				<-start
				won[option-1], errs[option-1] = dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: option, By: dialog.ByBuzz})
			}(option)
		}
		close(start)
		wg.Wait()
		if errs[0] != nil || errs[1] != nil || won[0] == won[1] {
			t.Fatalf("answer race won = %v, errors = %v", won, errs)
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("answer race left the hook running")
		}
		files, err := filepath.Glob(filepath.Join(dir, "decisions", "*.json"))
		if err != nil || len(files) != 1 {
			t.Fatalf("decision files = %v, %v", files, err)
		}
		evidence, _, evidenceErr := dialog.ReadOwnerDecision(dir, request.ID)
		final, _, finalErr := dialog.ReadResolved(dir, request.ID)
		wantOutcome, wantStatus, wantDecision := dialog.OutcomeDenied, actiongate.Denied, "deny"
		if won[0] {
			wantOutcome, wantStatus, wantDecision = dialog.OutcomeAllowed, actiongate.Approved, "allow"
		}
		requests := pendingGateRequests(t, home)
		if evidenceErr != nil || finalErr != nil || evidence.Outcome != wantOutcome || final.Outcome != wantOutcome ||
			len(requests) != 1 || requests[0].Status != wantStatus || decisionOf(t, output.String())["behavior"] != wantDecision {
			t.Fatalf("winner allow=%t: evidence=%+v final=%+v requests=%+v output=%q", won[0], evidence, final, requests, output.String())
		}
	}
}

func TestGateSecondHookLeavesFirstReservationPending(t *testing.T) {
	home, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	first := permissionHook{now: time.Now, poll: 5 * time.Millisecond}
	var firstOutput bytes.Buffer
	done := make(chan struct{})
	go func() {
		first.run(strings.NewReader(input), &firstOutput, make(chan struct{}))
		close(done)
	}()
	request := openRequest(t, dir)
	publishedBySecond := 0
	second := permissionHook{now: time.Now, poll: 5 * time.Millisecond, openDialog: func(dir string, req dialog.Request) error {
		publishedBySecond++
		return dialog.Open(dir, req)
	}}
	var secondOutput bytes.Buffer
	second.run(strings.NewReader(input), &secondOutput, make(chan struct{}))
	if publishedBySecond != 0 || decisionOf(t, secondOutput.String())["behavior"] != "deny" {
		t.Fatalf("second hook published %d dialogs, output = %q", publishedBySecond, secondOutput.String())
	}
	records := pendingGateRequests(t, home)
	phase, _, _, _, err := dialog.Lookup(dir, request.ID)
	if err != nil || phase != dialog.PhaseOpen || len(records) != 1 || records[0].Status != actiongate.Pending {
		t.Fatalf("second hook damaged first reservation: phase = %s, records = %+v, %v", phase, records, err)
	}
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("first hook did not accept its answer")
	}
	if decisionOf(t, firstOutput.String())["behavior"] != "allow" {
		t.Fatalf("first hook output = %q", firstOutput.String())
	}
}

func TestGateNoPromptPermissionModeDeniesWithoutDialog(t *testing.T) {
	home, dir := externalGateFixture(t)
	cwd := t.TempDir()
	payload := gatePayloadWithPermissionMode(cwd, "gh pr merge 42", "plan")
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(payload), &output); code != 0 {
		t.Fatalf("pre-tool exit = %d", code)
	}
	_, decision, reason := gateResponse(t, output.String())
	if decision != "deny" || !strings.Contains(reason, "owner prompt is not certain") {
		t.Fatalf("no-prompt mode returned %q with reason %q", decision, reason)
	}
	requests := pendingGateRequests(t, home)
	if len(requests) != 1 || requests[0].Status != actiongate.Denied || requests[0].DialogID != "" || requests[0].PermissionMode != "plan" {
		t.Fatalf("no-prompt request did not close without a dialog: %+v", requests)
	}
	if open, err := dialog.Requests(dir); err != nil || len(open) != 0 {
		t.Fatalf("no-prompt mode left a dangling dialog: %+v, %v", open, err)
	}
	failure := strings.Replace(payload, `"hook_event_name":"PreToolUse"`, `"hook_event_name":"PostToolUseFailure"`, 1)
	output.Reset()
	if code := RunGateHook(home, strings.NewReader(failure), &output); code != 0 || output.Len() != 0 {
		t.Fatalf("failure exit = %d, output = %q", code, output.String())
	}
	for _, request := range pendingGateRequests(t, home) {
		if request.Status == actiongate.Approved {
			t.Fatalf("bypass mode inferred approval from a started tool: %+v", request)
		}
	}
	for _, retry := range []string{payload, strings.Replace(payload, "toolu_fixture", "toolu_next", 1)} {
		output.Reset()
		if code := RunGateHook(home, strings.NewReader(retry), &output); code != 0 {
			t.Fatalf("retry exit = %d", code)
		}
		if _, decision, _ := gateResponse(t, output.String()); decision != "deny" {
			t.Fatalf("no-prompt denial was reused: %q", output.String())
		}
	}
}

func TestGateBypassPermissionModeRequestsExternalApproval(t *testing.T) {
	home, dir := externalGateFixture(t)
	root := amqhome.Under(home)
	agent, err := machinecred.Mint(root)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := bodykey.SignAuthTag(nostr.SecretKey{9}, agent, bodykey.MachineConditions(time.Now().Add(2*time.Hour).Unix()))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := machinecred.EncodeGrant(agent, "wss://relay.example", *grant)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := machinecred.Enroll(root, raw); err != nil {
		t.Fatal(err)
	}
	repo, other := claimRepo(t)
	command := "git push origin HEAD:refs/heads/claimed"
	payload := gatePayloadWithPermissionMode(repo, command, "bypassPermissions")
	var output bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(payload), &output); code != 0 {
		t.Fatalf("pre-tool exit = %d", code)
	}
	_, decision, reason := gateResponse(t, output.String())
	if decision != "deny" || !strings.Contains(reason, "after owner approval") {
		t.Fatalf("bypass mode returned %q with reason %q", decision, reason)
	}
	requests := pendingGateRequests(t, home)
	if len(requests) != 1 || requests[0].Status != actiongate.Pending || requests[0].RequestedChannel != "external" ||
		requests[0].DialogID == "" || requests[0].PermissionMode != "bypassPermissions" {
		t.Fatalf("bypass request did not open external approval: %+v", requests)
	}
	open, err := dialog.Requests(dir)
	if err != nil || len(open) != 1 || open[0].PID != 0 || !strings.Contains(open[0].Text, other) {
		t.Fatalf("external approval dialog = %+v, %v", open, err)
	}
	toolInput, _ := json.Marshal(map[string]string{"command": command})
	verify := externalApprovalVerifier(home, permissionInput{ToolName: "Bash", Cwd: repo, ToolInput: toolInput}, fmt.Sprintf("%q checked out at %q", "claimed", other))
	event := nostr.Event{Kind: 9, Content: open[0].Text, CreatedAt: nostr.Timestamp(time.Now().Unix())}
	if err := event.Sign(nostr.SecretKey{9}); err != nil {
		t.Fatal(err)
	}
	rawEvt, err := event.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	parsedEvt, err := buzzevent.Parse(rawEvt)
	if err != nil {
		t.Fatal(err)
	}
	if err := verify(requests[0], open[0], parsedEvt, time.Now(), time.Now()); err != nil {
		t.Fatalf("signed published action did not verify: %v", err)
	}
	failure := strings.Replace(payload, `"hook_event_name":"PreToolUse"`, `"hook_event_name":"PostToolUseFailure"`, 1)
	output.Reset()
	if code := RunGateHook(home, strings.NewReader(failure), &output); code != 0 || output.Len() != 0 {
		t.Fatalf("failure exit = %d, output = %q", code, output.String())
	}
	for _, request := range pendingGateRequests(t, home) {
		if request.Status == actiongate.Approved {
			t.Fatalf("bypass mode inferred approval from a started tool: %+v", request)
		}
	}
	for _, retry := range []string{payload, strings.Replace(payload, "toolu_fixture", "toolu_next", 1)} {
		output.Reset()
		if code := RunGateHook(home, strings.NewReader(retry), &output); code != 0 {
			t.Fatalf("retry exit = %d", code)
		}
		if _, decision, _ := gateResponse(t, output.String()); decision != "deny" {
			t.Fatalf("no-prompt denial was reused: %q", output.String())
		}
	}
}

func TestGateMissingOrUnknownPermissionModeFailsClosed(t *testing.T) {
	for _, test := range []struct {
		name    string
		payload func(string, string) string
	}{
		{name: "missing", payload: gatePayloadWithoutPermissionMode},
		{name: "unknown", payload: func(cwd, command string) string { return gatePayloadWithPermissionMode(cwd, command, "future-mode") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			home, cwd := t.TempDir(), t.TempDir()
			enableGateForTest(t, home)
			payload := test.payload(cwd, "gh pr merge 42")
			var output bytes.Buffer
			if code := RunGateHook(home, strings.NewReader(payload), &output); code != 0 {
				t.Fatalf("pre-tool exit = %d", code)
			}
			if _, decision, _ := gateResponse(t, output.String()); decision != "deny" {
				t.Fatalf("%s mode returned %q: %q", test.name, decision, output.String())
			}
			failure := strings.Replace(payload, `"hook_event_name":"PreToolUse"`, `"hook_event_name":"PostToolUseFailure"`, 1)
			output.Reset()
			if code := RunGateHook(home, strings.NewReader(failure), &output); code != 0 || output.Len() != 0 {
				t.Fatalf("failure exit = %d, output = %q", code, output.String())
			}
			for _, request := range pendingGateRequests(t, home) {
				if request.Status == actiongate.Approved {
					t.Fatalf("%s mode inferred approval from a started tool: %+v", test.name, request)
				}
			}
		})
	}
}

func requireNoGateDialog(t *testing.T, dir string) {
	t.Helper()
	requests, err := dialog.Requests(dir)
	if err != nil || len(requests) != 0 {
		t.Fatalf("open gate dialogs = %+v, %v", requests, err)
	}
}

func TestGatePermissionAcceptsOnlyExactAllowOnceEvidence(t *testing.T) {
	home, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	wait := runHook(t, input)
	request := openRequest(t, dir)
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	decision := decisionOf(t, wait())
	if decision["behavior"] != "allow" || decision["updatedPermissions"] != nil {
		t.Fatalf("owner decision = %v", decision)
	}
	records := pendingGateRequests(t, home)
	if len(records) != 1 || records[0].Status != actiongate.Approved || records[0].EvidenceChannel != "buzz" ||
		records[0].ActiveAttempt == "" || records[0].DialogID != request.ID {
		t.Fatalf("approved request = %+v", records)
	}
}

func TestGatePermissionDeniesCallWithoutAReservation(t *testing.T) {
	home, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	input = strings.Replace(input, "gh pr merge 42", "gh pr merge 43", 1)
	wait := runHook(t, input)
	if decision := decisionOf(t, wait()); decision["behavior"] != "deny" {
		t.Fatalf("unreserved call decision = %v", decision)
	}
	requireNoGateDialog(t, dir)
	requests := pendingGateRequests(t, home)
	if len(requests) != 1 || requests[0].Status != actiongate.Pending || requests[0].DialogID != "" {
		t.Fatalf("unreserved call consumed another reservation: %+v", requests)
	}
}

func TestGateLongDialogKeepsReleasedRequestShape(t *testing.T) {
	command := "gh pr merge 42 --body " + strings.Repeat("x", 4000)
	home, dir, _, input := approvalFixture(t, t.TempDir(), command)
	wait := runHook(t, input)
	req := openRequest(t, dir)
	if req.Truncated || req.QuestionCount != 0 {
		t.Fatalf("gated request carries board-only fields: truncated=%t question_count=%d", req.Truncated, req.QuestionCount)
	}
	if dialog.ClassifyBoardRequest(req) != dialog.BoardAnswerTerminal {
		t.Fatal("gated request is ordinary-board answerable")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "requests", req.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`"truncated"`)) || bytes.Contains(raw, []byte(`"question_count"`)) {
		t.Fatalf("gated request contains unknown released-reader keys: %s", raw)
	}
	requests := pendingGateRequests(t, home)
	digest := sha256.Sum256(raw)
	if len(requests) != 1 || requests[0].DialogDigest != hex.EncodeToString(digest[:]) {
		t.Fatalf("released-reader digest mismatch: requests=%+v stored_sha256=%x", requests, digest)
	}
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: req.ID, Option: len(req.Options), By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	if decision := decisionOf(t, wait()); decision["behavior"] != "deny" {
		t.Fatalf("long gated denial = %v", decision)
	}
}

func TestGateTranscriptFailureDoesNotReleaseApproval(t *testing.T) {
	cwd := t.TempDir()
	home, dir, _, _ := approvalFixture(t, cwd, "gh pr merge 42")
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	scope, err := openGateScope(home, "fixture-session")
	if err != nil {
		t.Fatal(err)
	}
	defer scope.Close()
	input := []byte(testMergeInput())
	identity := actiongate.ToolIdentity{Actor: scope.actor, Session: "fixture-session", Harness: harnessClaude,
		ToolName: "Bash", ToolCallID: "toolu_fixture", Input: input}
	text, complete := dialogText("Bash", cwd, input)
	options, _ := dialogOptions(permissionInput{ToolName: "Bash", ToolInput: input})
	now := time.Now().UTC()
	pending, found, err := scope.Store().PendingTool(identity, now)
	if err != nil || !found {
		t.Fatalf("pending approval = %+v, %t, %v", pending, found, err)
	}
	request := dialog.Request{ID: dialog.NewID(), Harness: harnessClaude, Session: "fixture-session", Tool: "Bash",
		Text: text, Complete: complete, Options: options, OpenedAt: now, PID: os.Getpid(), ApprovalRequest: pending.ID, ToolCallID: identity.ToolCallID}
	if err := dialog.Open(dir, request); err != nil {
		t.Fatal(err)
	}
	bound, err := scope.Store().BindTool(identity, "gate-native", request, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	if _, err := dialog.Resolve(dir, dialog.Resolved{ID: request.ID, Outcome: dialog.OutcomeAllowed,
		Label: request.Options[0].Label, By: dialog.ByBuzz, At: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	if auth, err := scope.Store().ResolveOwner(bound.ID, identity.ToolCallID, now.Add(time.Second)); err != nil || auth.Decision != "allow" {
		t.Fatalf("owner proof = %+v, %v", auth, err)
	}
	g := gateApproval{scope: scope, identity: identity}
	g.nativeResult(false, now.Add(2*time.Second))
	requests := pendingGateRequests(t, home)
	if len(requests) != 1 || requests[0].Status != actiongate.Approved || requests[0].ActiveAttempt == "" {
		t.Fatalf("transcript error released an unresolved approval: %+v", requests)
	}
	retry := strings.Replace(gatePayload(cwd, "gh pr merge 42"), "toolu_fixture", "toolu_retry", 1)
	var next bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(retry), &next); code != 0 {
		t.Fatal(code)
	}
	_, decision, _ := gateResponse(t, next.String())
	if decision != "deny" {
		t.Fatalf("transcript error created retry approval: %q", next.String())
	}
}

func TestGatePermissionDeniesAmbiguousPendingCalls(t *testing.T) {
	home, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
	other := strings.Replace(gatePayload(t.TempDir(), "gh pr merge 42"), "toolu_fixture", "toolu_other", 1)
	if code := RunGateHook(home, strings.NewReader(other), &bytes.Buffer{}); code != 0 {
		t.Fatalf("second pre-tool exit = %d", code)
	}
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	wait := runHook(t, input)
	if decision := decisionOf(t, wait()); decision["behavior"] != "deny" {
		t.Fatalf("ambiguous call decision = %v", decision)
	}
	requireNoGateDialog(t, dir)
	requests := pendingGateRequests(t, home)
	if len(requests) != 2 || requests[0].DialogID != "" || requests[1].DialogID != "" {
		t.Fatalf("ambiguous call bound an approval: %+v", requests)
	}
}

func TestGatePermissionRefusesAmbiguousStateWithUnreadablePolicy(t *testing.T) {
	for _, corruptState := range []bool{false, true} {
		t.Run(map[bool]string{false: "ambiguous reservations", true: "corrupt state"}[corruptState], func(t *testing.T) {
			home, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
			if corruptState {
				if err := os.WriteFile(filepath.Join(home, ".amq", "extensions", "actiongate", "state.json"), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				other := strings.Replace(gatePayload(t.TempDir(), "gh pr merge 42"), "toolu_fixture", "toolu_other", 1)
				if code := RunGateHook(home, strings.NewReader(other), &bytes.Buffer{}); code != 0 {
					t.Fatalf("second pre-tool exit = %d", code)
				}
			}
			if err := os.WriteFile(filepath.Join(home, ".amq", "one-way-actions.json"), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
				t.Fatal(err)
			}
			wait := runHook(t, input)
			if decision := decisionOf(t, wait()); decision["behavior"] != "deny" {
				t.Fatalf("uncertain reservation state gave %v", decision)
			}
			requireNoGateDialog(t, dir)
		})
	}
}

func TestGatePermissionRefusesUnreadablePolicyBeforeOwnerChoice(t *testing.T) {
	// Observed in a race run: a policy rewrite can make the receiver read
	// partial JSON. The pending gated call must not become an ordinary allow.
	home, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
	if err := os.WriteFile(filepath.Join(home, ".amq", "one-way-actions.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	wait := runHook(t, input)
	if decision := decisionOf(t, wait()); decision["behavior"] != "deny" {
		t.Fatalf("unreadable policy decision = %v", decision)
	}
	requireNoGateDialog(t, dir)
	records := pendingGateRequests(t, home)
	if len(records) != 1 || records[0].Status != actiongate.Denied || records[0].EvidenceChannel != "" {
		t.Fatalf("unreadable policy record = %+v", records)
	}
}

func TestGatePermissionRefusesUnreadableQueuePolicyBeforeOwnerChoice(t *testing.T) {
	repo, home := setupSharedCheckoutApproval(t)
	dir, err := dialog.DirFor("gate-native")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, input := approvalFixtureAtHome(t, home, dir, repo, "git restore .")
	if err := os.WriteFile(filepath.Join(os.Getenv("AM_ROOT"), "meta", "config.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	wait := runHook(t, input)
	if decision := decisionOf(t, wait()); decision["behavior"] != "deny" {
		t.Fatalf("unreadable queue policy decision = %v", decision)
	}
	requireNoGateDialog(t, dir)
}

func TestGatePermissionRefusesPolicyReadFailureWhileOwnerWaits(t *testing.T) {
	home, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	wait := runHook(t, input)
	request := openRequest(t, dir)
	var bound actiongate.Request
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		requests := pendingGateRequests(t, home)
		if len(requests) == 1 && requests[0].DialogID != "" {
			bound = requests[0]
			break
		}
	}
	if bound.ID == "" {
		t.Fatal("permission request was not bound before the policy edit")
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "one-way-actions.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	if decision := decisionOf(t, wait()); decision["behavior"] != "deny" {
		t.Fatalf("unreadable policy during wait = %v", decision)
	}
	records := pendingGateRequests(t, home)
	if len(records) != 1 || records[0].Status != actiongate.Denied || records[0].EvidenceChannel != "" {
		t.Fatalf("unreadable policy during wait record = %+v", records)
	}
}

func TestGatePermissionRefusesPolicyChangedWhileOwnerWaits(t *testing.T) {
	home, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	wait := runHook(t, input)
	request := openRequest(t, dir)
	changed := []byte(`{"enabled":true,"owned_push_urls":["https://example.invalid/owner/repo.git"]}`)
	if err := os.WriteFile(filepath.Join(home, ".amq", "one-way-actions.json"), changed, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	if decision := decisionOf(t, wait()); decision["behavior"] != "deny" {
		t.Fatalf("changed-policy decision = %v", decision)
	}
	records := pendingGateRequests(t, home)
	if len(records) != 1 || records[0].Status != actiongate.Denied || records[0].EvidenceChannel != "" {
		t.Fatalf("changed-policy record = %+v", records)
	}
}

func TestGatePermissionCannotApplySessionGrant(t *testing.T) {
	home, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(input), &fields); err != nil {
		t.Fatal(err)
	}
	fields["permission_suggestions"] = []any{map[string]any{
		"type": "setMode", "mode": "acceptEdits", "destination": "session",
	}}
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	wait := runHook(t, string(encoded))
	request := openRequest(t, dir)
	if len(request.Options) != 3 || request.Options[1].Scope != dialog.ScopeSession {
		t.Fatalf("session choice is not in the fixture: %+v", request.Options)
	}
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: request.ID, Option: 2, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	decision := decisionOf(t, wait())
	if decision["behavior"] != "deny" || decision["updatedPermissions"] != nil {
		t.Fatalf("session-scoped decision = %v", decision)
	}
	records := pendingGateRequests(t, home)
	if len(records) != 1 || records[0].Status != actiongate.Denied || records[0].EvidenceChannel != "" {
		t.Fatalf("session-scoped record = %+v", records)
	}
}

func TestToolWatchSeesExactResultAlreadyInTranscript(t *testing.T) {
	transcript := filepath.Join(t.TempDir(), "session.jsonl")
	lines := `{"type":"assistant","message":{"id":"fixture-message","content":[{"type":"tool_use","id":"toolu_fixture","name":"Bash","input":` + string(testMergeInput()) + `}]}}` + "\n" +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_fixture","content":"done"}]}}` + "\n"
	if err := os.WriteFile(transcript, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	locate := func() (string, error) { return transcript, nil }
	watch := newToolWatch(locate, false, "Bash", testMergeInput(), "toolu_fixture")
	if !watch.completed || !watch.answered() {
		t.Fatalf("initial result was lost: %+v", watch)
	}
	other := newToolWatch(locate, false, "Bash", testMergeInput(), "toolu_other")
	if other.completed || other.answered() {
		t.Fatalf("different tool call completed this watch: %+v", other)
	}
}

func TestGateNativeResultSpendsOnlyOnce(t *testing.T) {
	cwd := t.TempDir()
	home, dir, transcript, input := approvalFixture(t, cwd, "gh pr merge 42")
	wait := runHook(t, input)
	_ = openRequest(t, dir)
	lines := `{"type":"assistant","message":{"id":"fixture-message","content":[{"type":"tool_use","id":"toolu_fixture","name":"Bash","input":` + string(testMergeInput()) + `}]}}` + "\n" +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_fixture","content":"done"}]}}` + "\n"
	if err := os.WriteFile(transcript, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	if output := wait(); output != "" {
		t.Fatalf("terminal decision output = %q", output)
	}
	requests := pendingGateRequests(t, home)
	if len(requests) != 1 || requests[0].Status != actiongate.Spent || requests[0].EvidenceChannel != "terminal" {
		t.Fatalf("native result = %+v", requests)
	}
	var output bytes.Buffer
	retry := strings.Replace(gatePayload(cwd, "gh pr merge 42"), "toolu_fixture", "toolu_retry", 1)
	if code := RunGateHook(home, strings.NewReader(retry), &output); code != 0 {
		t.Fatal(code)
	}
	_, decision, _ := gateResponse(t, output.String())
	if decision != "ask" {
		t.Fatalf("same-step retry decision = %q", decision)
	}
}
