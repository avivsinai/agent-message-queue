//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
)

const agyTestConversation = "01a165af-5f6d-7270-bb60-671490b46ea1"

// agyCaptureFixture enables agy capture for the seat of this test's parent
// process, and makes that process the seat's proved agy process.
func agyCaptureFixture(t *testing.T) *verifiedPromptFixture {
	t.Helper()
	fixture := newVerifiedPromptFixture(t)
	fixture.config.Harness = "agy"
	fixture.config.NativeSession = agyTestConversation
	fixture.config.TargetID = "agy:lead"
	fixture.config.Instance = "wake-owner"
	fixture.saveConfig(t)
	parent, err := launch.HolderOf(os.Getppid())
	if err != nil {
		t.Fatal(err)
	}
	live := liveAgyIdentity
	t.Cleanup(func() { liveAgyIdentity = live })
	liveAgyIdentity.lookupProcess = func(launch.HolderIdentity) (harnessidentity.ExecEntry, bool, error) {
		return agyExecEntry(fixture.rootPath, parent), true, nil
	}
	liveAgyIdentity.currentBinding = func(root, rootID, me, conversation string) (harnessidentity.AgyBindingRecord, bool, error) {
		return harnessidentity.AgyBindingRecord{Root: root, BaseRoot: root, RootID: rootID, Me: me, ConversationID: conversation}, true, nil
	}
	liveAgyIdentity.readOwner = func(string, string) (launch.HolderIdentity, bool) { return parent, true }
	liveAgyIdentity.inspectHolder = func(launch.HolderIdentity) (launch.LeaseState, string) { return launch.LeaseValid, "" }
	liveAgyIdentity.directChild = func(launch.HolderIdentity, launch.HolderIdentity) bool { return true }
	liveAgyIdentity.relayMode = func() bool { return false }
	return fixture
}

func agyExecEntry(root string, holder launch.HolderIdentity) harnessidentity.ExecEntry {
	return harnessidentity.ExecEntry{Current: true, Record: harnessidentity.ExecRecord{
		Harness: "agy", Root: root, BaseRoot: root, RootID: "root-id", Me: "lead", Holder: holder,
	}}
}

func noAgyRecord(launch.HolderIdentity) (harnessidentity.ExecEntry, bool, error) {
	return harnessidentity.ExecEntry{}, false, nil
}

// runAgyHook runs the hook as agy does and returns its stdout and stderr.
func runAgyHook(t *testing.T, raw []byte) (string, string) {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	stderr := os.Stderr
	os.Stderr = file
	defer func() { os.Stderr = stderr }()
	var output bytes.Buffer
	code := agyPromptHook(bytes.NewReader(raw), &output, fixedAgyEventID)
	os.Stderr = stderr
	if code != 0 {
		t.Fatalf("hook code = %d", code)
	}
	diagnostics, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return output.String(), string(diagnostics)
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
	fixture := agyCaptureFixture(t)
	words := "source_native_text=typed\r\n\ufeff\tkeep exact agy bytes "
	if output, _ := runAgyHook(t, agyHookInput(t, words)); output != "" {
		t.Fatalf("hook output = %q", output)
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

// Review finding: the user-level plugin wrote a refusal for every prompt of
// each agy session that is not an AMQ seat or has no enabled capture.
func TestAgyPromptHookIsQuietWithoutEnabledCapture(t *testing.T) {
	prompt := agyHookInput(t, "private words")
	for _, tc := range []struct {
		name  string
		raw   []byte
		setup func(*testing.T, *verifiedPromptFixture)
	}{
		{"not a seat", prompt, func(*testing.T, *verifiedPromptFixture) { liveAgyIdentity.lookupProcess = noAgyRecord }},
		{"nested agy in the seat's tool shell", prompt, func(t *testing.T, fixture *verifiedPromptFixture) {
			t.Setenv(sessionpin.EnvRoot, fixture.rootPath)
			t.Setenv(sessionpin.EnvMe, "lead")
			liveAgyIdentity.lookupProcess = noAgyRecord
			liveAgyIdentity.readOwner = func(string, string) (launch.HolderIdentity, bool) {
				return launch.HolderIdentity{PID: 4242, ProcessStart: "seat", BootID: "boot"}, true
			}
		}},
		{"not a seat with terminal relay set", prompt, func(*testing.T, *verifiedPromptFixture) {
			liveAgyIdentity.lookupProcess = noAgyRecord
			liveAgyIdentity.relayMode = func() bool { return true }
		}},
		{"not a seat with an unreadable payload", []byte(`{"prompt":"private words"`), func(*testing.T, *verifiedPromptFixture) { liveAgyIdentity.lookupProcess = noAgyRecord }},
		{"seat with capture off and no recorded conversation", prompt, func(t *testing.T, fixture *verifiedPromptFixture) {
			fixture.config.Enabled = false
			fixture.saveConfig(t)
			liveAgyIdentity.currentBinding = func(string, string, string, string) (harnessidentity.AgyBindingRecord, bool, error) {
				return harnessidentity.AgyBindingRecord{}, false, nil
			}
		}},
		// Review finding: settings that do not enable agy capture gave a refusal
		// when they were not valid for the seat's queue root.
		{"moved root with capture off", prompt, func(t *testing.T, fixture *verifiedPromptFixture) {
			fixture.config.Enabled = false
			moveAgyRoot(t, fixture)
		}},
		{"moved root with capture for another harness", prompt, func(t *testing.T, fixture *verifiedPromptFixture) {
			fixture.config.Harness = "claude"
			moveAgyRoot(t, fixture)
		}},
		{"queue root does not exist", prompt, func(t *testing.T, fixture *verifiedPromptFixture) {
			lookupAgySeatAt(filepath.Join(fixture.rootPath, "absent"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.setup(t, agyCaptureFixture(t))
			if output, diagnostics := runAgyHook(t, tc.raw); output != "" || diagnostics != "" {
				t.Fatalf("hook output = %q, diagnostics = %q", output, diagnostics)
			}
		})
	}
}

// moveAgyRoot copies the fixture's settings to a new root, which they do not
// name, and moves the seat there.
func moveAgyRoot(t *testing.T, fixture *verifiedPromptFixture) {
	t.Helper()
	fixture.saveConfig(t)
	moved := filepath.Join(canonicalTempDir(t), "moved")
	if err := os.CopyFS(moved, os.DirFS(fixture.rootPath)); err != nil {
		t.Fatal(err)
	}
	lookupAgySeatAt(moved)
}

func lookupAgySeatAt(root string) {
	liveAgyIdentity.lookupProcess = func(holder launch.HolderIdentity) (harnessidentity.ExecEntry, bool, error) {
		return agyExecEntry(root, holder), true, nil
	}
}

// publishAgyLaunch records one launch of the fixture's seat in the real store.
func publishAgyLaunch(t *testing.T, fixture *verifiedPromptFixture, holder launch.HolderIdentity) {
	t.Helper()
	record := agyExecEntry(fixture.rootPath, holder).Record
	record.StartUnix, record.BaseRootID = 1, record.RootID
	if err := harnessidentity.ExecPublish(record); err != nil {
		t.Fatal(err)
	}
}

// Review finding: with enabled capture, a different target or instance lost
// the words with no reason, and a diagnostic could disclose the prompt.
func TestAgyPromptHookGivesOneReasonWhenWordsAreNotSaved(t *testing.T) {
	const words = "private words"
	prompt := agyHookInput(t, words)
	configure := func(change func(*instruction.CaptureConfig)) func(*testing.T, *verifiedPromptFixture) {
		return func(t *testing.T, fixture *verifiedPromptFixture) {
			change(&fixture.config)
			fixture.saveConfig(t)
		}
	}
	for _, tc := range []struct {
		name  string
		raw   []byte
		setup func(*testing.T, *verifiedPromptFixture)
		want  string
	}{
		{"different target", prompt, configure(func(cfg *instruction.CaptureConfig) { cfg.TargetID = "agy:other" }), "configured target"},
		{"different instance", prompt, configure(func(cfg *instruction.CaptureConfig) { cfg.Instance = "other" }), "configured instance"},
		{"different conversation", prompt, configure(func(cfg *instruction.CaptureConfig) {
			cfg.NativeSession = "01a165af-5f6d-7270-bb60-671490b46ea2"
		}), "configured conversation differs"},
		{"conversation not recorded", prompt, func(*testing.T, *verifiedPromptFixture) {
			liveAgyIdentity.currentBinding = func(string, string, string, string) (harnessidentity.AgyBindingRecord, bool, error) {
				return harnessidentity.AgyBindingRecord{}, false, nil
			}
		}, "conversation"},
		{"parent is not the wake owner", prompt, func(*testing.T, *verifiedPromptFixture) {
			liveAgyIdentity.readOwner = func(string, string) (launch.HolderIdentity, bool) { return launch.HolderIdentity{}, false }
		}, "wake owner"},
		// Review finding: a second launch of the handle, or a launch record that
		// cannot be read, lost the words with no reason.
		{"later launch of the handle", prompt, func(t *testing.T, fixture *verifiedPromptFixture) {
			parent, err := launch.HolderOf(os.Getppid())
			if err != nil {
				t.Fatal(err)
			}
			publishAgyLaunch(t, fixture, parent)
			publishAgyLaunch(t, fixture, launch.HolderIdentity{PID: 4242, ProcessStart: "later", BootID: parent.BootID})
			liveAgyIdentity.lookupProcess = harnessidentity.LookupProcess
		}, "not the seat's current AMQ launch"},
		// Review finding: a launch that could not write its record lost the
		// words with no reason.
		{"no launch record", prompt, func(t *testing.T, fixture *verifiedPromptFixture) {
			t.Setenv(sessionpin.EnvRoot, fixture.rootPath)
			t.Setenv(sessionpin.EnvMe, "lead")
			liveAgyIdentity.lookupProcess = noAgyRecord
		}, "no launch record"},
		{"unreadable launch record", prompt, func(t *testing.T, fixture *verifiedPromptFixture) {
			t.Setenv(sessionpin.EnvRoot, fixture.rootPath)
			t.Setenv(sessionpin.EnvMe, "lead")
			liveAgyIdentity.lookupProcess = func(launch.HolderIdentity) (harnessidentity.ExecEntry, bool, error) {
				return harnessidentity.ExecEntry{}, false, os.ErrPermission
			}
		}, "launch record"},
		{"settings cannot be decoded", prompt, func(t *testing.T, fixture *verifiedPromptFixture) {
			path := filepath.Join(fixture.rootPath, "agents", "lead", "extensions", "instructions", "capture.json")
			if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "capture settings"},
		{"malformed payload", []byte(`{"prompt":"private words"`), func(*testing.T, *verifiedPromptFixture) {}, "payload cannot be read"},
		{"oversized payload", bytes.Repeat([]byte("x"), 6<<20+1), func(*testing.T, *verifiedPromptFixture) {}, "payload cannot be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := agyCaptureFixture(t)
			tc.setup(t, fixture)
			output, diagnostics := runAgyHook(t, tc.raw)
			if output != "" || strings.Count(diagnostics, "\n") != 1 || !strings.Contains(diagnostics, tc.want) || strings.Contains(diagnostics, words) {
				t.Fatalf("hook output = %q, diagnostics = %q, want one line with %q", output, diagnostics, tc.want)
			}
			eventID, _ := fixedAgyEventID(time.Time{})
			if _, err := instruction.Lookup(fixture.root, "", eventID); !errors.Is(err, instruction.ErrNotFound) {
				t.Fatalf("refused prompt left evidence: %v", err)
			}
		})
	}
}

// Review finding: a seat root and capture settings that name one directory in
// different spellings lost the words.
func TestAgyPromptHookSavesThroughLinkedRoot(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		linkedSeat, linkedConf bool
	}{
		{"linked seat", true, false},
		{"linked settings", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := agyCaptureFixture(t)
			link, linked := linkedAgyRoot(t, fixture)
			reader := fixture.root
			if tc.linkedConf {
				reader = linked
				fixture.config.RootNamespace = link
				if err := instruction.WriteCaptureConfig(linked, fixture.config); err != nil {
					t.Fatal(err)
				}
			}
			if tc.linkedSeat {
				lookup := liveAgyIdentity.lookupProcess
				liveAgyIdentity.lookupProcess = func(holder launch.HolderIdentity) (harnessidentity.ExecEntry, bool, error) {
					entry, current, err := lookup(holder)
					entry.Record.Root, entry.Record.BaseRoot = link, link
					return entry, current, err
				}
			}
			_, diagnostics := runAgyHook(t, agyHookInput(t, "typed words"))
			eventID, _ := fixedAgyEventID(time.Time{})
			record, err := instruction.Lookup(reader, "", eventID)
			if err != nil || !record.Verify().OwnerVerified {
				t.Fatalf("verification = %+v, %v, diagnostics = %q", record.Verify(), err, diagnostics)
			}
		})
	}
}

// linkedAgyRoot opens the fixture root through a symlink.
func linkedAgyRoot(t *testing.T, fixture *verifiedPromptFixture) (string, *fsq.DeliveryRoot) {
	t.Helper()
	link := filepath.Join(canonicalTempDir(t), "root-link")
	if err := os.Symlink(fixture.rootPath, link); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(link)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(link, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return link, root
}

// Review finding: a capture that outlived its deadline returned silently and
// could print a late reason after the timeout.
func TestAgyPromptHookDeadlineReportsOutcomeUnknown(t *testing.T) {
	agyCaptureFixture(t)
	release := make(chan struct{})
	defer close(release)
	liveAgyIdentity.currentBinding = func(string, string, string, string) (harnessidentity.AgyBindingRecord, bool, error) {
		<-release
		return harnessidentity.AgyBindingRecord{}, false, errors.New("late resolution")
	}
	output, diagnostics := runAgyHook(t, agyHookInput(t, "private words"))
	if want := "agy owner-input capture outcome unknown\n"; output != "" || diagnostics != want {
		t.Fatalf("hook output = %q, deadline diagnostics = %q, want %q", output, diagnostics, want)
	}
}

func TestAgyPromptHookAnswersDoctorProbe(t *testing.T) {
	agyCaptureFixture(t)
	t.Setenv(hookProbeEnv, "1")
	if output, diagnostics := runAgyHook(t, nil); output != "amq-remote "+version+"\n" || diagnostics != "" {
		t.Fatalf("doctor probe output = %q, diagnostics = %q", output, diagnostics)
	}
}

// A relayed seat is found above agy, and its refusal names the relay.
func TestAgyPromptHookNamesUnsupportedRelay(t *testing.T) {
	fixture := agyCaptureFixture(t)
	relay := launch.HolderIdentity{PID: 4242, ProcessStart: "relay", BootID: "boot"}
	liveAgyIdentity.relayMode = func() bool { return true }
	liveAgyIdentity.ancestors = func() []launch.HolderIdentity {
		return []launch.HolderIdentity{{PID: 4244}, {PID: 4243}, relay}
	}
	liveAgyIdentity.lookupProcess = func(holder launch.HolderIdentity) (harnessidentity.ExecEntry, bool, error) {
		return agyExecEntry(fixture.rootPath, relay), holder == relay, nil
	}
	if output, diagnostics := runAgyHook(t, agyHookInput(t, "private words")); output != "" || strings.Count(diagnostics, "\n") != 1 || !strings.Contains(diagnostics, "OSC relay mode is unsupported") {
		t.Fatalf("hook output = %q, relay diagnostics = %q", output, diagnostics)
	}
}
