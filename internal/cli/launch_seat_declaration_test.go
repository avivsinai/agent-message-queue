//go:build darwin || linux

package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// The constructor preserves the direct config path and original reload source.
// Review finding: the Pi resume-proof test stopped at wake ownership, and the
// new managed check rejected a replacement seat launched without a wake.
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
	_, err := executeLaunchSeatReplaceWith("demo", "", "coder", "", true, "new", true, true, time.Second, false, true, true, "", func(req launch.SeatReplaceRequest) launch.SeatReplaceResult {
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
	amqBin := writeExecutableScriptForTest(t, "amq", "#!/bin/sh\n")
	const (
		nonce          = "019c5a10-75d8-7eef-8db7-5ee77f70eabb"
		conversationID = "019c5a10-75d8-7eef-8db7-5ee77f70eabc"
	)
	check := func(t *testing.T, wakeMode string, withWake, withReport bool) (string, error) {
		t.Helper()
		root := secureTempDirForTest(t)
		ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
			Handle: "coder", LaunchNonce: nonce, Mode: launch.AdapterModeMint,
			Provider: launch.PiProvider, ConversationID: conversationID,
			Backend: launch.LauncherTMux, Profile: launch.TmuxProfile().Identity(),
			ProjectRoot: project, SessionRoot: root, Cwd: project,
			ProviderExecutable: piBin, AMQExecutable: amqBin,
			TargetArgv:  []string{piBin, "--session-id", conversationID},
			DynamicArgv: []launch.DynamicArg{{Index: 2, Kind: launch.DynamicArgConversationID}},
			State:       launch.ExecutionAcknowledged, Reason: "acknowledged",
			Execution: &launch.PrepareExecutionOptions{WakeMode: wakeMode},
		})
		if err != nil {
			t.Fatal(err)
		}
		ticket.RecoverExitedSeat = true
		ticket.TmuxPane = &launch.TmuxSeatProcess{Exec: self}
		if withWake {
			lock := validWakeResumeLockForTest()
			lock.Agent = "coder"
			lock.Root = canonicalWakeRoot(root)
			lock.PID, lock.ProcessStart, lock.BootID = self.PID, self.ProcessStart, self.BootID
			lock.ResumeOwner.PID, lock.ResumeOwner.ProcessStart, lock.ResumeOwner.BootID = self.PID, self.ProcessStart, self.BootID
			lock.ControlSocket = wakeControlSocketPath(lock.Root, lock.Agent, lock.Generation)
			writeWakeLockForTest(t, root, lock.Agent, lock)
			stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
				return wakeProcessInfo{PID: pid, Running: true, StartToken: lock.ProcessStart, BootID: lock.BootID, Executable: lock.ImagePath, Args: []string{"amq", "wake", "--root", root, "--me", lock.Agent}}
			})
		}
		if withReport {
			dir := filepath.Join(root, "agents", "coder", "extensions", "pi-bridge")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			report := fmt.Sprintf(`{"protocol":"amq:pi-bridge:v1","live":true,"pid":%d,"at":%q,"session_id":%q}`, self.PID, time.Now().UTC().Format(time.RFC3339Nano), conversationID)
			if err := os.WriteFile(filepath.Join(dir, "bridge.liveness"), []byte(report), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return captured.CheckSeatRuntime(ticket, launch.SeatReplacement)
	}
	t.Run("missing Pi report", func(t *testing.T) {
		_, err := check(t, "enabled", true, false)
		if err == nil || !strings.Contains(err.Error(), "has not confirmed saved conversation") {
			t.Fatalf("seat replace without Pi report = %v, want saved-conversation refusal", err)
		}
	})
	t.Run("live Pi report", func(t *testing.T) {
		wake, err := check(t, "enabled", true, true)
		if err != nil || wake == "" || wake == "disabled" {
			t.Fatalf("seat replace with live Pi report = wake %q, err %v", wake, err)
		}
	})
	t.Run("live Pi report without wake", func(t *testing.T) {
		wake, err := check(t, "disabled", false, true)
		if err != nil || wake != "disabled" {
			t.Fatalf("no-wake seat with live Pi report = wake %q, err %v", wake, err)
		}
	})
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
			_, err := executeLaunchSeatReplaceWith("demo", "", "claude", "", tt.model != "", tt.model, true, false, time.Second, false, tt.keep, true, "", func(req launch.SeatReplaceRequest) launch.SeatReplaceResult {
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
