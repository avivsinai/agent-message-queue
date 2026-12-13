//go:build !windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

// The native board close/resume proof was removed after host AM_* pins caused
// context_mismatch and an isolated run took 17.8s. Its contract stays covered:
// TestDispatchOwnerLaunchCloseAndResume/closed_resume_keeps_conversations checks
// saved-ID preservation and board dispatch, and
// TestClaudePlansUseExactMintAndResumeShapes checks fresh/resume provider argv.
// The real tmux stop boundary remains covered below without a provider launch.

func TestStopPrivateTmuxServerWaitsForStoppedServer(t *testing.T) {
	testenv.LeaveCallerTmux(t)
	t.Setenv("HOME", t.TempDir())
	socketDir, err := os.MkdirTemp("/tmp", "board-tmux-stop-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	bin := t.TempDir()
	socket := boardNativeTmuxSocketPath(socketDir)
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(socketDir, "calls")
	firstQuery := filepath.Join(socketDir, "first-query")
	// CI run 48478081398 exposed this in-flight server exit. Only the later
	// exact endpoint-specific response means the private server is stopped.
	script := fmt.Sprintf(`#!/bin/sh
socket=%s
calls=%s
first_query=%s
case "$1" in
kill-server)
  printf 'kill-server\n' >> "$calls"
  exit 0
  ;;
has-session)
  printf 'has-session\n' >> "$calls"
  if [ ! -e "$first_query" ]; then
    : > "$first_query"
    printf 'server exited unexpectedly\n'
    exit 1
  fi
  rm -- "$socket"
  printf 'no server running on %%s\n' "$socket"
  exit 1
  ;;
esac
exit 2
`, strconv.Quote(socket), strconv.Quote(calls), strconv.Quote(firstQuery))
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	stopPrivateTmuxServer(t, socketDir)
	got, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	commands := strings.Fields(string(got))
	if !slices.Equal(commands, []string{"kill-server", "has-session", "has-session"}) {
		t.Fatalf("commands = %v, want one kill and a second probe after the transient exit", commands)
	}
	if _, err := os.Stat(socket); !os.IsNotExist(err) {
		t.Fatalf("private socket still exists after the stopped response: %v", err)
	}
}

func stopPrivateTmuxServer(t *testing.T, socketDir string) {
	t.Helper()
	socket := boardNativeTmuxSocketPath(socketDir)
	canonicalDir, err := filepath.EvalSymlinks(socketDir)
	if err != nil {
		t.Fatalf("resolve private tmux directory: %v", err)
	}
	canonicalSocket := boardNativeTmuxSocketPath(canonicalDir)
	stopped := func(out []byte) bool {
		message := strings.TrimSpace(string(out))
		return message == "no server running on "+socket || message == "no server running on "+canonicalSocket
	}
	run := func(action string) ([]byte, error) {
		command := exec.Command("tmux", action)
		// Keep the fixture's private HOME without inheriting queue context.
		command.Env = []string{
			"HOME=" + os.Getenv("HOME"),
			"PATH=" + os.Getenv("PATH"),
			"TMUX_TMPDIR=" + socketDir,
		}
		return command.CombinedOutput()
	}
	if _, err := os.Stat(socket); os.IsNotExist(err) {
		return
	} else if err != nil {
		t.Errorf("stat private tmux socket: %v", err)
		return
	}
	if out, err := run("kill-server"); err != nil {
		if stopped(out) {
			return
		}
		t.Errorf("stop private tmux server: %v, %s", err, out)
		return
	}
	// kill-server can return while its private daemon and panes are still
	// exiting. Do not issue another kill during that shutdown. A fresh probe
	// must prove the exact already-stopped endpoint, or socket removal.
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(socket); os.IsNotExist(err) {
			return
		} else if err != nil {
			t.Errorf("stat private tmux socket after stop: %v", err)
			return
		}
		out, err := run("has-session")
		if err != nil && stopped(out) {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("private tmux server still active after kill-server: %v, %s", err, out)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func boardNativeTmuxSocketPath(dir string) string {
	return filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), "default")
}

func waitForWouldClose(t *testing.T, ctx context.Context, preview func(context.Context) (ownerLaunchCloseReport, error), diagnose func()) (ownerLaunchCloseReport, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		report, err := preview(ctx)
		if err == nil && report.Outcome == "would_close" {
			return report, nil
		}
		select {
		case <-ctx.Done():
			if diagnose != nil {
				diagnose()
			}
			t.Fatalf("close preview = %+v, %v", report, err)
			return report, err
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func TestWouldClosePreviewWaitsForSeatSettlement(t *testing.T) {
	calls := 0
	report, err := waitForWouldClose(t, t.Context(), func(context.Context) (ownerLaunchCloseReport, error) {
		calls++
		outcome := "action_required"
		if calls == 3 {
			outcome = "would_close"
		}
		return ownerLaunchCloseReport{Outcome: outcome}, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 3 || report.Outcome != "would_close" {
		t.Fatalf("preview = %+v after %d calls, want would_close on the third call", report, calls)
	}
}

func logBoardCloseHarnessHolders(t *testing.T, root *fsq.DeliveryRoot, handle string) {
	t.Helper()
	ticket, err := launch.LoadExecutionTicket(root, handle)
	if err != nil {
		t.Logf("close preview ticket for %s: %v", handle, err)
		return
	}
	for _, item := range []struct {
		name   string
		holder *launch.HolderIdentity
	}{
		{name: "seat_exec", holder: ticket.SeatExecHolder()},
		{name: "provider", holder: ticket.ProviderProcess},
	} {
		if item.holder == nil {
			continue
		}
		state, why := launch.InspectHolder(*item.holder)
		t.Logf("close preview holder=%s pid=%d state=%q reason=%q", item.name, item.holder.PID, state, why)
	}
}

func fixtureLaunchSession(t *testing.T, state board.Snapshot, name string) board.SessionInfo {
	t.Helper()
	for _, result := range state.Input.Results {
		if result.Name != "amq" || result.Result.AMQ == nil {
			continue
		}
		for _, session := range result.Result.AMQ.Sessions {
			if session.Name == name {
				return session
			}
		}
	}
	t.Fatalf("session %q missing from publication", name)
	return board.SessionInfo{}
}

func replaceBoardLaunchTrust(t *testing.T, store *launch.TrustStore, root *fsq.DeliveryRoot, plan launch.Plan) {
	t.Helper()
	digest, err := launch.ExecutionTrustDigestWithAuthority(plan, "source", root, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Replace(launch.TrustRecord{SemanticDigest: digest}); err != nil {
		t.Fatal(err)
	}
}
