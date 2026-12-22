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
// Review finding: PR #2818 review: a Pi process that exits before its bridge
// confirms the saved conversation must not produce a successful replacement.
func TestExecuteLaunchSeatReplaceRequiresPiResumeProof(t *testing.T) {
	project, _ := launchCLIFixture(t, "demo")
	bin := t.TempDir()
	piBin := filepath.Join(bin, "pi")
	if err := os.WriteFile(piBin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	path := filepath.Join(project, ".amq", "launch.json")
	if err := os.WriteFile(path, []byte(`{"schema":1,"default_session":"demo","agents":[{"handle":"coder","adapter":"pi","command":["pi","--model","old"],"resume_policy":"resume"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var captured launch.SeatReplaceRequest
	_, err := executeLaunchSeatReplaceWith("demo", "", "coder", "", true, "new", true, true, time.Second, false, true, true, func(req launch.SeatReplaceRequest) launch.SeatReplaceResult {
		captured = req
		return launch.SeatReplaceResult{Outcome: "would_replace"}
	})
	if err != nil {
		t.Fatal(err)
	}
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	ticket := launch.ExecutionTicket{
		Handle: "coder", Provider: launch.PiProvider, Backend: launch.LauncherTMux,
		SessionRoot: secureTempDirForTest(t), ConversationID: "019c5a10-75d8-7eef-8db7-5ee77f70eabc",
		RecoverExitedSeat: true, TmuxPane: &launch.TmuxSeatProcess{Exec: self},
		Execution: &launch.PrepareExecutionOptions{WakeMode: "disabled"},
	}
	if _, err := captured.CheckSeatRuntime(ticket, launch.SeatReplacement); err == nil {
		t.Fatal("seat replace accepted a live exec with no Pi bridge report for the saved conversation")
	}
}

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
