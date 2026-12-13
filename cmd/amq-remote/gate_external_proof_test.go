package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzevent"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/remote/machinecred"
)

const externalTestMergeCommand = "gh pr merge 42 --match-head-commit 0123456789abcdef0123456789abcdef01234567"

type externalGateProofFixture struct {
	home, cwd, dir, agent string
	queueRoot             string
	owner                 nostr.SecretKey
	credential            machinecred.Credential
}

func newExternalGateProofFixture(t *testing.T) *externalGateProofFixture {
	t.Helper()
	home, cwd := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AM_ROOT", "")
	t.Setenv("AM_ME", "")
	for _, name := range []string{"AM_BASE_ROOT", "AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(binding.EnvPath, "")
	if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "one-way-actions.json"), []byte("{\"enabled\":true}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := binding.WriteNamed(binding.Binding{Name: "gate-external-e2e", Carrier: binding.CarrierNative, Harness: "claude",
		Root: t.TempDir(), Target: "fixture-target", NativeSession: "gate-external-session", BoundAt: "2026-12-10T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	dir, err := dialog.DirFor("gate-external-e2e")
	if err != nil {
		t.Fatal(err)
	}
	f := &externalGateProofFixture{home: home, cwd: cwd, dir: dir, owner: nostr.SecretKey{7}}
	root := amqhome.Under(home)
	f.agent, err = machinecred.Mint(root)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := bodykey.SignAuthTag(f.owner, f.agent, bodykey.MachineConditions(time.Now().Add(2*time.Hour).Unix()))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := machinecred.EncodeGrant(f.agent, "wss://relay.example", *grant)
	if err != nil {
		t.Fatal(err)
	}
	f.credential, err = machinecred.Enroll(root, raw)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *externalGateProofFixture) call(t *testing.T, callID, command, event string) (string, string) {
	t.Helper()
	if command == "gh pr merge 42" {
		command = externalTestMergeCommand
	}
	raw, err := json.Marshal(map[string]any{
		"hook_event_name": event, "session_id": "gate-external-session", "permission_mode": "bypassPermissions", "cwd": f.cwd,
		"tool_use_id": callID, "tool_name": "Bash", "tool_input": map[string]any{"command": command},
	})
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	if code := claudeSubcommand([]string{"gate-hook"}, strings.NewReader(string(raw)), &stdout); code != 0 {
		t.Fatalf("%s exit = %d", event, code)
	}
	if event != "PreToolUse" {
		return "", ""
	}
	var response struct {
		HookSpecificOutput struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		t.Fatalf("pre-tool output = %q: %v", stdout.String(), err)
	}
	return response.HookSpecificOutput.Decision, response.HookSpecificOutput.Reason
}

func (f *externalGateProofFixture) start(t *testing.T) (actiongate.Request, dialog.Request) {
	t.Helper()
	if decision, reason := f.call(t, "toolu_external_1", "gh pr merge 42", "PreToolUse"); decision != "deny" {
		t.Fatalf("first decision = %q, reason %q", decision, reason)
	}
	requests := f.requests(t)
	if len(requests) != 1 {
		t.Fatalf("requests = %+v", requests)
	}
	dialogs, err := dialog.Requests(f.dir)
	if err != nil || len(dialogs) != 1 {
		t.Fatalf("dialogs = %+v, %v", dialogs, err)
	}
	return requests[0], dialogs[0]
}

func (f *externalGateProofFixture) signedAnswer(t *testing.T, req actiongate.Request, opened dialog.Request, signer nostr.SecretKey, content string, created, received time.Time) dialog.Answer {
	t.Helper()
	post := strings.Repeat("ab", 32)
	evt := nostr.Event{Kind: buzzevent.KindChannelMessage, Content: content,
		Tags: nostr.Tags{{"h", "fixture-channel"}, {"e", post, "", "reply"}}, CreatedAt: nostr.Timestamp(created.Unix())}
	if err := evt.Sign(signer); err != nil {
		t.Fatal(err)
	}
	raw, err := evt.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	return dialog.Answer{ID: opened.ID, Option: 1, By: dialog.ByBuzz, At: received.UTC(), Event: evt.ID.Hex(),
		SignedEvent: raw, ReceivedAt: received.UTC(), Agent: f.agent, Channel: "fixture-channel", PostEvent: post}
}

func (f *externalGateProofFixture) answer(t *testing.T, answer dialog.Answer) {
	t.Helper()
	if won, err := dialog.WriteAnswer(f.dir, answer); err != nil || !won {
		t.Fatalf("write answer = %t, %v", won, err)
	}
}

func (f *externalGateProofFixture) requests(t *testing.T) []actiongate.Request {
	t.Helper()
	if f.queueRoot == "" {
		return gateRequests(t, f.home)
	}
	identity, err := fsq.SnapshotDeliveryRoot(f.queueRoot)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(f.queueRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	membership, err := actiongate.QueueRootScope(f.queueRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	requests, err := actiongate.NewStore(root, membership).List(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return requests
}

func requireExternalPending(t *testing.T, f *externalGateProofFixture) {
	t.Helper()
	requests := f.requests(t)
	if len(requests) != 1 || requests[0].Status != actiongate.Pending || requests[0].ActiveAttempt != "" || requests[0].EvidenceChannel != "" {
		t.Fatalf("refused request changed approval state: %+v", requests)
	}
}

func TestClaudeGateExternalUnansweredRetryKeepsOneDialog(t *testing.T) {
	f := newExternalGateProofFixture(t)
	request, opened := f.start(t)
	if decision, reason := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "deny" || !strings.Contains(reason, "after owner approval") {
		t.Fatalf("unanswered retry = %q, %q", decision, reason)
	}
	requests := gateRequests(t, f.home)
	if len(requests) != 1 || requests[0].ID != request.ID || requests[0].Status != actiongate.Pending {
		t.Fatalf("unanswered requests = %+v", requests)
	}
	dialogs, err := dialog.Requests(f.dir)
	if err != nil || len(dialogs) != 1 || dialogs[0].ID != opened.ID {
		t.Fatalf("unanswered dialogs = %+v, %v", dialogs, err)
	}
}

func TestClaudeGateExternalMailboxRetryWaitsForNotice(t *testing.T) {
	f := newExternalGateProofFixture(t)
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, "worker"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"one_way_actions":{"enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_ME", "worker")
	if err := binding.WriteNamed(binding.Binding{Name: "gate-external-e2e", Carrier: binding.CarrierMailbox, Harness: "claude",
		Root: root, Handle: "worker", HarnessSession: "gate-external-session"}); err != nil {
		t.Fatal(err)
	}
	if decision, reason := f.call(t, "toolu_external_1", "gh pr merge 42", "PreToolUse"); decision != "deny" {
		t.Fatalf("mailbox first call = %q, %q", decision, reason)
	}
	dialogs, err := dialog.Requests(f.dir)
	if err != nil || len(dialogs) != 1 {
		t.Fatalf("mailbox initial dialogs = %+v, %v", dialogs, err)
	}
	opened := dialogs[0]
	if decision, reason := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "deny" || !strings.Contains(reason, "wait for the approval notice") {
		t.Fatalf("mailbox retry = %q, %q", decision, reason)
	}
	dialogs, err = dialog.Requests(f.dir)
	if err != nil || len(dialogs) != 1 || dialogs[0].ID != opened.ID {
		t.Fatalf("mailbox dialogs = %+v, %v", dialogs, err)
	}
}

func TestClaudeGateSignedExternalApprovalAllowsExactlyOneRetry(t *testing.T) {
	f := newExternalGateProofFixture(t)
	request, opened := f.start(t)
	now := time.Now()
	f.answer(t, f.signedAnswer(t, request, opened, f.owner, dialog.ExternalCommand(opened), now, now))
	if decision, reason := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "allow" {
		t.Fatalf("signed retry = %q, reason %q", decision, reason)
	}
	approved := gateRequests(t, f.home)
	if len(approved) != 1 || approved[0].Status != actiongate.Approved || approved[0].ActiveAttempt == "" ||
		approved[0].ToolCallID != "toolu_external_1" || approved[0].EvidenceChannel != "buzz" {
		t.Fatalf("approved retry = %+v", approved)
	}
	if out, _ := f.call(t, "toolu_external_2", "gh pr merge 42", "PostToolUse"); out != "" {
		t.Fatalf("post-tool output = %q", out)
	}
	spent := gateRequests(t, f.home)
	if len(spent) != 1 || spent[0].Status != actiongate.Spent || spent[0].ActiveAttempt != "" {
		t.Fatalf("spent request = %+v", spent)
	}
	if decision, _ := f.call(t, "toolu_external_3", "gh pr merge 42", "PreToolUse"); decision != "deny" {
		t.Fatalf("post-spend decision = %q", decision)
	}
	if requests := gateRequests(t, f.home); len(requests) != 2 {
		t.Fatalf("post-spend requests = %+v", requests)
	}
}

func TestClaudeGateExternalApprovalBindingChangeDoesNotConsumeApproval(t *testing.T) {
	for _, test := range []struct {
		name    string
		mailbox bool
	}{{name: "native"}, {name: "mailbox", mailbox: true}} {
		t.Run(test.name, func(t *testing.T) {
			f := newExternalGateProofFixture(t)
			if test.mailbox {
				root := t.TempDir()
				f.queueRoot = root
				if err := fsq.EnsureAgentDirs(root, "worker"); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"one_way_actions":{"enabled":true}}`), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("AM_ROOT", root)
				t.Setenv("AM_ME", "worker")
				if err := binding.WriteNamed(binding.Binding{Name: "gate-external-e2e", Carrier: binding.CarrierMailbox, Harness: "claude",
					Root: root, Handle: "worker", HarnessSession: "gate-external-session"}); err != nil {
					t.Fatal(err)
				}
			}
			request, opened := f.start(t)
			f.answer(t, f.signedAnswer(t, request, opened, f.owner, dialog.ExternalCommand(opened), time.Now(), time.Now()))
			bound, err := binding.ReadNamed("gate-external-e2e")
			if err != nil {
				t.Fatal(err)
			}
			bound.Harness = "codex"
			if err := binding.WriteNamed(bound); err != nil {
				t.Fatal(err)
			}
			if decision, reason := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "deny" || !strings.Contains(reason, "binding") {
				t.Fatalf("changed binding retry = %q, reason %q", decision, reason)
			}
			requireExternalPending(t, f)
			refusals, err := dialog.ExternalRefusals(f.dir, request.ID)
			if err != nil || len(refusals) != 1 || !strings.Contains(refusals[0].Reason, "binding") {
				t.Fatalf("changed binding refusals = %+v, %v", refusals, err)
			}
		})
	}
}

func TestClaudeGateExternalApprovalRefusesInvalidEvidence(t *testing.T) {
	tests := []struct {
		name    string
		retryID string
		answer  func(*testing.T, *externalGateProofFixture, actiongate.Request, dialog.Request) dialog.Answer
	}{
		{name: "forged local answer and owner file", answer: func(t *testing.T, f *externalGateProofFixture, _ actiongate.Request, opened dialog.Request) dialog.Answer {
			if err := dialog.WriteOwner(f.dir, dialog.Owner{PubKey: "agent-claimed-owner", Channel: "buzz", Target: "fixture"}); err != nil {
				t.Fatal(err)
			}
			return dialog.Answer{ID: opened.ID, Option: 1, By: dialog.ByBuzz, At: time.Now()}
		}},
		{name: "body key signed event", answer: func(t *testing.T, f *externalGateProofFixture, request actiongate.Request, opened dialog.Request) dialog.Answer {
			return f.signedAnswer(t, request, opened, f.credential.Key.Secret(), dialog.ExternalCommand(opened), time.Now(), time.Now())
		}},
		{name: "board approve", answer: func(_ *testing.T, _ *externalGateProofFixture, _ actiongate.Request, opened dialog.Request) dialog.Answer {
			return dialog.Answer{ID: opened.ID, Option: 1, By: dialog.ByBoard, At: time.Now()}
		}},
		{name: "original tool call", retryID: "toolu_external_1", answer: func(t *testing.T, f *externalGateProofFixture, request actiongate.Request, opened dialog.Request) dialog.Answer {
			return f.signedAnswer(t, request, opened, f.owner, dialog.ExternalCommand(opened), time.Now(), time.Now())
		}},
		{name: "wrong signed request", answer: func(t *testing.T, f *externalGateProofFixture, request actiongate.Request, opened dialog.Request) dialog.Answer {
			return f.signedAnswer(t, request, opened, f.owner, "allow g-00000000000000000000000000000000 "+opened.ID+" once", time.Now(), time.Now())
		}},
		{name: "backdated event", answer: func(t *testing.T, f *externalGateProofFixture, request actiongate.Request, opened dialog.Request) dialog.Answer {
			return f.signedAnswer(t, request, opened, f.owner, dialog.ExternalCommand(opened), time.Now().Add(-2*time.Hour), time.Now())
		}},
		{name: "receive after expiry", answer: func(t *testing.T, f *externalGateProofFixture, request actiongate.Request, opened dialog.Request) dialog.Answer {
			return f.signedAnswer(t, request, opened, f.owner, dialog.ExternalCommand(opened), time.Now(), opened.ExpiresAt.Add(time.Second))
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newExternalGateProofFixture(t)
			request, opened := f.start(t)
			f.answer(t, test.answer(t, f, request, opened))
			retryID := test.retryID
			if retryID == "" {
				retryID = "toolu_external_2"
			}
			if decision, reason := f.call(t, retryID, "gh pr merge 42", "PreToolUse"); decision != "deny" {
				t.Fatalf("invalid evidence decision = %q, reason %q", decision, reason)
			}
			requireExternalPending(t, f)
		})
	}
}

func TestClaudeGateExternalApprovalRefusesExpiredPairing(t *testing.T) {
	f := newExternalGateProofFixture(t)
	request, opened := f.start(t)
	grant, err := bodykey.SignAuthTag(f.owner, f.agent, bodykey.MachineConditions(time.Now().Add(-time.Hour).Unix()))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := machinecred.EncodeGrant(f.agent, "wss://relay.example", *grant)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := machinecred.Enroll(amqhome.Under(f.home), raw); err != nil {
		t.Fatal(err)
	}
	f.answer(t, f.signedAnswer(t, request, opened, f.owner, dialog.ExternalCommand(opened), time.Now(), time.Now()))
	if decision, reason := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "deny" {
		t.Fatalf("expired pairing decision = %q, reason %q", decision, reason)
	}
	requireExternalPending(t, f)
}

func TestClaudeGateExternalApprovalChangedInputKeepsOriginalApprovalPending(t *testing.T) {
	f := newExternalGateProofFixture(t)
	request, opened := f.start(t)
	f.answer(t, f.signedAnswer(t, request, opened, f.owner, dialog.ExternalCommand(opened), time.Now(), time.Now()))
	if decision, reason := f.call(t, "toolu_external_2", "gh pr merge 43 --match-head-commit 0123456789abcdef0123456789abcdef01234567", "PreToolUse"); decision != "deny" || !strings.Contains(reason, request.ID) {
		t.Fatalf("changed input = %q, reason %q", decision, reason)
	}
	requireExternalPending(t, f)
	refusals, err := dialog.ExternalRefusals(f.dir, request.ID)
	if err != nil || len(refusals) != 1 || refusals[0].Attempt == "" || !strings.Contains(refusals[0].Reason, "another external approval is pending") {
		t.Fatalf("changed input refusal = %+v, %v", refusals, err)
	}
	if dialogs, err := dialog.Requests(f.dir); err != nil || len(dialogs) != 1 {
		t.Fatalf("changed input opened another dialog: %+v, %v", dialogs, err)
	}
	if decision, reason := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "allow" {
		t.Fatalf("original signed retry = %q, reason %q", decision, reason)
	}
}

func TestClaudeGateExternalApprovalFailedRetryAndCompetingCall(t *testing.T) {
	f := newExternalGateProofFixture(t)
	request, opened := f.start(t)
	f.answer(t, f.signedAnswer(t, request, opened, f.owner, dialog.ExternalCommand(opened), time.Now(), time.Now()))
	if decision, _ := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "allow" {
		t.Fatalf("first signed retry = %q", decision)
	}
	if decision, _ := f.call(t, "toolu_external_3", "gh pr merge 42", "PreToolUse"); decision != "deny" {
		t.Fatalf("competing retry = %q", decision)
	}
	f.call(t, "toolu_external_2", "gh pr merge 42", "PostToolUseFailure")
	idle := gateRequests(t, f.home)
	if len(idle) != 1 || idle[0].Status != actiongate.Approved || idle[0].ActiveAttempt != "" {
		t.Fatalf("failed retry idle state = %+v", idle)
	}
	if decision, reason := f.call(t, "toolu_external_3", "gh pr merge 42", "PreToolUse"); decision != "allow" {
		t.Fatalf("failed execution retry = %q, reason %q", decision, reason)
	}
	f.call(t, "toolu_external_3", "gh pr merge 42", "PostToolUseFailure")
	if decision, _ := f.call(t, "toolu_external_4", "gh pr merge 42", "PreToolUse"); decision != "allow" {
		t.Fatalf("third execution = %q", decision)
	}
	f.call(t, "toolu_external_4", "gh pr merge 42", "PostToolUseFailure")
	if decision, _ := f.call(t, "toolu_external_5", "gh pr merge 42", "PreToolUse"); decision != "deny" {
		t.Fatalf("fourth execution = %q", decision)
	}
}

func TestClaudeGateExternalApprovalInterruptDoesNotReleaseRetry(t *testing.T) {
	f := newExternalGateProofFixture(t)
	request, opened := f.start(t)
	f.answer(t, f.signedAnswer(t, request, opened, f.owner, dialog.ExternalCommand(opened), time.Now(), time.Now()))
	if decision, _ := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "allow" {
		t.Fatalf("signed retry = %q", decision)
	}
	raw, err := json.Marshal(map[string]any{
		"hook_event_name": "PostToolUseFailure", "session_id": "gate-external-session", "permission_mode": "bypassPermissions", "cwd": f.cwd,
		"tool_use_id": "toolu_external_2", "tool_name": "Bash", "tool_input": map[string]any{"command": externalTestMergeCommand}, "is_interrupt": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	if code := claudeSubcommand([]string{"gate-hook"}, strings.NewReader(string(raw)), &stdout); code != 0 || stdout.Len() != 0 {
		t.Fatalf("interrupt exit = %d, output %q", code, stdout.String())
	}
	requests := gateRequests(t, f.home)
	if len(requests) != 1 || requests[0].Status != actiongate.Expired || requests[0].ActiveAttempt != "" {
		t.Fatalf("interrupted request = %+v", requests)
	}
	if decision, _ := f.call(t, "toolu_external_3", "gh pr merge 42", "PreToolUse"); decision != "deny" {
		t.Fatalf("post-interrupt retry = %q", decision)
	}
}

func TestClaudeGateExternalApprovalSessionEndExpiresPendingAndIdle(t *testing.T) {
	for _, idle := range []bool{false, true} {
		t.Run(map[bool]string{false: "pending", true: "idle"}[idle], func(t *testing.T) {
			f := newExternalGateProofFixture(t)
			request, opened := f.start(t)
			f.answer(t, f.signedAnswer(t, request, opened, f.owner, dialog.ExternalCommand(opened), time.Now(), time.Now()))
			retry := "toolu_external_2"
			if idle {
				if decision, _ := f.call(t, retry, "gh pr merge 42", "PreToolUse"); decision != "allow" {
					t.Fatalf("signed retry = %q", decision)
				}
				f.call(t, retry, "gh pr merge 42", "PostToolUseFailure")
				retry = "toolu_external_3"
			}
			if _, _, err := binding.Detach(func(b binding.Binding) bool { return b.Name == "gate-external-e2e" }, nil); err != nil {
				t.Fatal(err)
			}
			if decision, reason := f.call(t, retry, "gh pr merge 42", "PreToolUse"); decision != "deny" || !strings.Contains(reason, "session ended") {
				t.Fatalf("session-ended retry = %q, reason %q", decision, reason)
			}
			requests := gateRequests(t, f.home)
			if len(requests) != 1 || requests[0].Status != actiongate.Expired || requests[0].ActiveAttempt != "" {
				t.Fatalf("session-ended request = %+v", requests)
			}
		})
	}
}

func TestClaudeGateExternalApprovalRefusesReplayedEvent(t *testing.T) {
	f := newExternalGateProofFixture(t)
	request, opened := f.start(t)
	first := f.signedAnswer(t, request, opened, f.owner, dialog.ExternalCommand(opened), time.Now(), time.Now())
	f.answer(t, first)
	if decision, _ := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "allow" {
		t.Fatalf("first signed retry = %q", decision)
	}
	f.call(t, "toolu_external_2", "gh pr merge 42", "PostToolUse")
	if decision, _ := f.call(t, "toolu_external_3", "gh pr merge 42", "PreToolUse"); decision != "deny" {
		t.Fatalf("new request = %q", decision)
	}
	var pending actiongate.Request
	for _, candidate := range gateRequests(t, f.home) {
		if candidate.Status == actiongate.Pending {
			pending = candidate
		}
	}
	dialogs, err := dialog.Requests(f.dir)
	if err != nil || len(dialogs) != 1 {
		t.Fatalf("new dialogs = %+v, %v", dialogs, err)
	}
	replayed := first
	replayed.ID = dialogs[0].ID
	f.answer(t, replayed)
	if decision, reason := f.call(t, "toolu_external_4", "gh pr merge 42", "PreToolUse"); decision != "deny" {
		t.Fatalf("replayed event = %q, reason %q", decision, reason)
	}
	for _, candidate := range gateRequests(t, f.home) {
		if candidate.ID == pending.ID && candidate.Status != actiongate.Pending {
			t.Fatalf("replayed event changed state: %+v", candidate)
		}
	}
}
