package cli

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestOwnerProofMailboxWrites(t *testing.T) {
	operations := []struct {
		name         string
		ownerSuccess bool
		run          func(*testing.T, string) error
	}{
		{name: "drain", ownerSuccess: true, run: func(t *testing.T, root string) error {
			_, _, err := captureEnvOutput(t, func() error {
				return runDrain([]string{"--root", root, "--me", reservedHumanHandle, "--json"})
			})
			return err
		}},
		{name: "read", ownerSuccess: true, run: func(t *testing.T, root string) error {
			paths, err := filepath.Glob(filepath.Join(fsq.AgentInboxNew(root, reservedHumanHandle), "*.md"))
			if err != nil || len(paths) != 1 {
				t.Fatalf("owner request paths = %v, err = %v", paths, err)
			}
			id := strings.TrimSuffix(filepath.Base(paths[0]), ".md")
			_, _, err = captureEnvOutput(t, func() error {
				return runRead([]string{"--root", root, "--me", reservedHumanHandle, "--id", id})
			})
			return err
		}},
		{name: "monitor", ownerSuccess: true, run: func(t *testing.T, root string) error {
			_, _, err := captureEnvOutput(t, func() error {
				return runMonitor([]string{"--root", root, "--me", reservedHumanHandle, "--timeout", "1s", "--json"})
			})
			return err
		}},
		{name: "presence", ownerSuccess: true, run: func(t *testing.T, root string) error {
			_, _, err := captureEnvOutput(t, func() error {
				return runPresence([]string{"set", "--root", root, "--me", reservedHumanHandle, "--status", "available"})
			})
			return err
		}},
		{name: "instruction-accept", run: func(t *testing.T, root string) error {
			_, _, err := captureEnvOutput(t, func() error {
				return runInstruction([]string{"accept", "capture-1", "--root", root, "--me", reservedHumanHandle, "--expected", "deviation-1", "--json"})
			})
			return err
		}},
		{name: "dispatch", run: func(t *testing.T, root string) error {
			_, _, err := captureEnvOutput(t, func() error {
				return dispatchWithTools([]string{"assign", "demo-1", "--root", root, "--me", reservedHumanHandle, "--to", "alpha", "--body", "Owner assignment"}, func([]string) ([]byte, error) {
					t.Fatal("dispatch reached an external tool before owner-proof authorization")
					return nil, nil
				}, nil)
			})
			return err
		}},
		{name: "team-close", run: func(t *testing.T, root string) error {
			_, _, err := captureEnvOutput(t, func() error {
				return runTeam([]string{"close", "--root", root, "--json", "alpha"})
			})
			return err
		}},
		{name: "team-open", run: func(t *testing.T, root string) error {
			_, _, err := captureEnvOutput(t, func() error {
				return runTeam([]string{"open", "--root", root, "--json", "alpha"})
			})
			return err
		}},
		{name: "dlq-read", run: func(t *testing.T, root string) error {
			_, _, err := captureEnvOutput(t, func() error {
				return runDLQ([]string{"read", "--root", root, "--me", reservedHumanHandle, "--id", "owner-proof"})
			})
			return err
		}},
		{name: "dlq-retry", run: func(t *testing.T, root string) error {
			_, _, err := captureEnvOutput(t, func() error {
				return runDLQ([]string{"retry", "--root", root, "--me", reservedHumanHandle, "--id", "owner-proof"})
			})
			return err
		}},
		{name: "dlq-purge", run: func(t *testing.T, root string) error {
			_, _, err := captureEnvOutput(t, func() error {
				return runDLQ([]string{"purge", "--root", root, "--me", reservedHumanHandle, "--yes"})
			})
			return err
		}},
	}
	setup := func(t *testing.T, operation string) string {
		clearSendMailboxTestEnv(t)
		root := t.TempDir()
		for _, agent := range []string{"alpha", reservedHumanHandle} {
			if err := fsq.EnsureAgentDirs(root, agent); err != nil {
				t.Fatal(err)
			}
		}
		configureSendTestRoot(t, root, "alpha", reservedHumanHandle)
		now := time.Now().UTC()
		writeSettleTestOpener(t, root, testOpener{id: settleTestID(now, 0, "pid_owner_proof"), from: "alpha", to: reservedHumanHandle, kind: format.KindQuestion, subject: "Owner decision needed", created: now.Format(time.RFC3339Nano)}, "p2p/alpha__user")
		if strings.HasPrefix(operation, "dlq-") {
			writeOldValidDLQEnvelope(t, root, reservedHumanHandle, "owner-proof.md")
		}
		setOptionalEnv(t, envMe, "", false)
		return root
	}
	for _, operation := range operations {
		t.Run(operation.name, func(t *testing.T) {
			root := setup(t, operation.name)
			before := snapshotTreeDigest(t, root)
			for _, marker := range ownerProofAgentMarkers() {
				t.Run(marker, func(t *testing.T) {
					t.Setenv(marker, "plain-agent-session")
					err := operation.run(t, root)
					if err == nil || GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), "outside an agent session") {
						t.Fatalf("agent %s error = %v (exit %d)", operation.name, err, GetExitCode(err))
					}
					if after := snapshotTreeDigest(t, root); after != before {
						t.Fatalf("agent %s changed the queue: before=%s after=%s", operation.name, before, after)
					}
				})
			}
		})
		if operation.ownerSuccess {
			t.Run(operation.name+"/owner-terminal", func(t *testing.T) {
				root := setup(t, operation.name)
				if err := operation.run(t, root); err != nil {
					t.Fatalf("owner-terminal %s failed: %v", operation.name, err)
				}
			})
		}
	}
}

func TestGuardOwnerProofWriteFailClosedCases(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*testing.T, string)
		want  string
	}{
		{name: "owner pin inside agent session", setup: func(t *testing.T, root string) {
			t.Setenv(envMe, reservedHumanHandle)
			t.Setenv(ownerProofAgentMarkers()[0], "agent-session")
		}, want: "outside an agent session"},
		{name: "root mismatch", setup: func(t *testing.T, root string) {
			t.Setenv(envRoot, t.TempDir())
		}, want: "does not match AM_ROOT"},
		{name: "managed pin without identity", setup: func(t *testing.T, root string) {
			t.Setenv(envBaseRoot, root)
		}, want: "managed session pins require AM_ME"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clearSendMailboxTestEnv(t)
			root := t.TempDir()
			test.setup(t, root)
			err := guardOwnerProofWrite(root, reservedHumanHandle)
			if err == nil || GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("guard error = %v (exit %d), want %q", err, GetExitCode(err), test.want)
			}
		})
	}
}
