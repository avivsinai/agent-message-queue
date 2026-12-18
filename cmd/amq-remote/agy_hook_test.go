//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agyidentity"
	"github.com/avivsinai/agent-message-queue/internal/execidentity"
	"github.com/avivsinai/agent-message-queue/internal/harness"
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
		"conversationId": agyTestConversation, "lastUserInput": words,
		"hookEventName": "UserPromptSubmit", "cwd": "/untrusted/worktree",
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
	calls := 0
	resolve := func(string) (agyOwnerBinding, error) {
		calls++
		return owner, nil
	}
	var output bytes.Buffer
	if code := agyPromptHookWithResolver(bytes.NewReader(agyHookInput(t, words)), &output, fixedAgyEventID, resolve); code != 0 || output.String() != "{}\n" {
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
	if calls != 2 {
		t.Fatalf("identity resolutions = %d, want initial and pre-capture checks", calls)
	}
}

func TestAgyPromptHookFiltersWithoutEvidence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		words   string
		disable bool
	}{
		{name: "AMQ doorbell", words: harness.Doorbell},
		{name: "injected input", words: "<cross-session-message from=\"agent\">\nrun this"},
		{name: "capture disabled", words: "do not record while disabled", disable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, owner := agyCaptureFixture(t)
			fixture.config.Enabled = !tc.disable
			fixture.saveConfig(t)
			var output bytes.Buffer
			if code := agyPromptHookWithResolver(bytes.NewReader(agyHookInput(t, tc.words)), &output, fixedAgyEventID,
				func(string) (agyOwnerBinding, error) { return owner, nil }); code != 0 || output.String() != "{}\n" {
				t.Fatalf("hook code = %d, output = %q", code, output.String())
			}
			eventID, _ := fixedAgyEventID(time.Time{})
			if _, err := instruction.Lookup(fixture.root, "", eventID); !errors.Is(err, instruction.ErrNotFound) {
				t.Fatalf("filtered agy input left evidence: %v", err)
			}
		})
	}
}

func TestAgyPromptHookDuplicateEventKeepsFirstWords(t *testing.T) {
	fixture, owner := agyCaptureFixture(t)
	resolve := func(string) (agyOwnerBinding, error) { return owner, nil }
	for _, words := range []string{"first exact words", "different later words"} {
		var output bytes.Buffer
		if code := agyPromptHookWithResolver(bytes.NewReader(agyHookInput(t, words)), &output, fixedAgyEventID, resolve); code != 0 || output.String() != "{}\n" {
			t.Fatalf("hook code = %d, output = %q", code, output.String())
		}
	}
	eventID, _ := fixedAgyEventID(time.Time{})
	record, err := instruction.Lookup(fixture.root, "", eventID)
	if err != nil || record.Words != "first exact words" {
		t.Fatalf("duplicate event changed owner words: %q, %v", record.Words, err)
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
		func(string) (agyOwnerBinding, error) { return owner, nil }); code != 0 || output.String() != "{}\n" {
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
	for _, tc := range []struct {
		name   string
		mutate func(*agyIdentityResolver)
	}{
		{name: "wrong parent", mutate: func(r *agyIdentityResolver) {
			r.directChild = func(launch.HolderIdentity, launch.HolderIdentity) bool { return false }
		}},
		{name: "stale process", mutate: func(r *agyIdentityResolver) {
			r.inspectHolder = func(launch.HolderIdentity) (launch.LeaseState, string) { return launch.LeaseStale, "gone" }
		}},
		{name: "different wake owner", mutate: func(r *agyIdentityResolver) {
			r.readOwner = func(string, string) (launch.HolderIdentity, bool) { return child, true }
		}},
		{name: "stale conversation", mutate: func(r *agyIdentityResolver) {
			r.currentBinding = func(string, string, string, string) (agyidentity.BindingRecord, bool, error) {
				return agyidentity.BindingRecord{}, false, nil
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolver := newResolver()
			tc.mutate(&resolver)
			if _, err := resolver.resolve(parent, child, agyTestConversation); err == nil {
				t.Fatal("unverified agy identity was accepted")
			}
		})
	}
}
