package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

var deliveryEvidenceFileSeq atomic.Uint64

type deliveryEvidenceTestRow struct {
	InstructionID string `json:"instruction_id"`
	Promise       *int   `json:"promise"`
	State         string `json:"state"`
	Commit        string `json:"commit"`
	Subject       string `json:"subject"`
	Proof         string `json:"proof"`
	Reason        string `json:"reason"`
}

func runDeliveryEvidenceGit(t *testing.T, repo string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("git %v exceeded 30 seconds", args)
	}
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newDeliveryEvidenceRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	runDeliveryEvidenceGit(t, repo, "init", "--quiet", "--initial-branch=main")
	runDeliveryEvidenceGit(t, repo, "config", "user.name", "Delivery Test")
	runDeliveryEvidenceGit(t, repo, "config", "user.email", "delivery@example.invalid")
	commitDeliveryEvidence(t, repo, "base", "base")
	return repo
}

func commitDeliveryEvidence(t *testing.T, repo, subject, trailer string) string {
	t.Helper()
	name := fmt.Sprintf("file-%d", deliveryEvidenceFileSeq.Add(1))
	if err := os.WriteFile(filepath.Join(repo, name), []byte(subject), 0o600); err != nil {
		t.Fatal(err)
	}
	runDeliveryEvidenceGit(t, repo, "add", "--", name)
	message := subject
	if trailer != "" {
		message += "\n\nDelivers: " + trailer + "\n"
	}
	runDeliveryEvidenceGit(t, repo, "-c", "maintenance.auto=false", "commit", "--quiet", "-m", message)
	return runDeliveryEvidenceGit(t, repo, "rev-parse", "HEAD")
}

func runDeliveryEvidenceList(t *testing.T, root, repo string, extra ...string) ([]deliveryEvidenceTestRow, error) {
	t.Helper()
	args := []string{"promise", "evidence", "--root", root, "--me", "user", "--base", "main", "--json"}
	if repo != "" {
		args = append(args, "--repo", repo)
	}
	args = append(args, extra...)
	stdout, _, err := captureEnvOutput(t, func() error { return runInstruction(args) })
	var rows []deliveryEvidenceTestRow
	if err == nil {
		err = json.Unmarshal([]byte(stdout), &rows)
	}
	return rows, err
}

func seedAdditionalDeliveryPromise(t *testing.T, root, eventID string) (string, string) {
	t.Helper()
	input := writeInstructionCLICapture(t, root, eventID, "deliver another instruction\n", time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC))
	stdout, stderr := captureOutput(t, func() error {
		return runInstruction([]string{"promote", "--root", root, "--me", "lead", "--assignee", "lead", input.EventID, "--json"})
	})
	if stderr != "" {
		t.Fatal(stderr)
	}
	var promoted instructionMutationResult
	if err := json.Unmarshal([]byte(stdout), &promoted); err != nil {
		t.Fatal(err)
	}
	actionID := promoted.ActionID + "-promise-add"
	created, err := time.Parse(time.RFC3339Nano, promoted.Lifecycle.PromotedAt)
	if err != nil {
		t.Fatal(err)
	}
	writeInstructionPromiseRecord(t, root, actionID, created.Add(time.Nanosecond), []string{input.EventID, promoted.ActionID},
		map[string]any{"schema": instruction.LifecycleSchema, "operation": instruction.ActionPromiseAdd, "actor": "lead", "channel": instruction.ChannelAgentSession,
			"instruction_id": input.EventID, "expected_id": promoted.ActionID, "promise": 1, "due": "2026-12-16T18:00:00Z"}, "deliver another result")
	return input.EventID, actionID
}

func TestInstructionPromiseEvidenceProposesLandedCommit(t *testing.T) {
	t.Setenv("AM_ME", "")
	root, id, _ := seedInstructionPromiseCLI(t)
	repo := newDeliveryEvidenceRepo(t)
	delivered := commitDeliveryEvidence(t, repo, "feat: standing delivery", id)
	runDeliveryEvidenceGit(t, repo, "checkout", "--quiet", "-b", "merge-side")
	commitDeliveryEvidence(t, repo, "side change", "")
	runDeliveryEvidenceGit(t, repo, "checkout", "--quiet", "main")
	commitDeliveryEvidence(t, repo, "main change", "")
	runDeliveryEvidenceGit(t, repo, "merge", "--quiet", "--no-ff", "merge-side", "-m", "merge delivery\n\nDelivers: "+id)

	t.Chdir(repo)
	// Review finding: PR 2794 review B1 found the documented default --repo .
	// failed before the workspace resolved it to an absolute path.
	rows, err := runDeliveryEvidenceList(t, root, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].InstructionID != id || rows[0].Promise == nil || *rows[0].Promise != 1 ||
		rows[0].State != "close" || rows[0].Commit != delivered || rows[0].Subject != "feat: standing delivery" ||
		!strings.Contains(rows[0].Proof, delivered) || !strings.Contains(rows[0].Proof, "on main") {
		t.Fatalf("evidence rows = %#v", rows)
	}

	// A later real revert of the older commit withdraws its proposal too.
	runDeliveryEvidenceGit(t, repo, "-c", "maintenance.auto=false", "revert", "--no-edit", delivered)
	if rows, err := runDeliveryEvidenceList(t, root, ""); err != nil || len(rows) != 0 {
		t.Fatalf("evidence after later reverts = %#v, %v", rows, err)
	}

	// Review finding: the shared Git output bound needs an actionable usage
	// error instead of an unrelated repository-not-found error.
	largeMessage := filepath.Join(repo, "large-message.txt")
	if err := os.WriteFile(largeMessage, []byte(strings.Repeat("x", 2<<20)+"\n\nbody\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runDeliveryEvidenceGit(t, repo, "-c", "maintenance.auto=false", "commit", "--quiet", "--allow-empty", "-F", largeMessage)
	if _, err := runDeliveryEvidenceList(t, root, ""); err == nil || !strings.Contains(err.Error(), "read bound") ||
		!strings.Contains(err.Error(), "narrow --days") {
		t.Fatalf("Git output limit error = %v", err)
	}

	// Review finding: a Git lookup failure is not proof that the repository
	// is missing and must retain its original diagnostic.
	t.Setenv("PATH", filepath.Join(repo, "missing-bin"))
	_, err = runDeliveryEvidenceList(t, root, "")
	if err == nil || !strings.Contains(err.Error(), "executable file not found") || strings.Contains(err.Error(), "not available") {
		t.Fatalf("Git lookup error = %v", err)
	}
}

func TestInstructionPromiseEvidenceKeepsOlderStandingDelivery(t *testing.T) {
	t.Setenv("AM_ME", "")
	root, id, _ := seedInstructionPromiseCLI(t)
	repo := newDeliveryEvidenceRepo(t)
	older := commitDeliveryEvidence(t, repo, "feat: standing delivery", id)
	newer := commitDeliveryEvidence(t, repo, "feat: later reverted delivery", id)
	runDeliveryEvidenceGit(t, repo, "-c", "maintenance.auto=false", "revert", "--no-edit", newer)
	rows, err := runDeliveryEvidenceList(t, root, repo)
	if err != nil {
		t.Fatal(err)
	}
	// Review finding: PR 2794 review S2 found a reverted newer delivery hid an
	// older standing delivery because the instruction was marked seen too soon.
	if len(rows) != 1 || rows[0].Commit != older || rows[0].InstructionID != id {
		t.Fatalf("standing delivery after newer revert = %#v", rows)
	}
}

func TestInstructionPromiseEvidenceLeavesPromiseChoiceOpen(t *testing.T) {
	t.Setenv("AM_ME", "")
	root, id, current := seedInstructionPromiseCLI(t)
	if _, stderr, err := captureEnvOutput(t, func() error {
		return runInstruction([]string{"promise", "add", "--root", root, "--me", "lead", "--expected", current, "--json", id,
			"--text", "second result", "--due", "2026-12-17T18:00:00Z"})
	}); err != nil {
		t.Fatalf("add second promise: %v\n%s", err, stderr)
	}
	repo := newDeliveryEvidenceRepo(t)
	commitDeliveryEvidence(t, repo, "feat: ambiguous promise", id)
	rows, err := runDeliveryEvidenceList(t, root, repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].State != "review" || rows[0].Promise != nil || rows[0].Reason != "2 open promises" {
		t.Fatalf("ambiguous evidence = %#v", rows)
	}
	_, lifecycle, err := instruction.Project(openInstructionTestRoot(t, root), "", id)
	if err != nil || lifecycle.Promises[0].State != instruction.PromiseStateOpen || lifecycle.Promises[1].State != instruction.PromiseStateOpen {
		t.Fatalf("evidence changed promises: %#v, %v", lifecycle.Promises, err)
	}
}

func TestInstructionPromiseEvidenceReadsAllDeliveryTrailers(t *testing.T) {
	t.Setenv("AM_ME", "")
	root, first, _ := seedInstructionPromiseCLI(t)
	second, _ := seedAdditionalDeliveryPromise(t, root, "captured-second")
	repo := newDeliveryEvidenceRepo(t)
	sha := commitDeliveryEvidence(t, repo, "feat: two instructions", first+"\nDelivers: "+second)
	rows, err := runDeliveryEvidenceList(t, root, repo)
	if err != nil {
		t.Fatal(err)
	}
	// Review finding: PR 2794 review S1 found evidence stopped after the first
	// matching trailer although close accepted either instruction trailer.
	if len(rows) != 2 {
		t.Fatalf("multi-trailer evidence = %#v", rows)
	}
	ids := map[string]string{rows[0].InstructionID: rows[0].Commit, rows[1].InstructionID: rows[1].Commit}
	if len(ids) != 2 || ids[first] != sha || ids[second] != sha {
		t.Fatalf("multi-trailer IDs = %#v", ids)
	}
}

func TestInstructionPromiseCloseRevalidatesDelivery(t *testing.T) {
	t.Setenv("AM_ME", "")
	root, id, current := seedInstructionPromiseCLI(t)
	repo := newDeliveryEvidenceRepo(t)
	sha := commitDeliveryEvidence(t, repo, "feat: exact delivery", id)
	// Review finding: PR 2794 review B2 found explicit default-valued
	// --repo/--base flags bypassed the --delivers requirement.
	for _, extra := range [][]string{{"--repo", repo}, {"--base", "other"}, {"--repo", ".", "--base", "main"}} {
		args := []string{"promise", "close", "--root", root, "--me", "lead", "--expected", current,
			"--reason", "manual proof", "--json", id, "1"}
		if _, _, err := captureEnvOutput(t, func() error { return runInstruction(append(args, extra...)) }); err == nil ||
			!strings.Contains(err.Error(), "--repo and --base require --delivers") {
			t.Fatalf("flags without --delivers (%v) = %v", extra, err)
		}
	}
	t.Chdir(repo)
	stdout, stderr, err := captureEnvOutput(t, func() error {
		return runInstruction([]string{"promise", "close", "--root", root, "--me", "lead", "--expected", current,
			"--base", "main", "--delivers", sha, "--json", id, "1"})
	})
	if err != nil {
		t.Fatalf("close with default --repo: %v\n%s", err, stderr)
	}
	var result instructionMutationResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatal(err)
	}
	if result.Operation != instruction.ActionPromiseClose || len(result.Lifecycle.Promises) != 1 ||
		result.Lifecycle.Promises[0].State != instruction.PromiseStateDone ||
		!strings.Contains(result.Lifecycle.Promises[0].CloseReason, sha) ||
		!strings.Contains(result.Lifecycle.Promises[0].CloseReason, "on main") ||
		!strings.Contains(result.Lifecycle.Promises[0].CloseReason, "feat: exact delivery") {
		t.Fatalf("close result = %#v", result.Lifecycle.Promises)
	}
	if result.Lifecycle.State != instruction.StateOpen {
		t.Fatalf("closing a promise resolved the instruction: %q", result.Lifecycle.State)
	}
}

type deliveryCloseFixture struct {
	root, id, current, repo, valid string
}

func newDeliveryCloseFixture(t *testing.T) deliveryCloseFixture {
	t.Helper()
	root, id, current := seedInstructionPromiseCLI(t)
	repo := newDeliveryEvidenceRepo(t)
	valid := commitDeliveryEvidence(t, repo, "feat: exact delivery", id)
	return deliveryCloseFixture{root: root, id: id, current: current, repo: repo, valid: valid}
}

func assertDeliveryCloseRefusal(t *testing.T, fixture deliveryCloseFixture, sha, want string) {
	t.Helper()
	_, before, err := instruction.Project(openInstructionTestRoot(t, fixture.root), "", fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = captureEnvOutput(t, func() error {
		return runInstruction([]string{"promise", "close", "--root", fixture.root, "--me", "lead", "--expected", fixture.current,
			"--repo", fixture.repo, "--base", "main", "--delivers", sha, "--json", fixture.id, "1"})
	})
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("invalid delivery close error = %v, want %q", err, want)
	}
	_, lifecycle, err := instruction.Project(openInstructionTestRoot(t, fixture.root), "", fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	if lifecycle.CurrentID != before.CurrentID {
		t.Fatalf("invalid close advanced lifecycle from %q to %q", before.CurrentID, lifecycle.CurrentID)
	}
	for _, promise := range lifecycle.Promises {
		if promise.State != instruction.PromiseStateOpen {
			t.Fatalf("invalid close changed promise: %#v", promise)
		}
	}
}

func TestInstructionPromiseCloseRefusesMergeCommit(t *testing.T) {
	t.Setenv("AM_ME", "")
	fixture := newDeliveryCloseFixture(t)
	runDeliveryEvidenceGit(t, fixture.repo, "checkout", "--quiet", "-b", "merge-side")
	commitDeliveryEvidence(t, fixture.repo, "side change", "")
	runDeliveryEvidenceGit(t, fixture.repo, "checkout", "--quiet", "main")
	commitDeliveryEvidence(t, fixture.repo, "main change", "")
	runDeliveryEvidenceGit(t, fixture.repo, "merge", "--quiet", "--no-ff", "merge-side", "-m", "merge delivery\n\nDelivers: "+fixture.id)
	merge := runDeliveryEvidenceGit(t, fixture.repo, "rev-parse", "HEAD")
	assertDeliveryCloseRefusal(t, fixture, merge, "is a merge")
}

func TestInstructionPromiseCloseRejectsLaterRevert(t *testing.T) {
	t.Setenv("AM_ME", "")
	fixture := newDeliveryCloseFixture(t)
	// Review finding: close must detect a later real revert even though Git
	// does not copy the original Delivers trailer.
	runDeliveryEvidenceGit(t, fixture.repo, "-c", "maintenance.auto=false", "revert", "--no-edit", fixture.valid)
	assertDeliveryCloseRefusal(t, fixture, fixture.valid, "was reverted")
}
