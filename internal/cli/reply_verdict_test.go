package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

func TestReplyVerdictDerivesCommitAndEnforcesContract(t *testing.T) {
	root, _ := handoffFixture(t)
	const commitSHA = "80ef0901ad9a7ab0ac288422437bb300270e846f"

	// Bob hands off an exact-commit review_request to Carol.
	if _, err := captureStdout(t, func() error {
		return runHandoff([]string{"--root", root, "--me", "bob", "--bead", "demo-1", "--to", "carol", "--commit", commitSHA, "--body", "ready for review", "--json"})
	}); err != nil {
		t.Fatalf("handoff: %v", err)
	}
	reqs := inboxMessages(t, root, "carol")
	if len(reqs) != 1 {
		t.Fatalf("carol inbox = %d messages, want 1", len(reqs))
	}
	openerID := reqs[0].Header.ID

	// Raw --context review_verdict, invalid verdict, wrong kind, and self-verdict are refused (exit 2).
	for _, tc := range []struct {
		name string
		fn   func() error
	}{
		{"send raw review_verdict", func() error {
			return runSend([]string{"--root", root, "--me", "carol", "--to", "bob", "--kind", "review_response", "--body", "hi", "--context", `{"review_verdict":{"verdict":"go","commit":"` + commitSHA + `"}}`})
		}},
		{"reply raw review_verdict", func() error {
			return runReply([]string{"--root", root, "--me", "carol", "--id", openerID, "--body", "hi", "--context", `{"review_verdict":{"verdict":"go","commit":"` + commitSHA + `"}}`})
		}},
		{"invalid verdict enum", func() error {
			return runReply([]string{"--root", root, "--me", "carol", "--id", openerID, "--verdict", "approved", "--body", "hi"})
		}},
		{"non-review_response kind with verdict", func() error {
			return runReply([]string{"--root", root, "--me", "carol", "--id", openerID, "--kind", "status", "--verdict", "go", "--body", "hi"})
		}},
		{"self verdict by sender", func() error {
			return runReply([]string{"--root", root, "--me", "bob", "--id", openerID, "--verdict", "go", "--body", "self ok"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.fn(); GetExitCode(err) != ExitUsage {
				t.Fatalf("%s: err = %v (exit %d), want usage error (exit 2)", tc.name, err, GetExitCode(err))
			}
		})
	}

	for _, args := range [][]string{
		{"--verdict", "go", "--transfer-to", "agy"},
		{"--verdict", "transferred"},
		{"--verdict", "transferred", "--transfer-to", "carol"},
		{"--verdict", "transferred", "--transfer-to", "user"},
		{"--transfer-to", "agy"},
	} {
		call := append([]string{"--root", root, "--me", "carol", "--id", openerID, "--body", "pass review"}, args...)
		if err := runReply(call); GetExitCode(err) != ExitUsage {
			t.Fatalf("transfer arguments %v: err = %v (exit %d), want exit 2", args, err, GetExitCode(err))
		}
	}

	// Opener without handoff.commit refuses --verdict (exit 2).
	plainID := handoffSend(t, root, "bob", "carol", "review_request", "plain review")
	if err := runReply([]string{"--root", root, "--me", "carol", "--id", plainID, "--verdict", "go", "--body", "ok"}); GetExitCode(err) != ExitUsage {
		t.Fatalf("verdict on non-handoff review_request: err = %v (exit %d), want exit 2", err, GetExitCode(err))
	}
	// Review finding (agent-message-queue-owpy): an explicitly passed empty or
	// whitespace --verdict must be refused with exit 2 without delivering a reply.
	bobBefore := len(inboxMessages(t, root, "bob"))
	for _, raw := range []string{"", "   "} {
		if err := runReply([]string{"--root", root, "--me", "carol", "--id", plainID, "--verdict", raw, "--body", "empty verdict"}); GetExitCode(err) != ExitUsage {
			t.Fatalf("explicit empty --verdict %q: err = %v (exit %d), want exit 2", raw, err, GetExitCode(err))
		}
	}
	if delivered := len(inboxMessages(t, root, "bob")); delivered != bobBefore {
		t.Fatalf("bob inbox = %d messages after refused empty --verdict, want %d", delivered, bobBefore)
	}

	// Happy path: Carol replies with --verdict go; commit is derived from opener and closes the obligation.
	out, err := captureStdout(t, func() error {
		return runReply([]string{"--root", root, "--me", "carol", "--id", openerID, "--verdict", "go", "--body", "GO on frozen head", "--json"})
	})
	if err != nil {
		t.Fatalf("reply --verdict go: %v", err)
	}
	var res struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil || res.ID == "" {
		t.Fatalf("reply json = %q, err = %v", out, err)
	}
	var reply format.Message
	foundReply := false
	for _, m := range inboxMessages(t, root, "bob") {
		if m.Header.ID == res.ID {
			reply = m
			foundReply = true
			break
		}
	}
	if !foundReply {
		t.Fatalf("reply %s not found in bob inbox", res.ID)
	}
	if reply.Header.Kind != format.KindReviewResponse {
		t.Fatalf("reply kind = %q, want review_response", reply.Header.Kind)
	}
	got, ok, vErr := boardcontract.ParseReviewVerdict(reply.Header.Context)
	if vErr != nil || !ok || got.Verdict != boardcontract.ReviewVerdictGo || got.Commit != commitSHA {
		t.Fatalf("persisted review_verdict = %+v, ok=%v err=%v", got, ok, vErr)
	}
	if !strings.Contains(reply.Body, "GO on frozen head") {
		t.Fatalf("unexpected reply body %q", reply.Body)
	}

	// A transferred verdict names the new reviewer without claiming a GO.
	if _, err := captureStdout(t, func() error {
		return runHandoff([]string{"--root", root, "--me", "bob", "--bead", "demo-2", "--to", "carol", "--commit", commitSHA, "--body", "ready for transfer", "--json"})
	}); err != nil {
		t.Fatalf("transfer handoff: %v", err)
	}
	var transferRequest string
	for _, m := range inboxMessages(t, root, "carol") {
		commit, present, parseErr := boardcontract.ParseHandoffCommit(m.Header.Context)
		if parseErr == nil && present && commit == commitSHA && m.Header.ID != openerID {
			transferRequest = m.Header.ID
		}
	}
	transferOut, err := captureStdout(t, func() error {
		return runReply([]string{"--root", root, "--me", "carol", "--id", transferRequest, "--verdict", "transferred", "--transfer-to", "agy", "--body", "agy now owns this review", "--json"})
	})
	if err != nil {
		t.Fatalf("reply --verdict transferred: %v", err)
	}
	var transferResult struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(transferOut), &transferResult); err != nil || transferResult.ID == "" {
		t.Fatalf("transfer reply json = %q, err = %v", transferOut, err)
	}
	var transferReply format.Message
	for _, m := range inboxMessages(t, root, "bob") {
		if m.Header.ID == transferResult.ID {
			transferReply = m
		}
	}
	transfer, present, err := boardcontract.ParseReviewVerdict(transferReply.Header.Context)
	if err != nil || !present || transfer.Verdict != boardcontract.ReviewVerdictTransferred || transfer.TransferTo != "agy" || transfer.Commit != commitSHA {
		t.Fatalf("persisted transfer = %+v, present=%v err=%v", transfer, present, err)
	}

	// Obligation closure behavior is unchanged: review_request from bob to carol is closed.
	stdout, stderr := captureOutput(t, func() error { return runThread([]string{"open", "--json", "--root", root}) })
	var open threadOpenResult
	if err := json.Unmarshal([]byte(stdout), &open); err != nil {
		t.Fatalf("thread open = %s (err %v) %s", stdout, err, stderr)
	}
	for _, ob := range open.Obligations {
		if ob.Opener.ID == openerID {
			t.Fatalf("opener %s remained open after reply --verdict: %+v", openerID, ob)
		}
	}
}
