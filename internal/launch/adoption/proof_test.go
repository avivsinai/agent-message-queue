//go:build darwin || linux

package adoption

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	remoteclaude "github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

func TestRecordClaudeSourceRejectsInvalidLiveEvidence(t *testing.T) {
	for _, test := range []struct {
		name    string
		want    string
		capture func(*claudeFixture) error
	}{
		{name: "registry kind", want: "one interactive Claude registry owner", capture: func(f *claudeFixture) error {
			f.writeRegistry(f.holder.PID, "background", fixtureNativeID)
			return RecordClaudeSource(f.root, f.identity, f.configDir, fixtureNativeID, f.holder)
		}},
		{name: "source not live", want: "not a verified live holder", capture: func(f *claudeFixture) error {
			if err := os.Remove(f.registryPath); err != nil {
				f.t.Fatal(err)
			}
			f.holder.PID = 2147483646
			f.registryPath = filepath.Join(f.configDir, "sessions", strconv.Itoa(f.holder.PID)+".json")
			f.writeRegistry(f.holder.PID, "interactive", fixtureNativeID)
			return RecordClaudeSource(f.root, f.identity, f.configDir, fixtureNativeID, f.holder)
		}},
		{name: "registry predates process start", want: "registry owner changed during capture", capture: func(f *claudeFixture) error {
			writeClaudeFixtureJSON(f.t, f.registryPath, map[string]any{
				"pid": f.holder.PID, "sessionId": fixtureNativeID, "cwd": f.workspace, "kind": "interactive", "updatedAt": 1,
			})
			return RecordClaudeSource(f.root, f.identity, f.configDir, fixtureNativeID, f.holder)
		}},
		{name: "registry session changes during capture", want: "registry owner changed during capture", capture: func(f *claudeFixture) error {
			original := claudeSessionOfProcess
			claudeSessionOfProcess = func(string, int, time.Time) (remoteclaude.Session, error) {
				return remoteclaude.Session{ID: fixtureOtherID, Cwd: f.workspace, Transcript: f.transcriptPath}, nil
			}
			f.t.Cleanup(func() { claudeSessionOfProcess = original })
			return RecordClaudeSource(f.root, f.identity, f.configDir, fixtureNativeID, f.holder)
		}},
		{name: "different owner PID", want: "exact PID", capture: func(f *claudeFixture) error {
			parent, err := launch.HolderOf(os.Getppid())
			if err != nil {
				f.t.Fatal(err)
			}
			f.registryPath = filepath.Join(f.configDir, "sessions", strconv.Itoa(parent.PID)+".json")
			f.writeRegistry(parent.PID, "interactive", "3fa8da37-77c4-46ab-a653-768ff06b95b0")
			return RecordClaudeSource(f.root, f.identity, f.configDir, fixtureNativeID, parent)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newClaudeFixture(t)
			before, err := os.ReadFile(f.proofPath)
			if err != nil {
				t.Fatal(err)
			}
			captureErr := test.capture(f)
			if captureErr == nil || !strings.Contains(captureErr.Error(), test.want) {
				t.Fatalf("capture error = %v, want %q", captureErr, test.want)
			}
			after, err := os.ReadFile(f.proofPath)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("failed capture changed prior proof: %v", err)
			}
		})
	}
}
