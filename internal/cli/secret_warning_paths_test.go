package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func requireSecretWarning(t *testing.T, stderr, secret, want string) {
	t.Helper()
	if strings.Contains(stderr, secret) {
		t.Fatalf("warning exposed the matched text: %q", stderr)
	}
	if !strings.Contains(stderr, want) {
		t.Fatalf("stderr = %q, want warning %q", stderr, want)
	}
}

func TestHandoffWarnsAboutSecretBody(t *testing.T) {
	root, request := handoffFixture(t)
	secret := testenv.FakeToken("ghp_", 36)
	_, stderr, err := captureEnvOutput(t, func() error {
		return runHandoff([]string{"--root", root, "--me", "bob", "--id", request, "--to", "carol", "--commit", handoffTestCommit, "--body", secret})
	})
	if err != nil {
		t.Fatalf("handoff: %v", err)
	}
	requireSecretWarning(t, stderr, secret, "warning: message body line 1 looks like a token; it is not redacted\n")
}

func TestDispatchWarnsAboutSecretBody(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead", "seat")
	secret := testenv.FakeToken("ghp_", 36)
	_, stderr, err := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"assign", "work-secret-warning", "--root", root, "--me", "lead", "--to", "seat", "--body", secret, "--tracker", "none", "--json"}, dispatchTool, syncSharedPR)
	})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	requireSecretWarning(t, stderr, secret, "warning: message body line 1 looks like a token; it is not redacted\n")
}

func TestThreadSettleWarnsAboutSecretReason(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	root, _ := buildOwnerWithdrawalFixture(t)
	secret := testenv.FakeToken("ghp_", 36)
	_, stderr, err := captureEnvOutput(t, func() error {
		return runThread([]string{"settle", "--root", root, "--me", "user", "--requester", "alpha", "--thread", "p2p/alpha__beta", "--owed-by", "beta", "--older-than", "0", "--reason", "ordinary first line\n" + secret})
	})
	if err != nil {
		t.Fatalf("thread settle: %v", err)
	}
	requireSecretWarning(t, stderr, secret, "warning: message body line 2 looks like a token; it is not redacted\n")
}

func TestInstructionResolveWarnsAboutSecretReason(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	input := writeInstructionCLICapture(t, root, "captured-secret-warning", "complete this instruction\n", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	t.Setenv(envMe, "lead")
	stdout, stderr, err := captureEnvOutput(t, func() error {
		return runInstruction([]string{"promote", "--root", root, "--assignee", "coder", input.EventID, "--json"})
	})
	if err != nil || stderr != "" {
		t.Fatalf("promote: %v; stderr=%q", err, stderr)
	}
	var promoted instructionCLIResult
	if err := json.Unmarshal([]byte(stdout), &promoted); err != nil {
		t.Fatalf("decode promotion: %v", err)
	}

	secret := testenv.FakeToken("ghp_", 36)
	t.Setenv(envMe, "coder")
	_, stderr, err = captureEnvOutput(t, func() error {
		return runInstruction([]string{"resolve", "--root", root, "--state", "deviated", "--expected", promoted.Lifecycle.CurrentID, input.EventID, "--reason", "ordinary first line\n" + secret, "--json"})
	})
	if err != nil {
		t.Fatalf("instruction resolve: %v", err)
	}
	requireSecretWarning(t, stderr, secret, "warning: message body line 2 looks like a token; it is not redacted\n")
}
