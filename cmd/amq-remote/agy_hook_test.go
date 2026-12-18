//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agyidentity"
	"github.com/avivsinai/agent-message-queue/internal/execidentity"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const agyTestConversation = "01a165af-5f6d-7270-bb60-671490b46ea1"

func agyCaptureFixture(t *testing.T) (*verifiedPromptFixture, agyOwnerBinding) {
	t.Helper()
	fixture := newVerifiedPromptFixture(t)
	owner := agyOwnerBinding{root: fixture.rootPath, seat: "lead", target: "agy:lead", instance: "4242", conversation: agyTestConversation,
		holder: launch.HolderIdentity{PID: 4242, ProcessStart: "start", BootID: "boot"}}
	fixture.config.Harness = "agy"
	fixture.config.NativeSession = agyTestConversation
	fixture.config.TargetID = owner.target
	fixture.config.Instance = owner.instance
	fixture.saveConfig(t)
	return fixture, owner
}

func agyHookInput(t *testing.T, words string) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"session_id": agyTestConversation, "prompt": words,
		"hook_event_name": "UserPromptSubmit", "cwd": "/untrusted/worktree",
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func fixedAgyEventID(time.Time) (string, error) {
	return "2026-01-02T03-04-05.006Z_pid123_abcd1234", nil
}

func TestAgyPromptHookCapturesExactOwnerInput(t *testing.T) {
	fixture, owner := agyCaptureFixture(t)
	words := "source_native_text=typed\r\n\ufeff\tkeep exact agy bytes "
	resolve := func(string) (agyOwnerBinding, error) {
		return owner, nil
	}
	var output bytes.Buffer
	if code := agyPromptHookWithResolver(bytes.NewReader(agyHookInput(t, words)), &output, fixedAgyEventID, resolve); code != 0 || output.Len() != 0 {
		t.Fatalf("hook code = %d, output = %q", code, output.String())
	}
	eventID, _ := fixedAgyEventID(time.Time{})
	record, err := instruction.Lookup(fixture.root, "", eventID)
	if err != nil || record.Words != words || !record.Verify().OwnerVerified {
		t.Fatalf("record = %#v, verification = %#v, %v", record, record.Verify(), err)
	}
	if record.Capture.Source.Harness != "agy" || record.Capture.Source.Method != "UserPromptSubmit" || record.Capture.Source.NativeSession != agyTestConversation {
		t.Fatalf("proof = %#v", record.Capture.Source)
	}
}

func TestAgyPromptHookRefusesDifferentConfigSeat(t *testing.T) {
	fixture, owner := agyCaptureFixture(t)
	fixture.config.Enabled = false
	fixture.saveConfig(t)
	other := fixture.config
	other.Seat = "other"
	other.Enabled = true
	if err := instruction.WriteCaptureConfig(fixture.root, other); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if code := agyPromptHookWithResolver(bytes.NewReader(agyHookInput(t, "must stay with the resolved seat")), &output, fixedAgyEventID,
		func(string) (agyOwnerBinding, error) { return owner, nil }); code != 0 || output.Len() != 0 {
		t.Fatalf("hook code = %d, output = %q", code, output.String())
	}
	eventID, _ := fixedAgyEventID(time.Time{})
	if _, err := instruction.Lookup(fixture.root, "", eventID); !errors.Is(err, instruction.ErrNotFound) {
		t.Fatalf("different config seat received agy evidence: %v", err)
	}
}

func TestAgyPromptHookAnswersDoctorProbe(t *testing.T) {
	t.Setenv(hookProbeEnv, "1")
	called := false
	var output bytes.Buffer
	if code := agyPromptHookWithResolver(bytes.NewReader(nil), &output, fixedAgyEventID,
		func(string) (agyOwnerBinding, error) { called = true; return agyOwnerBinding{}, nil }); code != 0 || output.String() != "amq-remote "+version+"\n" {
		t.Fatalf("doctor probe code = %d, output = %q", code, output.String())
	}
	if called {
		t.Fatal("doctor probe resolved an owner without prompt input")
	}
}

// Review finding: a non-macOS install succeeded and captured nothing.
func TestAgyInstallRefusesNonDarwin(t *testing.T) {
	oldGOOS := agyCaptureGOOS
	agyCaptureGOOS = "linux"
	t.Cleanup(func() { agyCaptureGOOS = oldGOOS })
	home := t.TempDir()
	t.Setenv("HOME", home)
	var output bytes.Buffer
	if code := agySubcommand([]string{"install-prompt-hook"}, strings.NewReader(""), &output); code == 0 {
		t.Fatal("non-macOS install succeeded")
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("refused install wrote files: %v, %v", entries, err)
	}
}

func TestAgyIdentityRequiresParentOwnerAndCurrentConversation(t *testing.T) {
	parent := launch.HolderIdentity{PID: 4242, ProcessStart: "start", BootID: "boot"}
	child := launch.HolderIdentity{PID: 4243, ProcessStart: "child-start", BootID: "boot"}
	record := execidentity.Record{Harness: "agy", Root: "/root", RootID: "root-id", Me: "lead", Holder: parent}
	newResolver := func() agyIdentityResolver {
		return agyIdentityResolver{
			lookupProcess: func(launch.HolderIdentity) (execidentity.Entry, bool, error) {
				return execidentity.Entry{Record: record, Current: true}, true, nil
			},
			currentBinding: func(string, string, string, string) (agyidentity.BindingRecord, bool, error) {
				return agyidentity.BindingRecord{Root: record.Root, RootID: record.RootID, Me: record.Me, ConversationID: agyTestConversation}, true, nil
			},
			readOwner:     func(string, string) (launch.HolderIdentity, bool) { return parent, true },
			inspectHolder: func(launch.HolderIdentity) (launch.LeaseState, string) { return launch.LeaseValid, "" },
			directChild:   func(launch.HolderIdentity, launch.HolderIdentity) bool { return true },
		}
	}
	if owner, err := newResolver().resolve(parent, child, agyTestConversation); err != nil || owner.root != record.Root || owner.seat != record.Me {
		t.Fatalf("valid agy identity = %+v, %v", owner, err)
	}
	relay := newResolver()
	relay.lookupProcess = func(launch.HolderIdentity) (execidentity.Entry, bool, error) {
		return execidentity.Entry{}, false, nil
	}
	relay.relayMode = func() bool { return true }
	if _, err := relay.resolve(parent, child, agyTestConversation); err == nil || !strings.Contains(err.Error(), "OSC relay mode") {
		t.Fatalf("OSC relay refusal = %v", err)
	}
}
