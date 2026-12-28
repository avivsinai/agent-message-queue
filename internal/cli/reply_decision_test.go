package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestReplyDecisionAnswerDeliversOnlyOnce(t *testing.T) {
	// vpkr: a phone answer between the board's open check and this reply must
	// not produce a second delivered owner decision.
	for _, tc := range []struct {
		name                  string
		routed                bool
		skippedClosing        bool
		unrelatedSkipped      bool
		unrelatedOlderMissing bool
		anotherRecipient      bool
		firstTypedDecision    bool
		secondTypedDecision   bool
	}{
		{name: "local"},
		{name: "named cross-session", routed: true},
		{name: "skipped closing answer", skippedClosing: true},
		{name: "unrelated skipped thread", unrelatedSkipped: true},
		{name: "unrelated older missing lineage", unrelatedOlderMissing: true},
		{name: "another recipient", anotherRecipient: true},
		{name: "second typed decision", secondTypedDecision: true},
		{name: "first typed decision", firstTypedDecision: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearSendMailboxTestEnv(t)
			baseRoot := filepath.Join(t.TempDir(), ".agent-mail")
			ownerRoot, agentRoot := baseRoot, baseRoot
			recipients := thread.HumanHandle
			agents := "alpha,user"
			if tc.anotherRecipient {
				recipients += ",beta"
				agents += ",beta"
			}
			args := []string{"--root", baseRoot, "--me", "alpha", "--to", recipients, "--kind", "question", "--thread", "p2p/alpha__user", "--context", `{"decision":{"options":[{"label":"yes"},{"label":"no"}],"blocking":true}}`, "--body", "choose", "--json"}
			if tc.routed {
				ownerRoot = filepath.Join(baseRoot, "owner")
				agentRoot = filepath.Join(baseRoot, "source")
				ensureSendSessionAgent(t, ownerRoot, thread.HumanHandle)
				ensureSendSessionAgent(t, agentRoot, "alpha")
				args = append(args, "--from-session", "source", "--session", "owner")
			} else if err := runInit([]string{"--root", baseRoot, "--agents", agents}); err != nil {
				t.Fatal(err)
			}
			question := runSendJSONForTest(t, args...)
			if tc.unrelatedOlderMissing {
				orphan := runSendJSONForTest(t, "--root", baseRoot, "--me", "alpha", "--to", thread.HumanHandle,
					"--kind", "answer", "--thread", "work/unrelated", "--refs", "2000-01-01T00-00-00.000Z_pid1_missing", "--body", "old unrelated answer", "--json")
				for _, path := range []string{
					filepath.Join(ownerRoot, "agents", thread.HumanHandle, "inbox", "new", orphan["id"].(string)+".md"),
					filepath.Join(agentRoot, "agents", "alpha", "outbox", "sent", orphan["id"].(string)+".md"),
				} {
					rewriteMessageCreatedForTest(t, path, "2000-01-01T00:00:00Z")
				}
			}
			if tc.unrelatedSkipped {
				unrelatedArgs := append([]string(nil), args...)
				for i := range unrelatedArgs[:len(unrelatedArgs)-1] {
					if unrelatedArgs[i] == "--thread" {
						unrelatedArgs[i+1] = "work/unrelated"
					}
				}
				unrelated := runSendJSONForTest(t, unrelatedArgs...)
				for _, path := range []string{
					filepath.Join(ownerRoot, "agents", thread.HumanHandle, "inbox", "new", unrelated["id"].(string)+".md"),
					filepath.Join(agentRoot, "agents", "alpha", "outbox", "sent", unrelated["id"].(string)+".md"),
				} {
					corruptMessageCreatedForTest(t, path)
				}
			}
			replyArgs := []string{"--root", ownerRoot, "--me", thread.HumanHandle, "--id", question["id"].(string), "--body", "yes", "--json"}
			firstReplyArgs := append([]string(nil), replyArgs...)
			if tc.firstTypedDecision {
				firstReplyArgs = append(firstReplyArgs, "--kind", "decision", "--labels", "done")
			}
			firstStdout, _, err := captureEnvOutput(t, func() error { return runReply(firstReplyArgs) })
			if err != nil {
				t.Fatalf("first answer: %v", err)
			}
			var first struct{ ID string }
			if err := json.Unmarshal([]byte(firstStdout), &first); err != nil {
				t.Fatalf("first answer report: %v", err)
			}
			if tc.skippedClosing {
				for _, path := range []string{
					filepath.Join(agentRoot, "agents", "alpha", "inbox", "new", first.ID+".md"),
					filepath.Join(ownerRoot, "agents", thread.HumanHandle, "outbox", "sent", first.ID+".md"),
				} {
					corruptMessageCreatedForTest(t, path)
				}
			}
			secondReplyArgs := append([]string(nil), replyArgs...)
			if tc.secondTypedDecision {
				secondReplyArgs = append(secondReplyArgs, "--kind", "decision", "--labels", "done")
			}
			stdout, _, err := captureEnvOutput(t, func() error { return runReply(secondReplyArgs) })
			if tc.skippedClosing {
				if GetExitCode(err) != ExitError {
					t.Fatalf("second answer with skipped reduction exit=%d err=%v, want unverified refusal", GetExitCode(err), err)
				}
			} else {
				if GetExitCode(err) != ExitUsage {
					t.Fatalf("second answer exit=%d err=%v, want closed refusal", GetExitCode(err), err)
				}
				var report struct {
					SourceRoot string `json:"source_root"`
					Refusal    struct{ Code, Stage string }
					Outbox     struct{ Written bool }
					Delivery   struct {
						Delivered, Pending []string
						Indeterminate      string
					}
				}
				if jsonErr := json.Unmarshal([]byte(stdout), &report); jsonErr != nil {
					t.Fatalf("closed report: %v; raw=%q", jsonErr, stdout)
				}
				if report.SourceRoot != ownerRoot || report.Refusal.Code != "owner_decision_closed" || report.Refusal.Stage != "before_delivery" || report.Outbox.Written || len(report.Delivery.Delivered) != 0 || len(report.Delivery.Pending) != 0 || report.Delivery.Indeterminate != "" {
					t.Fatalf("closed report is not a pre-delivery refusal: %+v", report)
				}
			}
			if got := len(mustReadDir(t, filepath.Join(agentRoot, "agents", "alpha", "inbox", "new"))); got != 1 {
				t.Fatalf("requester deliveries = %d, want 1", got)
			}
			if got := len(mustReadDir(t, filepath.Join(ownerRoot, "agents", thread.HumanHandle, "outbox", "sent"))); got != 1 {
				t.Fatalf("owner outbox messages = %d, want 1", got)
			}
		})
	}
}

func TestReplyDecisionAnswerRefusesSkippedIndirectClosingAnswer(t *testing.T) {
	// vpkr r5 review: an invalid-created closing answer behind a known parent
	// that reaches the selected opener must keep the direct answer fail closed.
	clearSendMailboxTestEnv(t)
	root := filepath.Join(t.TempDir(), ".agent-mail")
	if err := runInit([]string{"--root", root, "--agents", "alpha,user"}); err != nil {
		t.Fatal(err)
	}
	question := runSendJSONForTest(t, "--root", root, "--me", "alpha", "--to", thread.HumanHandle,
		"--kind", "question", "--thread", "p2p/alpha__user", "--context", `{"decision":{"options":[{"label":"yes"},{"label":"no"}],"blocking":true}}`, "--body", "choose", "--json")
	parent := runSendJSONForTest(t, "--root", root, "--me", thread.HumanHandle, "--to", "alpha",
		"--kind", "status", "--notify", "passive", "--thread", "work/indirect", "--refs", question["id"].(string), "--body", "context", "--json")
	skipped := runSendJSONForTest(t, "--root", root, "--me", thread.HumanHandle, "--to", "alpha",
		"--kind", "answer", "--thread", "work/indirect", "--refs", parent["id"].(string), "--body", "indirect yes", "--json")
	for _, path := range []string{
		filepath.Join(root, "agents", "alpha", "inbox", "new", skipped["id"].(string)+".md"),
		filepath.Join(root, "agents", thread.HumanHandle, "outbox", "sent", skipped["id"].(string)+".md"),
	} {
		corruptMessageCreatedForTest(t, path)
	}
	inbox := filepath.Join(root, "agents", "alpha", "inbox", "new")
	outbox := filepath.Join(root, "agents", thread.HumanHandle, "outbox", "sent")
	beforeInbox, beforeOutbox := len(mustReadDir(t, inbox)), len(mustReadDir(t, outbox))
	_, _, err := captureEnvOutput(t, func() error {
		return runReply([]string{"--root", root, "--me", thread.HumanHandle, "--id", question["id"].(string), "--body", "yes", "--json"})
	})
	if GetExitCode(err) != ExitError {
		t.Fatalf("direct answer exit=%d err=%v, want unverified refusal", GetExitCode(err), err)
	}
	if got := len(mustReadDir(t, inbox)); got != beforeInbox {
		t.Fatalf("requester deliveries changed from %d to %d", beforeInbox, got)
	}
	if got := len(mustReadDir(t, outbox)); got != beforeOutbox {
		t.Fatalf("owner outbox changed from %d to %d", beforeOutbox, got)
	}
}

func TestDecisionReductionUncertainKeepsUnknownAndKnownIndirectLineage(t *testing.T) {
	// vpkr r5 review: a zero RawTime is an invalid-timestamp sentinel, and
	// clock skew in known ancestry must not hide an indirect selected opener.
	opener := &format.Header{ID: "opener", Thread: "p2p/alpha__user", Created: "2026-01-01T00:00:00Z"}
	entry := func(id, created string, refs ...string) thread.Entry {
		return thread.EntryFromHeader(format.Header{ID: id, Thread: "work/unrelated", Created: created, Refs: refs, Kind: format.KindAnswer})
	}
	for _, tc := range []struct {
		name    string
		entries []thread.Entry
		want    bool
	}{
		{name: "older missing lineage", entries: []thread.Entry{entry("orphan", "2000-01-01T00:00:00Z", "missing")}, want: false},
		{name: "invalid timestamp missing lineage", entries: []thread.Entry{entry("orphan", "not-a-timestamp", "missing")}, want: true},
		{name: "known indirect lineage across clock skew", entries: []thread.Entry{
			entry("child", "2026-01-02T00:00:00Z", "middle"),
			entry("middle", "2000-01-01T00:00:00Z", "grandparent"),
			entry("grandparent", "1999-01-01T00:00:00Z", "opener"),
		}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scan := thread.ScanResult{Entries: tc.entries}
			reduced := &thread.Reduction{Unresolved: []thread.Unresolved{{ID: tc.entries[0].ID}}}
			if got := decisionReductionUncertain(scan, reduced, "", opener, thread.HumanHandle); got != tc.want {
				t.Fatalf("decisionReductionUncertain() = %v, want %v", got, tc.want)
			}
		})
	}
}

func corruptMessageCreatedForTest(t *testing.T, path string) {
	t.Helper()
	rewriteMessageCreatedForTest(t, path, "not-a-timestamp")
}

func rewriteMessageCreatedForTest(t *testing.T, path, created string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	frontmatter, body, ok := bytes.Cut(raw, []byte("\n---\n"))
	if !ok || !bytes.HasPrefix(frontmatter, []byte("---json\n")) {
		t.Fatalf("message %s has invalid frontmatter", path)
	}
	var header map[string]any
	if err := json.Unmarshal(bytes.TrimPrefix(frontmatter, []byte("---json\n")), &header); err != nil {
		t.Fatalf("message %s frontmatter: %v", path, err)
	}
	header["created"] = created
	corrupted, err := json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
	updated := []byte("---json\n")
	updated = append(updated, corrupted...)
	updated = append(updated, []byte("\n---\n")...)
	updated = append(updated, body...)
	if err := os.WriteFile(path, updated, 0o600); err != nil {
		t.Fatal(err)
	}
}
