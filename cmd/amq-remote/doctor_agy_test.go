//go:build darwin

package main

import (
	"os"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	remoteagy "github.com/avivsinai/agent-message-queue/internal/remote/agy"
)

func liveRootID(t *testing.T, fixture *verifiedPromptFixture) string {
	t.Helper()
	rootID, err := fsq.StableTreeIdentity(fixture.rootPath)
	if err != nil {
		t.Fatal(err)
	}
	return rootID
}

func publishAgyConversation(t *testing.T, fixture *verifiedPromptFixture, conversation, rootID string) {
	t.Helper()
	if err := harnessidentity.AgyPublishBinding(harnessidentity.AgyBindingRecord{
		ConversationID: conversation, AppDataDir: fixture.home,
		Root: fixture.rootPath, BaseRoot: fixture.rootPath, Me: "lead", RootID: rootID, BaseRootID: rootID,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorAgySkipsMissingHookBeforeOptIn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	notes := 0
	row := doctorAgyPromptHook(home, func(_, _, _, _ string) {}, func(_, _, _, _ string) { notes++ })
	if len(row) != 0 || notes != 0 {
		t.Fatalf("doctor reported an absent agy integration: row = %+v, notes = %d", row, notes)
	}
}

func TestDoctorAgyReportsMissingHookAfterCaptureOptIn(t *testing.T) {
	fixture := agyCaptureFixture(t)
	publishAgyConversation(t, fixture, agyTestConversation, liveRootID(t, fixture))
	notes := 0
	row := doctorAgyPromptHook(fixture.home, func(_, _, _, _ string) {}, func(_, _, _, _ string) { notes++ })
	if row["state"] != remoteagy.PluginMissing || notes == 0 {
		t.Fatalf("opted-in doctor row = %+v, notes = %d", row, notes)
	}
}

// Review finding: doctor did not show that the enabled conversation was not
// the current agy binding, treated plugin installation as proof of loading, and
// named a remedy command that does not exist.
func TestDoctorAgyReportsConversationMismatchAndLoadingLimit(t *testing.T) {
	fixture := agyCaptureFixture(t)
	fixture.config.NativeSession = "01a165af-5f6d-7270-bb60-671490b46ea2"
	fixture.saveConfig(t)
	publishAgyConversation(t, fixture, agyTestConversation, liveRootID(t, fixture))
	if _, err := remoteagy.InstallPromptPlugin(fixture.home, "/stable/amq-remote"); err != nil {
		t.Fatal(err)
	}
	plugin, err := remoteagy.InspectPromptPlugin(fixture.home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plugin.Command, []byte("#!/bin/sh\nprintf 'amq-remote "+version+"\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	var notes []string
	row := doctorAgyPromptHook(fixture.home, func(_, _, detail, _ string) { t.Fatalf("doctor failure = %s", detail) },
		func(_, _, detail, remedy string) { notes = append(notes, detail+"; "+remedy) })
	if row["conversation"] != "mismatch" || row["plugin_loading"] != "service-controlled" || row["probe"] != probeOK {
		t.Fatalf("doctor row = %+v", row)
	}
	joined := strings.Join(notes, "\n")
	if !strings.Contains(joined, "differs from current agy conversation") || !strings.Contains(joined, "`amq instruction configure --harness agy ") || !strings.Contains(joined, "may not load Agent Plugins") {
		t.Fatalf("doctor notes = %v", notes)
	}
}

// Review finding: the open conversation of a deleted and recreated root won
// over the seat's current one, and settings that name the root through a
// symlink did not count as enabled.
func TestDoctorAgyFindsCurrentConversationOfLiveRoot(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *verifiedPromptFixture)
	}{
		{"recreated root", func(t *testing.T, fixture *verifiedPromptFixture) {
			publishAgyConversation(t, fixture, "01a165af-5f6d-7270-bb60-671490b46ea9", "v1:darwin:1:2")
		}},
		{"linked settings", func(t *testing.T, fixture *verifiedPromptFixture) {
			link, linked := linkedAgyRoot(t, fixture)
			fixture.config.RootNamespace = link
			if err := instruction.WriteCaptureConfig(linked, fixture.config); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := agyCaptureFixture(t)
			tc.setup(t, fixture)
			publishAgyConversation(t, fixture, agyTestConversation, liveRootID(t, fixture))
			row := doctorAgyPromptHook(fixture.home, func(_, _, _, _ string) {}, func(_, _, _, _ string) {})
			if row["state"] != remoteagy.PluginMissing || row["conversation"] != nil {
				t.Fatalf("doctor row = %+v, want enabled capture with a current conversation", row)
			}
		})
	}
}

func TestDoctorAgyPromptHookProbe(t *testing.T) {
	for _, tc := range []struct {
		name       string
		script     string
		wantProbe  string
		wantFailed bool
	}{
		{name: "current receiver", script: "#!/bin/sh\nprintf 'amq-remote probe-version\\n'\n", wantProbe: probeOK},
		{name: "missing stable binary", script: "#!/bin/sh\nexit 0\n", wantProbe: probeClosed, wantFailed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if _, err := remoteagy.InstallPromptPlugin(home, "/stable/amq-remote"); err != nil {
				t.Fatal(err)
			}
			plugin, err := remoteagy.InspectPromptPlugin(home)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(plugin.Command, []byte(tc.script), 0o700); err != nil {
				t.Fatal(err)
			}
			var failures, notes []string
			fail := func(_, _, detail, _ string) { failures = append(failures, detail) }
			note := func(_, _, detail, _ string) { notes = append(notes, detail) }
			row := doctorAgyPromptHook(home, fail, note)
			if row["probe"] != tc.wantProbe || (len(failures) != 0) != tc.wantFailed {
				t.Fatalf("doctor row = %+v, failures = %v", row, failures)
			}
			if !tc.wantFailed && len(notes) == 0 {
				t.Fatal("rolling-version probe did not leave an upgrade note")
			}
		})
	}
}
