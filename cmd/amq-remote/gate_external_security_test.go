package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/remote/machinecred"
)

func editExternalState(t *testing.T, f *externalGateProofFixture, edit func(state map[string]any)) {
	t.Helper()
	path := filepath.Join(amqhome.Under(f.home), "extensions", "actiongate", "state.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	edit(state)
	raw, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func editExternalLedger(t *testing.T, f *externalGateProofFixture, edit func(request map[string]any)) {
	t.Helper()
	editExternalState(t, f, func(state map[string]any) {
		for _, value := range state["requests"].(map[string]any) {
			edit(value.(map[string]any))
		}
	})
}

func TestExternalApprovalRelabeledRowCannotBypassSignature(t *testing.T) {
	for _, channel := range []string{"terminal", "buzz", ""} {
		t.Run("requested_channel="+channel, func(t *testing.T) {
			f := newExternalGateProofFixture(t)
			f.start(t)
			editExternalLedger(t, f, func(request map[string]any) {
				request["status"] = "approved"
				request["decided_at"] = time.Now().UTC().Format(time.RFC3339Nano)
				request["evidence_channel"] = "terminal"
				if channel == "" {
					delete(request, "requested_channel")
				} else {
					request["requested_channel"] = channel
				}
			})
			if decision, reason := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "deny" {
				t.Fatalf("relabeled unsigned approval = %q, %q", decision, reason)
			}
		})
	}
}

func TestExternalApprovalRowPinRewriteDenied(t *testing.T) {
	f := newExternalGateProofFixture(t)
	request, opened := f.start(t)
	fakeOwner := nostr.SecretKey{9}
	editExternalLedger(t, f, func(request map[string]any) { request["owner_pubkey"] = fakeOwner.Public().Hex() })
	now := time.Now()
	f.answer(t, f.signedAnswer(t, request, opened, fakeOwner, dialog.ExternalCommand(opened), now, now))
	if decision, reason := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "deny" {
		t.Fatalf("rewritten row pin = %q, %q", decision, reason)
	}
}

func TestExternalApprovalSecondIdentityBeforeFirstCallDenies(t *testing.T) {
	f := newExternalGateProofFixture(t)
	second, err := machinecred.Mint(amqhome.Under(f.home))
	if err != nil {
		t.Fatal(err)
	}
	grant, err := bodykey.SignAuthTag(nostr.SecretKey{9}, second, bodykey.MachineConditions(time.Now().Add(time.Hour).Unix()))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := machinecred.EncodeGrant(second, "wss://relay.example", *grant)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := machinecred.Enroll(amqhome.Under(f.home), raw); err != nil {
		t.Fatal(err)
	}
	if decision, reason := f.call(t, "toolu_external_1", "gh pr merge 42", "PreToolUse"); decision != "deny" {
		t.Fatalf("second enrolled identity = %q, %q", decision, reason)
	}
	if requests := gateRequests(t, f.home); len(requests) != 0 {
		t.Fatalf("ambiguous identity opened requests: %+v", requests)
	}
	if dialogs, err := dialog.Requests(f.dir); err != nil || len(dialogs) != 0 {
		t.Fatalf("ambiguous identity opened dialogs: %+v, %v", dialogs, err)
	}
}

func TestExternalApprovalLedgerCannotCreateOrReplayApproval(t *testing.T) {
	t.Run("pending to approved without a signature", func(t *testing.T) {
		f := newExternalGateProofFixture(t)
		f.start(t)
		editExternalLedger(t, f, func(request map[string]any) {
			request["status"] = "approved"
			request["decided_at"] = time.Now().UTC().Format(time.RFC3339Nano)
			request["evidence_channel"] = "buzz"
		})
		if decision, reason := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "deny" {
			t.Fatalf("ledger-only approval = %q, %q", decision, reason)
		}
	})
	t.Run("spent to approved replays", func(t *testing.T) {
		f := newExternalGateProofFixture(t)
		request, opened := f.start(t)
		now := time.Now()
		f.answer(t, f.signedAnswer(t, request, opened, f.owner, dialog.ExternalCommand(opened), now, now))
		if decision, _ := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "allow" {
			t.Fatalf("signed retry = %q", decision)
		}
		f.call(t, "toolu_external_2", "gh pr merge 42", "PostToolUse")
		editExternalLedger(t, f, func(request map[string]any) {
			request["status"] = "approved"
			delete(request, "spent_at")
		})
		if decision, reason := f.call(t, "toolu_external_3", "gh pr merge 42", "PreToolUse"); decision != "deny" {
			t.Fatalf("spent approval replay = %q, %q", decision, reason)
		}
	})
}

func TestExternalApprovalUsesRequestPinnedPairing(t *testing.T) {
	t.Run("self-minted pairing", func(t *testing.T) {
		f := newExternalGateProofFixture(t)
		request, opened := f.start(t)
		root := amqhome.Under(f.home)
		fakeAgent, err := machinecred.Mint(root)
		if err != nil {
			t.Fatal(err)
		}
		fakeOwner := nostr.SecretKey{9}
		grant, err := bodykey.SignAuthTag(fakeOwner, fakeAgent, bodykey.MachineConditions(time.Now().Add(time.Hour).Unix()))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := machinecred.EncodeGrant(fakeAgent, "wss://relay.example", *grant)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := machinecred.Enroll(root, raw); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		answer := f.signedAnswer(t, request, opened, fakeOwner, dialog.ExternalCommand(opened), now, now)
		answer.Agent = fakeAgent
		f.answer(t, answer)
		if decision, reason := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "deny" {
			t.Fatalf("self-minted pairing = %q, %q", decision, reason)
		}
	})
	t.Run("real agent re-paired to another owner", func(t *testing.T) {
		f := newExternalGateProofFixture(t)
		request, opened := f.start(t)
		fakeOwner := nostr.SecretKey{9}
		grant, err := bodykey.SignAuthTag(fakeOwner, f.agent, bodykey.MachineConditions(time.Now().Add(time.Hour).Unix()))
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
		now := time.Now()
		f.answer(t, f.signedAnswer(t, request, opened, fakeOwner, dialog.ExternalCommand(opened), now, now))
		if decision, reason := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "deny" {
			t.Fatalf("re-paired approval = %q, %q", decision, reason)
		}
	})
}

func TestExternalApprovalDialogTextCannotSubstituteAction(t *testing.T) {
	f := newExternalGateProofFixture(t)
	request, opened := f.start(t)
	path := filepath.Join(f.dir, "requests", opened.ID+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	stored["text"] = dialog.ExternalCommandText(opened, "$ gh pr view 42")
	raw, err = json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_, shown, _, _, err := dialog.Lookup(f.dir, opened.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	f.answer(t, f.signedAnswer(t, request, shown, f.owner, dialog.ExternalCommand(shown), now, now))
	if decision, reason := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "deny" {
		t.Fatalf("substituted dialog action = %q, %q", decision, reason)
	}
}

func TestExternalApprovalIdleRetryRefusesModeSwitch(t *testing.T) {
	f := newExternalGateProofFixture(t)
	request, opened := f.start(t)
	now := time.Now()
	f.answer(t, f.signedAnswer(t, request, opened, f.owner, dialog.ExternalCommand(opened), now, now))
	if decision, _ := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "allow" {
		t.Fatalf("signed retry = %q", decision)
	}
	f.call(t, "toolu_external_2", "gh pr merge 42", "PostToolUseFailure")
	raw, err := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse", "session_id": "gate-external-session", "permission_mode": "dontAsk", "cwd": f.cwd,
		"tool_use_id": "toolu_external_3", "tool_name": "Bash", "tool_input": map[string]any{"command": externalTestMergeCommand},
	})
	if err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	claudeSubcommand([]string{"gate-hook"}, strings.NewReader(string(raw)), &output)
	if strings.Contains(output.String(), `"permissionDecision":"allow"`) {
		t.Fatalf("idle approval survived a mode switch: %s", output.String())
	}
}

func TestExternalApprovalRejectsLocalOwnerFiles(t *testing.T) {
	f := newExternalGateProofFixture(t)
	request, opened := f.start(t)
	if err := dialog.WriteOwner(f.dir, dialog.Owner{PubKey: "agent-claimed-owner", Channel: "buzz", Target: "fixture"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if won, err := dialog.WriteAnswer(f.dir, dialog.Answer{ID: opened.ID, Option: 1, By: dialog.ByBuzz, At: now}); err != nil || !won {
		t.Fatalf("answer = %t, %v", won, err)
	}
	if won, err := dialog.Resolve(f.dir, dialog.Resolved{ID: opened.ID, Outcome: dialog.OutcomeAllowed, Label: "Allow once", By: dialog.ByBuzz, At: now}); err != nil || !won {
		t.Fatalf("resolve = %t, %v", won, err)
	}
	root, err := gateconfig.OpenNativeRoot(amqhome.Under(f.home))
	if err != nil {
		t.Fatal(err)
	}
	auth, resolveErr := actiongate.NewStore(root, actiongate.RootScope{}).ResolveOwner(request.ID, "toolu_external_1", time.Now())
	_ = root.Close()
	if resolveErr == nil || auth.Decision == "allow" {
		t.Fatalf("local owner resolution = %+v, %v", auth, resolveErr)
	}
	if decision, reason := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse"); decision != "deny" {
		t.Fatalf("local owner files approved retry = %q, %q", decision, reason)
	}
}

func TestExternalApprovalRefusalRecordsAttemptAndOwnerNotice(t *testing.T) {
	f := newExternalGateProofFixture(t)
	request, opened := f.start(t)
	now := time.Now()
	f.answer(t, f.signedAnswer(t, request, opened, f.credential.Key.Secret(), dialog.ExternalCommand(opened), now, now))
	decision, reason := f.call(t, "toolu_external_2", "gh pr merge 42", "PreToolUse")
	if decision != "deny" || !strings.Contains(reason, "external approval refused") || strings.Contains(reason, f.home) {
		t.Fatalf("refusal = %q, %q", decision, reason)
	}
	refusals, err := dialog.ExternalRefusals(f.dir, request.ID)
	if err != nil || len(refusals) != 1 {
		t.Fatalf("refusal notices = %+v, %v", refusals, err)
	}
	path := filepath.Join(amqhome.Under(f.home), "extensions", "actiongate", "state.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Attempts []struct {
			ID       string `json:"id"`
			Request  string `json:"request_id"`
			Decision string `json:"decision"`
			Reason   string `json:"reason"`
		} `json:"attempts"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, attempt := range state.Attempts {
		if attempt.ID == refusals[0].Attempt && attempt.Request == request.ID && attempt.Decision == "deny" && attempt.Reason == refusals[0].Reason {
			found = true
		}
	}
	if !found {
		t.Fatalf("denied attempt does not match owner notice: %+v, %+v", state.Attempts, refusals)
	}
}
