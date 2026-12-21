package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/dispatch"
)

func dispatchWithTools(args []string, run func([]string) ([]byte, error), syncPR func(dispatch.DispatchPR) error) error {
	readOrigin := func() (string, error) {
		raw, err := run([]string{"git", "remote", "get-url", "origin"})
		return string(raw), err
	}
	return dispatchWithOrigin(args, run, readOrigin, syncPR)
}

var (
	testBoardBinOnce sync.Once
	testBoardBinDir  string
	testBoardBinErr  error
)

func useTestBoardCompanion(t *testing.T) {
	t.Helper()
	testBoardBinOnce.Do(func() {
		repo, err := cliTestRepoRoot()
		if err != nil {
			testBoardBinErr = err
			return
		}
		dir, err := os.MkdirTemp(cliSecureTempRoot, "amq-board-bin-")
		if err != nil {
			testBoardBinErr = err
			return
		}
		name := "amq-board"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		bin := filepath.Join(dir, name)
		cmd := exec.Command("go", "build", "-o", bin, "./cmd/amq-board")
		cmd.Dir = repo
		cmd.Env = cliTestBuildEnv
		if out, err := cmd.CombinedOutput(); err != nil {
			testBoardBinErr = errors.New(string(out))
			return
		}
		testBoardBinDir = dir
	})
	if testBoardBinErr != nil {
		t.Fatalf("build amq-board companion: %v", testBoardBinErr)
	}
	t.Setenv("PATH", testBoardBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestBoardCompanionMissingRefusesWithExit6(t *testing.T) {
	t.Setenv("PATH", "")
	_, err := execQueryReviewerCapacity(t.TempDir(), "")
	if err == nil {
		t.Fatal("expected refusal when amq-board is absent from sibling dir and PATH")
	}
	if code := GetExitCode(err); code != ExitActionRequired {
		t.Fatalf("exit code = %d, want %d (err=%v)", code, ExitActionRequired, err)
	}
	if !strings.Contains(err.Error(), "amq upgrade --all") {
		t.Fatalf("refusal %q does not name amq upgrade --all", err.Error())
	}
}

func TestBoardQueryContractClassification(t *testing.T) {
	t.Run("missing schema refuses with exit 6", func(t *testing.T) {
		var resp boardcontract.StaleSettledResponse
		err := decodeBoardQueryJSON("stale-settled", []byte(`{"candidates":[]}`), false, &resp, func() string { return resp.Schema })
		if code := GetExitCode(err); code != ExitActionRequired || !strings.Contains(err.Error(), "amq upgrade --all") {
			t.Fatalf("err = %v (exit %d), want exit 6 naming amq upgrade --all", err, code)
		}
	})
	t.Run("wrong schema refuses with exit 6", func(t *testing.T) {
		var resp boardcontract.ReviewerCapacityResponse
		err := decodeBoardQueryJSON("reviewer-capacity", []byte(`{"schema":"amq/board-query/v99"}`), false, &resp, func() string { return resp.Schema })
		if code := GetExitCode(err); code != ExitActionRequired || !strings.Contains(err.Error(), "amq upgrade --all") {
			t.Fatalf("err = %v (exit %d), want exit 6 naming amq upgrade --all", err, code)
		}
	})
	t.Run("overflow refuses with exit 6", func(t *testing.T) {
		var resp boardcontract.ReviewModelsResponse
		err := decodeBoardQueryJSON("review-models", []byte(`{}`), true, &resp, func() string { return resp.Schema })
		if code := GetExitCode(err); code != ExitActionRequired {
			t.Fatalf("err = %v (exit %d), want exit 6", err, code)
		}
	})
	t.Run("deadline formats typed timeout", func(t *testing.T) {
		err := classifyBoardQueryError("reviewer-capacity", 10*time.Second, context.DeadlineExceeded, errors.New("signal: killed"), "")
		want := "amq-board query reviewer-capacity did not finish within 10s"
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})
	t.Run("stderr is tty-sanitized", func(t *testing.T) {
		err := classifyBoardQueryError("stale-settled", 10*time.Second, nil, errors.New("exit 1"), "bad\x1b]0;owned\x07output")
		if err == nil || strings.Contains(err.Error(), "\x1b") {
			t.Fatalf("err = %q still contains escape sequence", err)
		}
	})
}
