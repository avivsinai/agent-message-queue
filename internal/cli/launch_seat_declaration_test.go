//go:build darwin || linux

package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// The constructor preserves the direct config path and original reload source.
func TestExecuteLaunchSeatReplaceConstructsModelDeclaration(t *testing.T) {
	project, _ := launchCLIFixture(t, "demo")
	path := filepath.Join(project, ".amq", "launch.json")
	original := []byte(`{"schema":1,"default_session":"demo","agents":[{"handle":"claude","adapter":"claude","command":["claude","--model","old"],"resume_policy":"resume"}]}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	modelPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, model string
		keep        bool
	}{
		{name: "model and conversation", model: "new-model", keep: true},
		{name: "conversation only", keep: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var captured launch.SeatReplaceRequest
			_, err := executeLaunchSeatReplaceWith("demo", "", "claude", "", tt.model != "", tt.model, true, false, time.Second, false, tt.keep, true, func(req launch.SeatReplaceRequest) launch.SeatReplaceResult {
				captured = req
				return launch.SeatReplaceResult{Outcome: "would_replace"}
			})
			if err != nil {
				t.Fatal(err)
			}
			if captured.DeclarationPath != path || !captured.KeepConversation || captured.Model != tt.model {
				t.Fatalf("prepared request differs: path=%q want=%q keep=%t model=%q", captured.DeclarationPath, path, captured.KeepConversation, captured.Model)
			}
			if tt.model != "" {
				if captured.ModelEdit == nil || captured.ModelEdit.Path != modelPath || captured.ModelEdit.Written {
					t.Fatalf("model plan = %+v", captured.ModelEdit)
				}
				if got := captured.Config.Agents[0].Command; !slices.Equal(got, []string{"claude", "--model", "new-model"}) {
					t.Fatalf("constructor mutated config before admission: %q", got)
				}
			} else if captured.ModelEdit != nil {
				t.Fatalf("conversation-only request edited model: %+v", captured.ModelEdit)
			}
			if captured.ReloadConfig == nil {
				t.Fatal("request cannot revalidate the unmodified declaration")
			}
			reloaded, reloadErr := captured.ReloadConfig()
			if reloadErr != nil {
				t.Fatal(reloadErr)
			}
			if got := reloaded.Agents[0].Command; !slices.Equal(got, []string{"claude", "--model", "old"}) {
				t.Fatalf("reload did not restore the approved original: %q", got)
			}
			if after, readErr := os.ReadFile(path); readErr != nil || !bytes.Equal(after, original) {
				t.Fatalf("constructor wrote declaration: %s err=%v", after, readErr)
			}
		})
	}
}
