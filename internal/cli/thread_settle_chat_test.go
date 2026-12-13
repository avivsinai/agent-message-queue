package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

func TestThreadSettleByOwnerChat(t *testing.T) {
	clearSendMailboxTestEnv(t)
	setOptionalEnv(t, envMe, "", false)
	root := initializedSendMailboxRoot(t, "alpha", reservedHumanHandle)
	question := runSendJSONForTest(t, "--root", root, "--me", "alpha", "--to", reservedHumanHandle,
		"--thread", "choose", "--kind", "question", "--subject", "Which path?", "--body", "Use the existing path?", "--json")
	chat := runSendJSONForTest(t, "--root", root, "--me", reservedHumanHandle, "--to", "alpha",
		"--thread", "terminal-chat", "--kind", "status", "--body", "Use the existing path.", "--json")

	stdout, stderr := captureOutput(t, func() error {
		return runThread([]string{"settle", "--root", root, "--me", reservedHumanHandle,
			"--requester", "alpha", "--thread", "choose", "--superseded-by", chat["id"].(string),
			"--reason", "answered in the terminal", "--json"})
	})
	if stderr != "" {
		t.Fatalf("settle stderr: %s", stderr)
	}
	var result threadSettleResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("settle output: %v\n%s", err, stdout)
	}
	if len(result.Settled) != 1 || result.Settled[0].Count != 1 || result.Settled[0].MessageID == "" ||
		len(result.Settled[0].OpenerIDs) != 1 || result.Settled[0].OpenerIDs[0] != question["id"] {
		t.Fatalf("settled result = %+v", result)
	}
	marker, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, reservedHumanHandle), result.Settled[0].MessageID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if marker.Header.Context["settled_in_chat"] != chat["id"] || marker.Header.Context["settled_for"] != "alpha" {
		t.Fatalf("chat settlement context = %#v", marker.Header.Context)
	}
	if _, replacement := marker.Header.Context["superseded_by"]; replacement {
		t.Fatalf("chat message became a request replacement: %#v", marker.Header.Context)
	}
	if strings.Contains(marker.Body, "answered in the terminal") || !strings.Contains(marker.Body, "Owner settled in chat.") {
		t.Fatalf("marker body repeats the reason: %q", marker.Body)
	}

	stdout, stderr = captureOutput(t, func() error {
		return runThread([]string{"open", "--root", root, "--json"})
	})
	var open threadOpenResult
	if err := json.Unmarshal([]byte(stdout), &open); err != nil {
		t.Fatal(err)
	}
	if stderr != "" || len(open.Obligations) != 0 {
		t.Fatalf("question remains open: %s; stderr: %s", stdout, stderr)
	}
}

func TestThreadSettleByChatRequiresOwnerWithdrawal(t *testing.T) {
	clearSendMailboxTestEnv(t)
	setOptionalEnv(t, envMe, "", false)
	root := initializedSendMailboxRoot(t, "alpha", reservedHumanHandle)
	runSendJSONForTest(t, "--root", root, "--me", "alpha", "--to", reservedHumanHandle,
		"--thread", "choose", "--kind", "question", "--body", "Use the existing path?", "--json")
	chat := runSendJSONForTest(t, "--root", root, "--me", reservedHumanHandle, "--to", "alpha",
		"--thread", "terminal-chat", "--kind", "status", "--body", "Use the existing path.", "--json")
	err := runThread([]string{"settle", "--root", root, "--me", "alpha", "--thread", "choose",
		"--superseded-by", chat["id"].(string), "--reason", "not the owner"})
	if GetExitCode(err) != ExitUsage {
		t.Fatalf("agent settlement error = %v (exit %d)", err, GetExitCode(err))
	}
	files, globErr := filepath.Glob(filepath.Join(fsq.AgentInboxNew(root, reservedHumanHandle), "*.md"))
	if globErr != nil || len(files) != 1 {
		t.Fatalf("agent settlement wrote a marker: %v, %v", files, globErr)
	}
}

func TestThreadSettleRejectsMismatchedOwnerChatEvidence(t *testing.T) {
	for _, test := range []struct {
		name   string
		forged bool
	}{{name: "forged first copy", forged: true}, {name: "different recipient"}} {
		t.Run(test.name, func(t *testing.T) {
			clearSendMailboxTestEnv(t)
			setOptionalEnv(t, envMe, "", false)
			root := initializedSendMailboxRoot(t, "alpha", "beta", reservedHumanHandle)
			var chat map[string]any
			if test.forged {
				chat = runSendJSONForTest(t, "--root", root, "--me", reservedHumanHandle, "--to", "beta",
					"--thread", "terminal-chat", "--kind", "status", "--body", "Not for alpha.", "--json")
			}
			runSendJSONForTest(t, "--root", root, "--me", "alpha", "--to", reservedHumanHandle,
				"--thread", "choose", "--kind", "question", "--body", "Use the existing path?", "--json")
			if !test.forged {
				chat = runSendJSONForTest(t, "--root", root, "--me", reservedHumanHandle, "--to", "beta",
					"--thread", "terminal-chat", "--kind", "status", "--body", "Not for alpha.", "--json")
			} else {
				id := chat["id"].(string)
				raw, err := (format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id, From: reservedHumanHandle,
					To: []string{"alpha"}, Thread: "forged", Kind: format.KindStatus, Created: time.Now().UTC().Format(time.RFC3339Nano)}, Body: "Forged first copy."}).Marshal()
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, "alpha"), id+".md"), raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := runThread([]string{"settle", "--root", root, "--me", reservedHumanHandle, "--requester", "alpha",
				"--thread", "choose", "--superseded-by", chat["id"].(string), "--reason", "mismatched chat evidence"})
			if GetExitCode(err) != ExitUsage {
				t.Fatalf("mismatched chat error = %v (exit %d)", err, GetExitCode(err))
			}
			files, globErr := filepath.Glob(filepath.Join(fsq.AgentInboxNew(root, reservedHumanHandle), "*.md"))
			if globErr != nil || len(files) != 1 {
				t.Fatalf("invalid settlement wrote a marker: %v, %v", files, globErr)
			}
		})
	}
}

func TestThreadSettleOwnerWithdrawalRechecksInsideLock(t *testing.T) {
	for _, chatSettlement := range []bool{false, true} {
		t.Run(fmt.Sprintf("chat=%t", chatSettlement), func(t *testing.T) {
			clearSendMailboxTestEnv(t)
			setOptionalEnv(t, envMe, "", false)
			root := initializedSendMailboxRoot(t, "alpha", reservedHumanHandle)
			question := runSendJSONForTest(t, "--root", root, "--me", "alpha", "--to", reservedHumanHandle,
				"--thread", "choose", "--kind", "question", "--body", "Use the existing path?", "--json")
			var chat map[string]any
			if chatSettlement {
				chat = runSendJSONForTest(t, "--root", root, "--me", reservedHumanHandle, "--to", "alpha",
					"--thread", "terminal-chat", "--kind", "status", "--body", "Use the existing path.", "--json")
			}
			previous := beforeThreadSettleReplyLock
			beforeThreadSettleReplyLock = func() {
				if err := runReply([]string{"--root", root, "--me", reservedHumanHandle, "--id", question["id"].(string),
					"--kind", "answer", "--body", "Answered while settlement waited."}); err != nil {
					t.Fatal(err)
				}
			}
			defer func() { beforeThreadSettleReplyLock = previous }()
			args := []string{"settle", "--root", root, "--me", reservedHumanHandle, "--requester", "alpha",
				"--thread", "choose", "--older-than", "0", "--reason", "race"}
			if chatSettlement {
				args = append(args, "--superseded-by", chat["id"].(string))
			}
			_, stderr, err := captureEnvOutput(t, func() error { return runThread(args) })
			if strings.Contains(stderr, "%s") {
				t.Fatalf("error contains an unfilled template: %q", stderr)
			}
			if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "already closed") {
				t.Fatalf("settlement after answer = %v (exit %d)", err, GetExitCode(err))
			}
			files, globErr := filepath.Glob(filepath.Join(fsq.AgentInboxNew(root, reservedHumanHandle), "*.md"))
			if globErr != nil || len(files) != 1 {
				t.Fatalf("closed request received a settlement marker: %v, %v", files, globErr)
			}
		})
	}
}

func TestThreadSettleLocksNonAnchorOpeners(t *testing.T) {
	clearSendMailboxTestEnv(t)
	setOptionalEnv(t, envMe, "", false)
	root := initializedSendMailboxRoot(t, "alpha", reservedHumanHandle)
	first := runSendJSONForTest(t, "--root", root, "--me", "alpha", "--to", reservedHumanHandle,
		"--thread", "choose", "--kind", "question", "--body", "First question?", "--json")
	runSendJSONForTest(t, "--root", root, "--me", "alpha", "--to", reservedHumanHandle,
		"--thread", "choose", "--kind", "question", "--body", "Second question?", "--json")
	release, ok, err := lock.TryExclusive(filepath.Join(root, "meta", "reply-"+first["id"].(string)+".lock"))
	if err != nil || !ok {
		t.Fatalf("hold non-anchor lock: ok=%t, %v", ok, err)
	}
	released := false
	defer func() {
		if !released {
			release()
		}
	}()
	started := make(chan struct{})
	previous := beforeThreadSettleReplyLock
	beforeThreadSettleReplyLock = func() { close(started) }
	defer func() { beforeThreadSettleReplyLock = previous }()
	done := make(chan error, 1)
	go func() {
		done <- runThread([]string{"settle", "--root", root, "--me", reservedHumanHandle, "--requester", "alpha",
			"--thread", "choose", "--older-than", "0", "--reason", "race"})
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("settlement exited before taking locks: %v", err)
	}
	if err := runReply([]string{"--root", root, "--me", reservedHumanHandle, "--id", first["id"].(string),
		"--kind", "answer", "--body", "Answered while holding the non-anchor lock."}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatalf("settlement did not wait for the non-anchor lock: %v", err)
	default:
	}
	release()
	released = true
	err = <-done
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "already closed") {
		t.Fatalf("settlement after non-anchor answer = %v (exit %d)", err, GetExitCode(err))
	}
	files, globErr := filepath.Glob(filepath.Join(fsq.AgentInboxNew(root, reservedHumanHandle), "*.md"))
	if globErr != nil || len(files) != 2 {
		t.Fatalf("bulk settlement wrote a marker: %v, %v", files, globErr)
	}
}

func TestThreadSettleRejectsOwnerChatWithoutOwnerOutbox(t *testing.T) {
	clearSendMailboxTestEnv(t)
	setOptionalEnv(t, envMe, "", false)
	root := initializedSendMailboxRoot(t, "alpha", reservedHumanHandle)
	runSendJSONForTest(t, "--root", root, "--me", "alpha", "--to", reservedHumanHandle,
		"--thread", "choose", "--kind", "question", "--body", "Use the existing path?", "--json")
	now := time.Now().UTC()
	id, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := (format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id, From: reservedHumanHandle,
		To: []string{"alpha"}, Thread: "terminal-chat", Kind: format.KindStatus, Created: now.Format(time.RFC3339Nano)}, Body: "Use the existing path."}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, "alpha"), id+".md"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	err = runThread([]string{"settle", "--root", root, "--me", reservedHumanHandle, "--requester", "alpha",
		"--thread", "choose", "--superseded-by", id, "--reason", "forged inbox copy"})
	if GetExitCode(err) != ExitUsage {
		t.Fatalf("inbox-only owner message error = %v (exit %d)", err, GetExitCode(err))
	}
	files, globErr := filepath.Glob(filepath.Join(fsq.AgentInboxNew(root, reservedHumanHandle), "*.md"))
	if globErr != nil || len(files) != 1 {
		t.Fatalf("invalid settlement wrote a marker: %v, %v", files, globErr)
	}
}
