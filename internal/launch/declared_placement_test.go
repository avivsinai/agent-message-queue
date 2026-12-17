package launch

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

// declaredCurrentWindow is the placement of a declaration with
// layout.target current_window: it names no pane.
func declaredCurrentWindow() *Placement {
	return &Placement{Target: PlacementTargetCurrentWindow, Layout: PlacementLayoutColumns}
}

func TestRexDeclaredCurrentWindowOpensBesideTheLaunchingPane(t *testing.T) {
	b, fake := newFakeRexBackend(t)
	tab := fake.sessions[0].Windows[0]
	launcher, before := tab.Panes[0].ID, len(tab.Panes)
	req := rexReconcileRequest(t, b)
	req.Placement = declaredCurrentWindow()
	if result, err := Reconcile(req); err != nil || result.Outcome != OutcomeCreated {
		t.Fatalf("launch = %+v, %v", result, err)
	}
	binding, err := LoadBinding(req.Root)
	if err != nil || binding.Placement.Effective.LauncherPane != launcher || len(tab.Panes) != before+1 {
		t.Fatalf("placement = %+v, panes = %+v, %v", binding.Placement, tab.Panes, err)
	}
}

func TestTmuxDeclaredCurrentWindow(t *testing.T) {
	testenv.LeaveCallerTmux(t)
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	server := NewTmuxBackend("tmux")
	server.socketName = fmt.Sprintf("amq-declared-%d-%d", os.Getpid(), time.Now().UnixNano())
	t.Cleanup(func() { stopTmuxTestServer(t, server) })
	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	out, err := server.run(ctx, server.args("new-session", "-d", "-s", "host", "-P", "-F", "#{pane_id}")...)
	if err != nil {
		t.Fatal(err)
	}
	launcher := strings.TrimSpace(out)
	for _, tc := range []struct {
		name string
		pane string
		want string
	}{
		{name: "inside a pane", pane: launcher},
		{name: "no pane", want: PlacementUnsupportedReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := NewTmuxBackend("tmux")
			backend.focus = func(context.Context, string) error { return nil }
			backend.getenv = func(name string) string {
				switch name {
				case "TMUX":
					return server.socketPath() + ",1,0"
				case "TMUX_PANE":
					return tc.pane
				}
				return os.Getenv(name)
			}
			req := reconcileFixture(t, backend)
			req.AMQPath, req.HostIdentity = writeTmuxSleepAMQ(t), backend.Detect().HostIdentity
			req.Placement = declaredCurrentWindow()
			result, err := Reconcile(req)
			if err != nil || result.Reason != tc.want {
				t.Fatalf("launch = %+v, %v", result, err)
			}
			binding, present, err := loadOptionalBinding(req.Root)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want != "" {
				if present || !strings.Contains(result.Detail, "TMUX_PANE") {
					t.Fatalf("refusal = %+v, bound = %v", result, present)
				}
				return
			}
			if result.Outcome != OutcomeCreated || binding.Placement.Effective.LauncherPane != launcher {
				t.Fatalf("launch = %+v, placement = %+v", result, binding.Placement)
			}
		})
	}
}
