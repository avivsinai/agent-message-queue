package ownerproof

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

var ownerProofTestMarkers = []string{
	sessionguard.ClaudeEnv,
	sessionguard.ClaudeSessionEnv,
	sessionguard.ClaudeHostSessionEnv,
	sessionguard.ClaudeChildSessionEnv,
	sessionguard.AIAgentEnv,
	sessionguard.CodexThreadEnv,
	sessionguard.PiSessionEnv,
	sessionguard.ManagedSessionEnv,
}

func clearOwnerProofTestEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range append([]string{"AM_ME", "AM_ROOT", "AM_BASE_ROOT", "AM_ROOT_ID", "AM_BASE_ROOT_ID", "AM_SESSION"}, ownerProofTestMarkers...) {
		value, present := os.LookupEnv(name)
		t.Cleanup(func() {
			if present {
				_ = os.Setenv(name, value)
			} else {
				_ = os.Unsetenv(name)
			}
		})
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGuardWriteIdentityAndRoot(t *testing.T) {
	for _, test := range []struct {
		name      string
		me        string
		env       map[string]string
		baseChild bool
		wantErr   bool
	}{
		{name: "plain owner", me: "user"},
		{name: "matching pinned seat", me: "lead", env: map[string]string{"AM_ME": "lead"}},
		{name: "pinned seat mismatch", me: "lead", env: map[string]string{"AM_ME": "coder"}, wantErr: true},
		{name: "reserved owner mismatch", me: "user", env: map[string]string{"AM_ME": "coder"}, wantErr: true},
		{name: "malformed AM_ME", me: "user", env: map[string]string{"AM_ME": " lead"}, wantErr: true},
		{name: "blank AM_ME", me: "user", env: map[string]string{"AM_ME": ""}, wantErr: true},
		{name: "blank AM_ROOT", me: "user", env: map[string]string{"AM_ROOT": ""}, wantErr: true},
		{name: "root mismatch", me: "user", env: map[string]string{"AM_ROOT": "other"}, wantErr: true},
		{name: "base pin covers child", me: "user", baseChild: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			clearOwnerProofTestEnvironment(t)
			root := t.TempDir()
			guardRoot := root
			if test.baseChild {
				guardRoot = filepath.Join(root, "session")
				if err := os.Mkdir(guardRoot, 0o700); err != nil {
					t.Fatal(err)
				}
				test.env = map[string]string{"AM_ROOT": root}
			}
			for name, value := range test.env {
				t.Setenv(name, value)
			}
			err := GuardWrite(guardRoot, test.me)
			if test.wantErr {
				if exitcode.GetExitCode(err) != exitcode.ExitContextMismatch {
					t.Fatalf("GuardWrite error = %v, want context mismatch", err)
				}
			} else if err != nil {
				t.Fatalf("GuardWrite refused: %v", err)
			}
		})
	}
}

func TestGuardWriteRefusesEveryAgentMarker(t *testing.T) {
	for _, marker := range ownerProofTestMarkers {
		t.Run(marker, func(t *testing.T) {
			clearOwnerProofTestEnvironment(t)
			t.Setenv(marker, "agent-session")
			if err := GuardWrite(t.TempDir(), "user"); exitcode.GetExitCode(err) != exitcode.ExitContextMismatch {
				t.Fatalf("GuardWrite error = %v, want context mismatch", err)
			}
		})
	}
}
