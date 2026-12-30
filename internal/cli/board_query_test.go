package cli

import (
	"context"
	"errors"
	"io/fs"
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
	return dispatchWithOrigin(args, run, run, readOrigin, syncPR)
}

var (
	testBoardBinOnce sync.Once
	testBoardBinDir  string
	testBoardBinErr  error
)

func useTestBoardCompanion(t *testing.T) {
	t.Helper()
	testBoardBinOnce.Do(func() {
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
		buildSharedTestBinary(t, bin, "./cmd/amq-board", &testBoardBinErr)
		if testBoardBinErr == nil {
			testBoardBinDir = dir
		}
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
	if !strings.Contains(err.Error(), boardMissingHint) {
		t.Fatalf("refusal %q does not name %q", err.Error(), boardMissingHint)
	}
}

// PR #2827 r2 finding 6: a symlinked amq executable must find its companion
// beside the resolved binary target when the symlink directory has no sibling.
func TestFindCompanionResolvesSymlinkedExecutableDir(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	linkDir := filepath.Join(base, "link")
	for _, dir := range []string{realDir, linkDir} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	realAMQ := filepath.Join(realDir, "amq")
	realBoard := filepath.Join(realDir, "amq-board")
	for _, p := range []string{realAMQ, realBoard} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	linkAMQ := filepath.Join(linkDir, "amq")
	if err := os.Symlink(realAMQ, linkAMQ); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	got, found, err := findCompanionFrom("amq-board", linkAMQ, func(string) (string, error) {
		return "", exec.ErrNotFound
	})
	if err != nil || !found {
		t.Fatalf("findCompanionFrom(symlink) = (%q, %v, %v), want found", got, found, err)
	}
	wantReal, err := filepath.EvalSymlinks(realBoard)
	if err != nil {
		t.Fatal(err)
	}
	if got != wantReal {
		t.Fatalf("findCompanionFrom(symlink) = %q, want %q", got, wantReal)
	}
	// On Windows, lookPath must receive the bare base name so PATHEXT finds .cmd/.bat shims.
	var lookedUp string
	_, _, _ = findCompanionFrom("amq-zap", filepath.Join(t.TempDir(), "amq.exe"), func(name string) (string, error) {
		lookedUp = name
		return "", exec.ErrNotFound
	})
	if lookedUp != "amq-zap" {
		t.Fatalf("lookPath received %q for .exe executable, want %q", lookedUp, "amq-zap")
	}
}

func TestBoardQueryHelperExit(t *testing.T) {
	switch os.Getenv("AMQ_TEST_HELPER_EXIT") {
	case "1":
		os.Exit(1)
	case "2":
		os.Exit(ExitUsage)
	case "4":
		os.Exit(ExitTimeout)
	}
}

func runHelperExit(t *testing.T, code string) error {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestBoardQueryHelperExit$")
	cmd.Env = append(os.Environ(), "AMQ_TEST_HELPER_EXIT="+code)
	err := cmd.Run()
	if err == nil {
		t.Fatalf("expected non-zero exit %s from helper process", code)
	}
	return err
}

func TestBoardQueryContractClassification(t *testing.T) {
	t.Run("missing schema refuses with exit 6", func(t *testing.T) {
		var resp boardcontract.StaleSettledResponse
		err := decodeBoardQueryJSON("stale-settled", []byte(`{"candidates":[]}`), false, &resp)
		if code := GetExitCode(err); code != ExitActionRequired || !strings.Contains(err.Error(), "amq upgrade --all") {
			t.Fatalf("err = %v (exit %d), want exit 6 naming amq upgrade --all", err, code)
		}
	})
	t.Run("wrong schema with incompatible payload reports unsupported schema", func(t *testing.T) {
		var resp boardcontract.StaleSettledResponse
		err := decodeBoardQueryJSON("stale-settled", []byte(`{"schema":"amq/board-query/v2","candidates":"not-a-list"}`), false, &resp)
		if code := GetExitCode(err); code != ExitActionRequired || !strings.Contains(err.Error(), "unsupported schema") {
			t.Fatalf("err = %v (exit %d), want exit 6 naming unsupported schema", err, code)
		}
	})
	t.Run("stale-settled without candidates refuses with exit 6", func(t *testing.T) {
		_, err := decodeStaleSettledJSON([]byte(`{"schema":"amq/board-query/v1"}`), false)
		if code := GetExitCode(err); code != ExitActionRequired || !strings.Contains(err.Error(), "missing candidates") {
			t.Fatalf("err = %v (exit %d), want exit 6 naming missing candidates", err, code)
		}
	})
	t.Run("overflow refuses with exit 6", func(t *testing.T) {
		var resp boardcontract.ReviewerCapacityResponse
		err := decodeBoardQueryJSON("reviewer-capacity", []byte(`{}`), true, &resp)
		if code := GetExitCode(err); code != ExitActionRequired {
			t.Fatalf("err = %v (exit %d), want exit 6", err, code)
		}
	})
	t.Run("deadline returns exit 4 timeout", func(t *testing.T) {
		err := classifyBoardQueryError("reviewer-capacity", 12*time.Second, context.DeadlineExceeded, errors.New("signal: killed"), "")
		want := "amq-board query reviewer-capacity did not finish within 12s"
		if code := GetExitCode(err); code != ExitTimeout || err == nil || err.Error() != want {
			t.Fatalf("err = %v (exit %d), want %q (exit %d)", err, code, want, ExitTimeout)
		}
	})
	t.Run("child exit 4 maps to exit 4 timeout keeping detail", func(t *testing.T) {
		exit4Err := runHelperExit(t, "4")
		err := classifyBoardQueryError("stale-settled", 12*time.Second, nil, exit4Err, "board read timed out; run the command again\n")
		if code := GetExitCode(err); code != ExitTimeout || err == nil || !strings.Contains(err.Error(), "run the command again") {
			t.Fatalf("err = %v (exit %d), want exit %d keeping 'run the command again'", err, code, ExitTimeout)
		}
	})
	t.Run("empty stderr crash returns exit 6 naming query failure", func(t *testing.T) {
		exit1Err := runHelperExit(t, "1")
		err := classifyBoardQueryError("stale-settled", 12*time.Second, nil, exit1Err, "")
		if code := GetExitCode(err); code != ExitActionRequired || !strings.Contains(err.Error(), "amq-board query stale-settled failed") || !strings.Contains(err.Error(), "run it again") {
			t.Fatalf("err = %v (exit %d), want exit 6 naming query failure and retry hint", err, code)
		}
	})
	t.Run("go panic and runtime signal on exit 2 report crash without leaking trace", func(t *testing.T) {
		exit2Err := runHelperExit(t, "2")
		for _, tc := range []struct {
			name  string
			trace string
		}{
			{
				name:  "panic",
				trace: "panic: boom\n\ngoroutine 1 [running]:\nmain.main()\n\t/private/local/src/board.go:42\n",
			},
			{
				name:  "sigsegv",
				trace: "SIGSEGV: segmentation violation\nPC=0x104000000 m=0 sigcode=2\n\ngoroutine 1 [running]:\nmain.main()\n\t/private/local/src/board.go:42\n",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				err := classifyBoardQueryError("reviewer-capacity", 12*time.Second, nil, exit2Err, tc.trace)
				if code := GetExitCode(err); code != ExitActionRequired || !strings.Contains(err.Error(), "amq-board query reviewer-capacity failed") {
					t.Fatalf("err = %v (exit %d), want exit 6 naming query failure", err, code)
				}
				if strings.Contains(err.Error(), "does not support") || strings.Contains(err.Error(), "/private/local/src") {
					t.Fatalf("crash classification misreported or leaked trace: %q", err.Error())
				}
			})
		}
	})
	t.Run("unstartable companion returns exit 6 without leaking path", func(t *testing.T) {
		secretPath := "/private/local/dir/amq-board"
		err := classifyBoardQueryError("stale-settled", 12*time.Second, nil, &fs.PathError{Op: "fork/exec", Path: secretPath, Err: fs.ErrPermission}, "")
		if code := GetExitCode(err); code != ExitActionRequired || !strings.Contains(err.Error(), "amq upgrade --all") {
			t.Fatalf("err = %v (exit %d), want exit 6 naming amq upgrade --all", err, code)
		}
		if strings.Contains(err.Error(), secretPath) {
			t.Fatalf("start error leaked local path: %q", err.Error())
		}
	})
	t.Run("exit 2 refuses with exit 6 and hides child stderr paths", func(t *testing.T) {
		useTestBoardCompanion(t)
		secretRoot := filepath.Join(t.TempDir(), "private-board-root")
		var resp boardcontract.ReviewerCapacityResponse
		err := runBoardCompanionJSON(12*time.Second, []string{"unexpected-old-board-arg", secretRoot}, func(raw []byte, overflow bool) error {
			return decodeBoardQueryJSON("reviewer-capacity", raw, overflow, &resp)
		})
		if code := GetExitCode(err); code != ExitActionRequired || !strings.Contains(err.Error(), "amq upgrade --all") {
			t.Fatalf("err = %v (exit %d), want exit 6 naming amq upgrade --all", err, code)
		}
		if strings.Contains(err.Error(), secretRoot) {
			t.Fatalf("exit-2 refusal leaked child argv path: %q", err.Error())
		}
	})
	t.Run("stderr is tty-sanitized", func(t *testing.T) {
		useTestBoardCompanion(t)
		bin, err := findBoardCompanion()
		if err != nil {
			t.Fatal(err)
		}
		exit1Err := exec.Command(bin, "query", "reviewer-capacity", "--root", filepath.Join(t.TempDir(), "missing")).Run()
		if exit1Err == nil {
			t.Fatal("expected exit 1 from missing board root")
		}
		err = classifyBoardQueryError("stale-settled", 12*time.Second, nil, exit1Err, "bad\x1b]0;owned\x07output")
		if err == nil || strings.Contains(err.Error(), "\x1b") || !strings.Contains(err.Error(), "bad") {
			t.Fatalf("err = %q, want sanitized stderr without escape sequence", err)
		}
	})
}
