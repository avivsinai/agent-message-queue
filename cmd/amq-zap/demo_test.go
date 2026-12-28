package main

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
)

// Regression: review found cleanup could remove replaced or unknown local content.
func TestDemoCleanupRefusesReplacementOrUncertainOwnership(t *testing.T) {
	for _, change := range []string{"replacement", "marker", "missing", "symlink marker", "unexpected file"} {
		t.Run(change, func(t *testing.T) {
			base := filepath.Join(t.TempDir(), "zap-demo-test")
			if err := os.Mkdir(base, 0o700); err != nil {
				t.Fatal(err)
			}
			info, err := os.Lstat(base)
			if err != nil {
				t.Fatal(err)
			}
			d := &demoRun{id: "zap-demo-test", localBase: base, localCreated: true, localInfo: info}
			marker := filepath.Join(base, ".amq-zap-demo-owner")
			markerBody := d.id + "\n"
			if err := os.WriteFile(marker, []byte(markerBody), 0o600); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{
				"replacement":     "replaced local demo directory",
				"marker":          "uncertain ownership",
				"missing":         "regular ownership marker",
				"symlink marker":  "regular ownership marker",
				"unexpected file": "unexpected top-level file",
			}[change]
			switch change {
			case "replacement":
				// CI run 52311012931: allocate the replacement before removal
				// so the filesystem cannot recycle the original directory inode.
				replacement := filepath.Join(t.TempDir(), "replacement")
				if err := os.Mkdir(replacement, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.RemoveAll(base); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(replacement, base); err != nil {
					t.Fatal(err)
				}
			case "marker":
				if err := os.WriteFile(marker, []byte("other\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}
			case "symlink marker":
				external := filepath.Join(t.TempDir(), "owner")
				if err := os.WriteFile(external, []byte(markerBody), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(external, marker); err != nil {
					if runtime.GOOS == "windows" {
						t.Skipf("symlink fixture requires privilege: %v", err)
					}
					t.Fatal(err)
				}
			}
			unknown := filepath.Join(base, "unknown")
			if err := os.WriteFile(unknown, []byte("preserve\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			err = d.cleanup()
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("cleanup error = %v, want %q", err, want)
			}
			if body, err := os.ReadFile(unknown); err != nil || string(body) != "preserve\n" {
				t.Fatalf("unknown file was not preserved: %q, %v", body, err)
			}
		})
	}
}

// Regression: review found inherited agent context could mutate a user queue.
func TestDemoRefusesAgentContextBeforeMutation(t *testing.T) {
	for _, name := range []string{sessionpin.EnvRoot, sessionguard.ClaudeEnv} {
		t.Run(name, func(t *testing.T) {
			clearDemoContext(t)
			t.Setenv(name, "pinned")
			t.Setenv("PATH", "")
			oldStderr := os.Stderr
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			os.Stderr = writer
			code := run([]string{"demo", "user@host"})
			_ = writer.Close()
			os.Stderr = oldStderr
			output, err := io.ReadAll(reader)
			_ = reader.Close()
			if err != nil {
				t.Fatal(err)
			}
			if code != 6 || !strings.Contains(string(output), "FAIL: agent context:") {
				t.Fatalf("exit = %d, output = %q; want pre-mutation context refusal", code, output)
			}
			if strings.Contains(string(output), "local installation") {
				t.Fatalf("installation or SSH ran before context refusal: %s", output)
			}
		})
	}
}

func clearDemoContext(t *testing.T) {
	t.Helper()
	for _, name := range append([]string{"AM_ME", sessionpin.EnvRoot, sessionpin.EnvRootID, sessionpin.EnvBaseRoot, sessionpin.EnvBaseRootID, sessionpin.EnvSession, "AMQ_GLOBAL_ROOT", "AMQ_REMOTE_BINDING"}, sessionguard.AgentSessionMarkers()...) {
		t.Setenv(name, "")
	}
}
