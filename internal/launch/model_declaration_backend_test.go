//go:build darwin || linux

package launch

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// exerciseBackendModelDeclaration verifies the shared model plan reaches each
// backend's execution ticket and survives acknowledgement, in both replacement
// conversation modes. Original bytes are independently reloaded from disk.
func exerciseBackendModelDeclaration(t *testing.T, makeFixture func(*testing.T) (SeatReplaceRequest, string)) {
	t.Helper()
	for _, keep := range []bool{false, true} {
		t.Run(map[bool]string{false: "fresh", true: "keep_conversation"}[keep], func(t *testing.T) {
			req, priorConversationID := makeFixture(t)
			req.Config.Agents[1].Command = []string{ClaudeProvider, "--model", "old"}
			req.Adapters[ClaudeProvider] = keepConversationTestMintTicket(t, req.Root, "coder")
			req.Model, req.KeepConversation, req.ModelEdit = "new-model", keep, nil
			path := filepath.Join(t.TempDir(), "launch.json")
			original, err := json.MarshalIndent(req.Config, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, original, 0o640); err != nil {
				t.Fatal(err)
			}
			req.DeclarationPath, req.Config = path, mustParseProjectConfig(t, path)
			req.ReloadConfig = func() (ProjectConfig, error) {
				data, err := os.ReadFile(path)
				if err != nil {
					return ProjectConfig{}, err
				}
				return ParseProjectConfig(path, data)
			}
			res := ReplaceSeat(req)
			if res.ExitCode != 0 || !res.DeclarationReplaced || res.Model != "new-model" || res.SeatGeneration == "" {
				t.Fatalf("model swap = %+v remedy=%s", res, seatRemedy(res))
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Contains(got, []byte("new-model")) || !bytes.Contains(got, []byte(`"lead"`)) {
				t.Fatalf("persisted declaration = %s err=%v", got, err)
			}
			ticket, err := LoadExecutionTicket(req.Root, "coder")
			if err != nil || !slices.Contains(ticket.TargetArgv, "new-model") {
				t.Fatalf("model launch = %+v err=%v", ticket, err)
			}
			if keep {
				if ticket.ConversationID != priorConversationID || res.Target.ConversationDisposition != string(DispositionResumed) {
					t.Fatalf("conversation was not retained: ticket=%+v result=%+v", ticket, res.Target)
				}
			} else if res.Target.ConversationDisposition != string(DispositionFresh) {
				t.Fatalf("fresh model-only replacement = %+v", res.Target)
			}

		})
	}
}

func mustParseProjectConfig(t *testing.T, path string) ProjectConfig {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseProjectConfig(path, data)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}
