package actiongate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func failedBuzzApproval(t *testing.T) (*Store, Call, Authorization, string, string) {
	t.Helper()
	s := newTestStore(t)
	call := classified("evidence-approval")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	approve(t, s, call, first.RequestID, dialog.ByBuzz)
	if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	dir, err := dialog.DirFor("test-binding")
	if err != nil {
		t.Fatal(err)
	}
	return s, call, first, dir, mustDialogID(t, s, first.RequestID)
}

func TestApprovalReuseRequiresAllowedPublishedOutcome(t *testing.T) {
	for _, active := range []bool{false, true} {
		for _, missing := range []bool{false, true} {
			t.Run(map[bool]string{false: "idle", true: "active"}[active]+"/"+map[bool]string{false: "expired", true: "missing"}[missing], func(t *testing.T) {
				s := newTestStore(t)
				call := classified("outcome-reuse")
				first, err := s.Prepare(call, testTime)
				if err != nil {
					t.Fatal(err)
				}
				approve(t, s, call, first.RequestID, dialog.ByBuzz)
				if !active {
					if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(4*time.Second)); err != nil {
						t.Fatal(err)
					}
				}
				dir, err := dialog.DirFor("test-binding")
				if err != nil {
					t.Fatal(err)
				}
				dialogID := mustDialogID(t, s, first.RequestID)
				path := filepath.Join(dir, "resolved", dialogID+".json")
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if !missing {
					if _, err := dialog.Resolve(dir, dialog.Resolved{ID: dialogID, Outcome: dialog.OutcomeExpired,
						Label: "one-way approval expired", By: dialog.ByTimeout, At: testTime.Add(4 * time.Second)}); err != nil {
						t.Fatal(err)
					}
				}
				auth, err := s.Prepare(classified("outcome-retry"), testTime.Add(5*time.Second))
				request, viewErr := s.View(first.RequestID, testTime.Add(5*time.Second))
				if err != nil || auth.Decision != gate.Deny || viewErr != nil || request.Status != Expired || request.ActiveAttempt != "" {
					t.Fatalf("outcome refusal = %+v, request = %+v, %v / %v", auth, request, err, viewErr)
				}
				next, err := s.Prepare(classified("outcome-fresh-retry"), testTime.Add(6*time.Second))
				if err != nil || next.Decision != gate.Ask {
					t.Fatalf("fresh request after outcome refusal = %+v, %v", next, err)
				}
			})
		}
	}
}

func TestApprovalReuseRequiresOutcomeLabelAndChannelMatch(t *testing.T) {
	for _, test := range []struct {
		name  string
		label string
		by    string
	}{
		{name: "matching", label: "Allow once", by: dialog.ByBuzz},
		{name: "label mismatch", label: "Deny", by: dialog.ByBuzz},
		{name: "channel mismatch", label: "Allow once", by: dialog.ByLink},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, _, _, dir, dialogID := failedBuzzApproval(t)
			if test.name != "matching" {
				path := filepath.Join(dir, "resolved", dialogID+".json")
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if _, err := dialog.Resolve(dir, dialog.Resolved{ID: dialogID, Outcome: dialog.OutcomeAllowed,
					Label: test.label, By: test.by, At: testTime.Add(4 * time.Second)}); err != nil {
					t.Fatal(err)
				}
			}
			auth, err := s.Prepare(classified("outcome-evidence-retry"), testTime.Add(5*time.Second))
			if test.name == "matching" {
				if err != nil || auth.Decision != gate.Allow {
					t.Fatalf("matching outcome reuse = %+v, %v", auth, err)
				}
				return
			}
			if err != nil || auth.Decision != gate.Deny {
				t.Fatalf("mismatched outcome reuse = %+v, %v", auth, err)
			}
			next, err := s.Prepare(classified("outcome-evidence-fresh"), testTime.Add(6*time.Second))
			if err != nil || next.Decision != gate.Ask {
				t.Fatalf("fresh call after outcome mismatch = %+v, %v", next, err)
			}
		})
	}
}

func TestApprovalReuseRevalidatesOwnerEvidence(t *testing.T) {
	for _, test := range []struct {
		name   string
		alter  func(t *testing.T, dir, dialogID string)
		reason string
	}{
		{name: "deleted decision", alter: func(t *testing.T, dir, dialogID string) {
			if err := os.Remove(filepath.Join(dir, "decisions", dialogID+".json")); err != nil {
				t.Fatal(err)
			}
		}, reason: "missing"},
		{name: "owner revoked approval", alter: func(t *testing.T, dir, dialogID string) {
			path := filepath.Join(dir, "decisions", dialogID+".json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var resolved map[string]any
			if err := json.Unmarshal(raw, &resolved); err != nil {
				t.Fatal(err)
			}
			resolved["outcome"] = dialog.OutcomeDenied
			resolved["label"] = "Deny"
			raw, err = json.Marshal(resolved)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}, reason: "revoked or denied"},
		{name: "altered dialog request", alter: func(t *testing.T, dir, dialogID string) {
			path := filepath.Join(dir, "requests", dialogID+".json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var request map[string]any
			if err := json.Unmarshal(raw, &request); err != nil {
				t.Fatal(err)
			}
			request["approval_request"] = "different-request"
			raw, err = json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}, reason: "does not match"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, _, _, dir, dialogID := failedBuzzApproval(t)
			test.alter(t, dir, dialogID)
			auth, err := s.Prepare(classified("evidence-retry"), testTime.Add(5*time.Second))
			if err != nil || auth.Decision != gate.Deny || auth.AttemptID == "" || !strings.Contains(auth.Reason, test.reason) {
				t.Fatalf("evidence reuse = %+v, %v", auth, err)
			}
		})
	}
}

func requireDeniedAttempt(t *testing.T, s *Store, id string) Attempt {
	t.Helper()
	var found Attempt
	err := s.transaction(time.Now(), func(state *State) error {
		attempt := state.attempt(id)
		if attempt == nil || attempt.Decision != gate.Deny || attempt.Reason == "" {
			t.Fatalf("denied attempt = %+v", attempt)
		}
		found = *attempt
		return errReadOnly
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestActiveApprovalReuseRevalidatesOwnerEvidence(t *testing.T) {
	s := newTestStore(t)
	call := classified("active-evidence")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	approve(t, s, call, first.RequestID, dialog.ByBuzz)
	dir, err := dialog.DirFor("test-binding")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "decisions", mustDialogID(t, s, first.RequestID)+".json")); err != nil {
		t.Fatal(err)
	}
	auth, err := s.Prepare(call, testTime.Add(5*time.Second))
	if err != nil || auth.Decision != gate.Deny || auth.AttemptID == "" {
		t.Fatalf("active evidence reuse = %+v, %v", auth, err)
	}
	requireDeniedAttempt(t, s, auth.AttemptID)
}

func TestApprovalRefusalReasonFitsAuditAndOmitsPath(t *testing.T) {
	s, _, _, dir, dialogID := failedBuzzApproval(t)
	path := filepath.Join(dir, "decisions", dialogID+".json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	auth, err := s.Prepare(classified("long-error-retry"), testTime.Add(5*time.Second))
	if err != nil || auth.Decision != gate.Deny || auth.Reason != "owner approval evidence is unreadable" ||
		strings.Contains(auth.Reason, dir) || len(auth.Reason) > 128 {
		t.Fatalf("path-length refusal = %+v, %v", auth, err)
	}
	attempt := requireDeniedAttempt(t, s, auth.AttemptID)
	if attempt.Reason != auth.Reason || strings.Contains(attempt.Reason, dir) {
		t.Fatalf("stored refusal = %+v", attempt)
	}
}

func TestPrivateResolutionDoesNotFallBackToResolved(t *testing.T) {
	s := newTestStore(t)
	call := classified("private-resolution-required")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	dir := openDialog(t, s, call, first.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
	id := mustDialogID(t, s, first.RequestID)
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	if _, err := dialog.Resolve(dir, dialog.Resolved{ID: id, Outcome: dialog.OutcomeAllowed, Label: "Allow once", By: dialog.ByBuzz, At: testTime.Add(2 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	auth, err := s.ResolveOwnerPrivate(first.RequestID, call.ToolCallID, testTime.Add(3*time.Second))
	if err == nil || auth.Decision != gate.Deny {
		t.Fatalf("resolved outcome replaced private proof: %+v, %v", auth, err)
	}
}

func TestResolveOwnerRefusalOmitsEvidencePath(t *testing.T) {
	s := newTestStore(t)
	call := classified("resolution-path-refusal")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	dir := openDialog(t, s, call, first.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
	id := mustDialogID(t, s, first.RequestID)
	resolveDialog(t, dir, id, dialog.ByBuzz, true, testTime.Add(2*time.Second))
	path := filepath.Join(dir, "owner.json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	auth, err := s.ResolveOwner(first.RequestID, call.ToolCallID, testTime.Add(3*time.Second))
	if err == nil || auth.Decision != gate.Deny || auth.Reason != "owner decision could not be verified" || strings.Contains(auth.Reason, dir) {
		t.Fatalf("resolution refusal = %+v, %v", auth, err)
	}
}

func TestTerminalApprovalReuseRequiresNonExpiredOutcome(t *testing.T) {
	for _, outcome := range []string{dialog.OutcomeTerminal, dialog.OutcomeExpired} {
		t.Run(outcome, func(t *testing.T) {
			s := newTestStore(t)
			call := classified("terminal-outcome")
			first, err := s.Prepare(call, testTime)
			if err != nil {
				t.Fatal(err)
			}
			dir := openDialog(t, s, call, first.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
			id := mustDialogID(t, s, first.RequestID)
			by := dialog.ByTerminal
			if outcome == dialog.OutcomeExpired {
				by = dialog.ByTimeout
			}
			if _, err := dialog.Resolve(dir, dialog.Resolved{ID: id, Outcome: outcome, By: by, At: testTime.Add(time.Second)}); err != nil {
				t.Fatal(err)
			}
			if found, err := s.FailStartedNativeTool(call.toolIdentity(), testTime.Add(2*time.Second)); err != nil || !found {
				t.Fatalf("terminal failure = %t, %v", found, err)
			}
			auth, err := s.Prepare(classified("terminal-outcome-retry"), testTime.Add(3*time.Second))
			want := gate.Allow
			if outcome == dialog.OutcomeExpired {
				want = gate.Deny
			}
			if err != nil || auth.Decision != want {
				t.Fatalf("terminal outcome retry = %+v, %v", auth, err)
			}
		})
	}
}

func TestTerminalApprovalReuseRequiresTerminalAttempt(t *testing.T) {
	s := newTestStore(t)
	call := classified("terminal-evidence-a")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	if found, err := s.FailStartedNativeTool(call.toolIdentity(), testTime.Add(time.Second)); err != nil || !found {
		t.Fatalf("terminal started failure = %t, %v", found, err)
	}
	if auth, err := s.Prepare(classified("terminal-evidence-b"), testTime.Add(2*time.Second)); err != nil || auth.Decision != gate.Allow {
		t.Fatalf("legal terminal retry = %+v, %v", auth, err)
	}
	if err := s.Finish(first.RequestID, "terminal-evidence-b", false, testTime.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := s.transaction(testTime.Add(3*time.Second), func(state *State) error {
		r := state.Requests[first.RequestID]
		state.attempt(r.Attempt).Channel = "buzz"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	auth, err := s.Prepare(classified("terminal-evidence-c"), testTime.Add(4*time.Second))
	if err != nil || auth.Decision != gate.Deny || auth.AttemptID == "" {
		t.Fatalf("tampered terminal retry = %+v, %v", auth, err)
	}
	requireDeniedAttempt(t, s, auth.AttemptID)
}

func TestBindDialogChecksEachApprovalIDSource(t *testing.T) {
	for _, source := range []string{"receiver", "stored"} {
		for _, field := range []string{"approval_request", "tool_call_id"} {
			t.Run(source+" "+field, func(t *testing.T) {
				s := newTestStore(t)
				call := classified("bind-id-source")
				first, err := s.Prepare(call, testTime)
				if err != nil {
					t.Fatal(err)
				}
				dir, err := dialog.DirFor("test-binding")
				if err != nil {
					t.Fatal(err)
				}
				req := dialog.Request{ID: dialog.NewID(), Harness: call.Facts.Harness, Session: call.Facts.Session, Tool: call.Facts.ToolName,
					OpenedAt: testTime, ApprovalRequest: first.RequestID, ToolCallID: call.ToolCallID,
					Options: []dialog.Option{{N: 1, Value: "allow", Label: "Allow once", Scope: dialog.ScopeOnce}}}
				if err := dialog.Open(dir, req); err != nil {
					t.Fatal(err)
				}
				bound := req
				if source == "receiver" {
					if field == "approval_request" {
						bound.ApprovalRequest = "different-request"
					} else {
						bound.ToolCallID = "different-call"
					}
				} else {
					path := filepath.Join(dir, "requests", req.ID+".json")
					raw, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					var stored map[string]any
					if err := json.Unmarshal(raw, &stored); err != nil {
						t.Fatal(err)
					}
					stored[field] = "different"
					raw, err = json.Marshal(stored)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, raw, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := s.BindDialog(first.RequestID, call.ToolCallID, "test-binding", bound, call.Facts.ToolInput, testTime); err == nil {
					t.Fatal("mismatched dialog identity bound")
				}
			})
		}
	}
}

func TestApprovalReuseChecksDecisionTimeAndDialogIdentity(t *testing.T) {
	for _, field := range []string{"id", "session", "harness", "tool", "resolved_at"} {
		t.Run(field, func(t *testing.T) {
			s, _, _, dir, dialogID := failedBuzzApproval(t)
			kind, name := "requests", field
			if field == "resolved_at" {
				kind, name = "decisions", "at"
			}
			path := filepath.Join(dir, kind, dialogID+".json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var stored map[string]any
			if err := json.Unmarshal(raw, &stored); err != nil {
				t.Fatal(err)
			}
			stored[name] = "forged"
			if field == "resolved_at" {
				stored[name] = testTime.Add(30 * time.Minute).Format(time.RFC3339Nano)
			}
			raw, err = json.Marshal(stored)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			auth, err := s.Prepare(classified("identity-evidence-retry"), testTime.Add(5*time.Second))
			if err != nil || auth.Decision != gate.Deny || auth.AttemptID == "" || !strings.Contains(auth.Reason, "does not match") {
				t.Fatalf("changed %s = %+v, %v", field, auth, err)
			}
		})
	}
}

func TestApprovalReuseRejectsChangedOwnerIdentity(t *testing.T) {
	for _, field := range []string{"pubkey", "channel"} {
		t.Run(field, func(t *testing.T) {
			s, _, _, dir, _ := failedBuzzApproval(t)
			path := filepath.Join(dir, "owner.json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var owner map[string]any
			if err := json.Unmarshal(raw, &owner); err != nil {
				t.Fatal(err)
			}
			owner[field] = "different-owner-value"
			raw, err = json.Marshal(owner)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			auth, err := s.Prepare(classified("owner-identity-retry"), testTime.Add(5*time.Second))
			if err != nil || auth.Decision != gate.Deny || auth.AttemptID == "" || !strings.Contains(auth.Reason, "does not match") {
				t.Fatalf("changed owner %s = %+v, %v", field, auth, err)
			}
		})
	}
}

func TestLegacyOwnerIdentityRetiresWithoutWedgingStore(t *testing.T) {
	s, _, first, _, _ := failedBuzzApproval(t)
	path := filepath.Join(s.root.Base(), statePath)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	request := state["requests"].(map[string]any)[first.RequestID].(map[string]any)
	delete(request, "owner_key_digest")
	delete(request, "owner_channel")
	raw, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if auth, err := s.Prepare(classified("legacy-owner-retry"), testTime.Add(5*time.Second)); err != nil || auth.Decision != gate.Ask {
		t.Fatalf("fresh request after legacy owner expiry = %+v, %v", auth, err)
	}
	if _, err := s.View(first.RequestID, testTime.Add(5*time.Second)); err == nil {
		t.Fatal("legacy owner request remained available")
	}
}

func TestApprovalReuseRejectsSymlinkOwnerEvidence(t *testing.T) {
	for _, dangling := range []bool{false, true} {
		t.Run(map[bool]string{false: "linked", true: "dangling"}[dangling], func(t *testing.T) {
			s, _, _, dir, _ := failedBuzzApproval(t)
			path := filepath.Join(dir, "owner.json")
			target := filepath.Join(t.TempDir(), "owner.json")
			if !dangling {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(target, raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			auth, err := s.Prepare(classified("symlink-owner-retry"), testTime.Add(5*time.Second))
			reason := "owner approval evidence is unreadable"
			if dangling {
				reason = "owner approval evidence is missing"
			}
			if err != nil || auth.Decision != gate.Deny || auth.AttemptID == "" || auth.Reason != reason {
				t.Fatalf("symlink owner evidence = %+v, %v", auth, err)
			}
		})
	}
}

func TestResolveOwnerRejectsChangedDialogContent(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(map[string]any)
	}{
		{name: "text", edit: func(m map[string]any) { m["text"] = "Run: gh pr view 42" }},
		{name: "complete", edit: func(m map[string]any) { m["complete"] = true }},
		{name: "free text", edit: func(m map[string]any) { m["free_text"] = true }},
		{name: "options", edit: func(m map[string]any) {
			m["options"] = append(m["options"].([]any), map[string]any{"n": 3, "label": "Allow all", "value": "allow", "scope": "session"})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := newTestStore(t)
			call := classified("changed-dialog-content")
			first, err := s.Prepare(call, testTime)
			if err != nil {
				t.Fatal(err)
			}
			dir := openDialog(t, s, call, first.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
			id := mustDialogID(t, s, first.RequestID)
			path := filepath.Join(dir, "requests", id+".json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var stored map[string]any
			if err := json.Unmarshal(raw, &stored); err != nil {
				t.Fatal(err)
			}
			test.edit(stored)
			raw, err = json.Marshal(stored)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			resolveDialog(t, dir, id, dialog.ByBuzz, true, testTime.Add(2*time.Second))
			auth, err := s.ResolveOwner(first.RequestID, call.ToolCallID, testTime.Add(3*time.Second))
			if err != nil || auth.Decision != gate.Deny {
				t.Fatalf("changed dialog %s = %+v, %v", test.name, auth, err)
			}
		})
	}
}

func TestLinkedApprovalReuseBindsCredentialAndDocument(t *testing.T) {
	for _, field := range []string{"credential", "document_digest"} {
		t.Run(field, func(t *testing.T) {
			s := newTestStore(t)
			call := classified("linked-evidence")
			first, err := s.Prepare(call, testTime)
			if err != nil {
				t.Fatal(err)
			}
			dir := openDialog(t, s, call, first.RequestID, dialog.ByLink, testTime.Add(time.Second))
			id := mustDialogID(t, s, first.RequestID)
			if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-public-key", Channel: "buzz", Target: "fixture-target"}); err != nil {
				t.Fatal(err)
			}
			answer := dialog.Answer{ID: id, Option: 1, By: dialog.ByLink, At: testTime.Add(2 * time.Second), Credential: "credential-fixture", DocumentDigest: "sha256:abc"}
			if won, err := dialog.WriteAnswer(dir, answer); err != nil || !won {
				t.Fatalf("linked answer = %t, %v", won, err)
			}
			if won, err := dialog.RecordOwnerDecision(dir, dialog.Resolved{ID: id, Outcome: dialog.OutcomeAllowed, Label: "Allow once", By: dialog.ByLink, At: answer.At}); err != nil || !won {
				t.Fatalf("linked resolution = %t, %v", won, err)
			}
			if auth, err := s.ResolveOwner(first.RequestID, call.ToolCallID, testTime.Add(3*time.Second)); err != nil || auth.Decision != gate.Allow {
				t.Fatalf("linked approval = %+v, %v", auth, err)
			}
			if err := s.Finish(first.RequestID, call.ToolCallID, false, testTime.Add(4*time.Second)); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "answers", id+".json")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var stored map[string]any
			if err := json.Unmarshal(raw, &stored); err != nil {
				t.Fatal(err)
			}
			stored[field] = "changed"
			raw, err = json.Marshal(stored)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			auth, err := s.Prepare(classified("linked-evidence-retry"), testTime.Add(5*time.Second))
			if err != nil || auth.Decision != gate.Deny || auth.AttemptID == "" {
				t.Fatalf("changed linked %s = %+v, %v", field, auth, err)
			}
		})
	}
}

func TestReadOwnerDecisionUsesEveryBindingParameter(t *testing.T) {
	s := newTestStore(t)
	call := classified("proof-parameters")
	first, err := s.Prepare(call, testTime)
	if err != nil {
		t.Fatal(err)
	}
	approve(t, s, call, first.RequestID, dialog.ByBuzz)
	dialogID := mustDialogID(t, s, first.RequestID)
	if proof, err := readOwnerDecision("test-binding", dialogID, first.RequestID, call.ToolCallID); err != nil || !proof.Approved {
		t.Fatalf("valid proof = %+v, %v", proof, err)
	}
	for _, test := range []struct {
		name       string
		binding    string
		dialog     string
		request    string
		toolCallID string
	}{
		{name: "binding", binding: "missing-binding", dialog: dialogID, request: first.RequestID, toolCallID: call.ToolCallID},
		{name: "dialog", binding: "test-binding", dialog: dialog.NewID(), request: first.RequestID, toolCallID: call.ToolCallID},
		{name: "request", binding: "test-binding", dialog: dialogID, request: "different-request", toolCallID: call.ToolCallID},
		{name: "tool call", binding: "test-binding", dialog: dialogID, request: first.RequestID, toolCallID: "different-call"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if proof, err := readOwnerDecision(test.binding, test.dialog, test.request, test.toolCallID); err == nil || proof.Approved {
				t.Fatalf("mismatched proof = %+v, %v", proof, err)
			}
		})
	}
}

func TestResolveOwnerChecksBoundDialogIdentity(t *testing.T) {
	for _, stage := range []string{"first", "replay"} {
		for _, field := range []string{"session", "harness", "tool"} {
			t.Run(stage+"/"+field, func(t *testing.T) {
				s := newTestStore(t)
				call := classified("resolve-identity")
				first, err := s.Prepare(call, testTime)
				if err != nil {
					t.Fatal(err)
				}
				dir := openDialog(t, s, call, first.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
				id := mustDialogID(t, s, first.RequestID)
				if stage == "replay" {
					resolveDialog(t, dir, id, dialog.ByBuzz, true, testTime.Add(2*time.Second))
					if auth, err := s.ResolveOwner(first.RequestID, call.ToolCallID, testTime.Add(3*time.Second)); err != nil || auth.Decision != gate.Allow {
						t.Fatalf("initial approval = %+v, %v", auth, err)
					}
				}
				path := filepath.Join(dir, "requests", id+".json")
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var stored map[string]any
				if err := json.Unmarshal(raw, &stored); err != nil {
					t.Fatal(err)
				}
				stored[field] = "forged"
				raw, err = json.Marshal(stored)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, raw, 0o600); err != nil {
					t.Fatal(err)
				}
				if stage == "first" {
					resolveDialog(t, dir, id, dialog.ByBuzz, true, testTime.Add(2*time.Second))
				}
				auth, err := s.ResolveOwner(first.RequestID, call.ToolCallID, testTime.Add(4*time.Second))
				if auth.Decision != gate.Deny || stage == "first" && err != nil || stage == "replay" && err == nil {
					t.Fatalf("forged %s %s resolution = %+v, %v", stage, field, auth, err)
				}
			})
		}
	}
}

func TestDialogCannotBindDifferentApprovalRequest(t *testing.T) {
	s := newTestStore(t)
	callA := classified("dialog-request-a")
	firstA, err := s.Prepare(callA, testTime)
	if err != nil {
		t.Fatal(err)
	}
	dir := openDialog(t, s, callA, firstA.RequestID, dialog.ByBuzz, testTime.Add(time.Second))
	_, reqA, _, _, err := dialog.Lookup(dir, mustDialogID(t, s, firstA.RequestID))
	if err != nil {
		t.Fatal(err)
	}
	callB := classified("dialog-request-b")
	callB.Facts.ToolInput = []byte(`{"command":"gh pr merge 43"}`)
	firstB, err := s.Prepare(callB, testTime.Add(2*time.Second))
	if err != nil || firstB.RequestID == firstA.RequestID {
		t.Fatalf("second request = %+v, %v", firstB, err)
	}
	if err := s.BindDialog(firstB.RequestID, callB.ToolCallID, "test-binding", reqA, callB.Facts.ToolInput, testTime.Add(2*time.Second)); err == nil {
		t.Fatal("request A dialog bound to request B")
	}
}
