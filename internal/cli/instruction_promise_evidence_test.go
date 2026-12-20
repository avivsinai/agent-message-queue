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
	args := []string{"promise", "evidence", "--root", root, "--me", "user", "--repo", repo, "--base", "main", "--json"}
	args = append(args, extra...)
	stdout, _, err := captureEnvOutput(t, func() error { return runInstruction(args) })
	var rows []deliveryEvidenceTestRow
	if err == nil {
		err = json.Unmarshal([]byte(stdout), &rows)
	}
	return rows, err
}

func TestInstructionPromiseEvidenceProposesLandedCommit(t *testing.T) {
	t.Setenv("AM_ME", "")
	root, id, _ := seedInstructionPromiseCLI(t)
	repo := newDeliveryEvidenceRepo(t)
	delivered := commitDeliveryEvidence(t, repo, "feat: deliver promise", id)

	runDeliveryEvidenceGit(t, repo, "checkout", "--quiet", "-b", "unreachable")
	commitDeliveryEvidence(t, repo, "feat: unreachable", id)
	runDeliveryEvidenceGit(t, repo, "checkout", "--quiet", "main")
	runDeliveryEvidenceGit(t, repo, "checkout", "--quiet", "-b", "merge-side")
	commitDeliveryEvidence(t, repo, "side change", "")
	runDeliveryEvidenceGit(t, repo, "checkout", "--quiet", "main")
	commitDeliveryEvidence(t, repo, "main change", "")
	runDeliveryEvidenceGit(t, repo, "merge", "--quiet", "--no-ff", "merge-side", "-m", "merge delivery\n\nDelivers: "+id)
	commitDeliveryEvidence(t, repo, "Revert \"feat: deliver promise\"", id)
	commitDeliveryEvidence(t, repo, "feat: another instruction", "not-"+id)

	rows, err := runDeliveryEvidenceList(t, root, repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].InstructionID != id || rows[0].Promise == nil || *rows[0].Promise != 1 ||
		rows[0].State != "close" || rows[0].Commit != delivered || rows[0].Subject != "feat: deliver promise" ||
		!strings.Contains(rows[0].Proof, delivered[:12]) {
		t.Fatalf("evidence rows = %#v", rows)
	}
	if _, err := runDeliveryEvidenceList(t, root, repo, "--max-commits", "1"); err == nil || !strings.Contains(err.Error(), "commit limit") {
		t.Fatalf("commit limit error = %v", err)
	}
	if _, err := runDeliveryEvidenceList(t, root, filepath.Join(repo, "missing")); err == nil || !strings.Contains(err.Error(), "repository") {
		t.Fatalf("missing repository error = %v", err)
	}
	if _, err := runDeliveryEvidenceList(t, root, repo, "--base", "missing"); err == nil || !strings.Contains(err.Error(), "base") {
		t.Fatalf("missing base error = %v", err)
	}

	// Review finding: a real later revert has no Delivers trailer, so subject
	// filtering alone must not leave the original delivery eligible.
	runDeliveryEvidenceGit(t, repo, "-c", "maintenance.auto=false", "revert", "--no-edit", delivered)
	if rows, err := runDeliveryEvidenceList(t, root, repo); err != nil || len(rows) != 0 {
		t.Fatalf("evidence after later revert = %#v, %v", rows, err)
	}

	// Review finding: the shared Git output bound needs an actionable usage
	// error instead of an unrelated repository-not-found error.
	largeMessage := filepath.Join(repo, "large-message.txt")
	if err := os.WriteFile(largeMessage, []byte(strings.Repeat("x", 2<<20)+"\n\nbody\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runDeliveryEvidenceGit(t, repo, "-c", "maintenance.auto=false", "commit", "--quiet", "--allow-empty", "-F", largeMessage)
	if _, err := runDeliveryEvidenceList(t, root, repo); err == nil || !strings.Contains(err.Error(), "Git output limit") ||
		!strings.Contains(err.Error(), "narrow --days") {
		t.Fatalf("Git output limit error = %v", err)
	}

	// Review finding: a Git lookup failure is not proof that the repository
	// is missing and must retain its original diagnostic.
	t.Setenv("PATH", filepath.Join(repo, "missing-bin"))
	_, err = runDeliveryEvidenceList(t, root, repo)
	if err == nil || !strings.Contains(err.Error(), "executable file not found") || strings.Contains(err.Error(), "not a Git repository") {
		t.Fatalf("Git lookup error = %v", err)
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

func TestInstructionPromiseCloseRevalidatesDelivery(t *testing.T) {
	t.Setenv("AM_ME", "")
	root, id, current := seedInstructionPromiseCLI(t)
	repo := newDeliveryEvidenceRepo(t)
	sha := commitDeliveryEvidence(t, repo, "feat: exact delivery", id)
	// Review finding: PR #2794 review found explicit default-valued
	// --repo/--base flags bypassed the --delivers requirement.
	for _, extra := range [][]string{{"--repo", repo}, {"--base", "other"}, {"--repo", ".", "--base", "main"}} {
		args := []string{"promise", "close", "--root", root, "--me", "lead", "--expected", current,
			"--reason", "manual proof", "--json", id, "1"}
		if _, _, err := captureEnvOutput(t, func() error { return runInstruction(append(args, extra...)) }); err == nil ||
			!strings.Contains(err.Error(), "--repo and --base require --delivers") {
			t.Fatalf("flags without --delivers (%v) = %v", extra, err)
		}
	}
	stdout, stderr, err := captureEnvOutput(t, func() error {
		return runInstruction([]string{"promise", "close", "--root", root, "--me", "lead", "--expected", current,
			"--repo", repo, "--base", "main", "--delivers", sha, "--json", id, "1"})
	})
	if err != nil {
		t.Fatalf("close: %v\n%s", err, stderr)
	}
	var result instructionMutationResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatal(err)
	}
	if result.Operation != instruction.ActionPromiseClose || len(result.Lifecycle.Promises) != 1 ||
		result.Lifecycle.Promises[0].State != instruction.PromiseStateDone ||
		!strings.Contains(result.Lifecycle.Promises[0].CloseReason, sha[:12]) ||
		!strings.Contains(result.Lifecycle.Promises[0].CloseReason, "feat: exact delivery") {
		t.Fatalf("close result = %#v", result.Lifecycle.Promises)
	}
	if result.Lifecycle.State != instruction.StateOpen {
		t.Fatalf("closing a promise resolved the instruction: %q", result.Lifecycle.State)
	}
}

type deliveryCloseFixture struct {
	root, id, current, repo, valid string
	commits                        map[string]string
}

func newDeliveryCloseFixture(t *testing.T) deliveryCloseFixture {
	t.Helper()
	root, id, current := seedInstructionPromiseCLI(t)
	repo := newDeliveryEvidenceRepo(t)
	valid := commitDeliveryEvidence(t, repo, "feat: exact delivery", id)
	runDeliveryEvidenceGit(t, repo, "checkout", "--quiet", "-b", "unreachable")
	unreachable := commitDeliveryEvidence(t, repo, "feat: unreachable delivery", id)
	runDeliveryEvidenceGit(t, repo, "checkout", "--quiet", "main")
	runDeliveryEvidenceGit(t, repo, "checkout", "--quiet", "-b", "merge-side")
	commitDeliveryEvidence(t, repo, "side change", "")
	runDeliveryEvidenceGit(t, repo, "checkout", "--quiet", "main")
	commitDeliveryEvidence(t, repo, "main change", "")
	runDeliveryEvidenceGit(t, repo, "merge", "--quiet", "--no-ff", "merge-side", "-m", "merge delivery\n\nDelivers: "+id)
	merge := runDeliveryEvidenceGit(t, repo, "rev-parse", "HEAD")
	revert := commitDeliveryEvidence(t, repo, "Revert \"feat: exact delivery\"", id)
	wrongTrailer := commitDeliveryEvidence(t, repo, "feat: wrong delivery", "not-"+id)
	return deliveryCloseFixture{root: root, id: id, current: current, repo: repo, valid: valid,
		commits: map[string]string{"unreachable": unreachable, "merge": merge, "revert": revert, "wrong trailer": wrongTrailer}}
}

func assertDeliveryCloseRefusal(t *testing.T, fixture deliveryCloseFixture, expected, number, sha, want string) {
	t.Helper()
	_, before, err := instruction.Project(openInstructionTestRoot(t, fixture.root), "", fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = captureEnvOutput(t, func() error {
		return runInstruction([]string{"promise", "close", "--root", fixture.root, "--me", "lead", "--expected", expected,
			"--repo", fixture.repo, "--base", "main", "--delivers", sha, "--json", fixture.id, number})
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

// Review finding: PR #2794 review found the combined real-Git close test
// exceeded five seconds. These focused parents keep each setup within budget.
func TestInstructionPromiseCloseRefusesInvalidDelivery(t *testing.T) {
	t.Setenv("AM_ME", "")
	fixture := newDeliveryCloseFixture(t)
	refusals := map[string]string{
		"stale expected ID": "stale", "wrong promise": "exactly one open promise", "unreachable": "not reachable",
		"merge": "is a merge", "revert": "is a merge, a revert", "wrong trailer": "no exact Delivers trailer",
	}
	for _, kind := range []string{"stale expected ID", "wrong promise", "unreachable", "merge", "revert", "wrong trailer"} {
		t.Run(kind, func(t *testing.T) {
			expected, number, sha := fixture.current, "1", fixture.valid
			switch kind {
			case "stale expected ID":
				expected = "stale-id"
			case "wrong promise":
				number = "2"
			default:
				sha = fixture.commits[kind]
			}
			assertDeliveryCloseRefusal(t, fixture, expected, number, sha, refusals[kind])
		})
	}
}

func TestInstructionPromiseCloseRejectsLaterRevertAndPromiseChoice(t *testing.T) {
	t.Setenv("AM_ME", "")
	fixture := newDeliveryCloseFixture(t)
	// Review finding: close must detect a later real revert even though Git
	// does not copy the original Delivers trailer.
	runDeliveryEvidenceGit(t, fixture.repo, "-c", "maintenance.auto=false", "revert", "--no-edit", fixture.valid)
	assertDeliveryCloseRefusal(t, fixture, fixture.current, "1", fixture.valid, "was reverted")

	reland := commitDeliveryEvidence(t, fixture.repo, "feat: re-land delivery", fixture.id)
	stdout, _, err := captureEnvOutput(t, func() error {
		return runInstruction([]string{"promise", "add", "--root", fixture.root, "--me", "lead", "--expected", fixture.current,
			"--json", fixture.id, "--text", "second result", "--due", "2026-12-17T18:00:00Z"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var added instructionMutationResult
	if err := json.Unmarshal([]byte(stdout), &added); err != nil {
		t.Fatal(err)
	}
	assertDeliveryCloseRefusal(t, fixture, added.ActionID, "1", reland, "exactly one open promise")
}
