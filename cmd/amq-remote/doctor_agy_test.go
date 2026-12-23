//go:build darwin

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	remoteagy "github.com/avivsinai/agent-message-queue/internal/remote/agy"
)

func TestDoctorAgySkipsMissingHookBeforeOptIn(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	notes := 0
	row := doctorAgyPromptHook(t.TempDir(), func(_, _, _, _ string) {}, func(_, _, _, _ string) { notes++ })
	if len(row) != 0 || notes != 0 {
		t.Fatalf("doctor reported an absent agy integration: row = %+v, notes = %d", row, notes)
	}
}

func TestDoctorAgyReportsMissingHookAfterCaptureOptIn(t *testing.T) {
	fixture, _ := agyCaptureFixture(t)
	rootID, err := fsq.StableTreeIdentity(fixture.rootPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := harnessidentity.AgyPublishBinding(harnessidentity.AgyBindingRecord{
		ConversationID: agyTestConversation, AppDataDir: fixture.home,
		Root: fixture.rootPath, BaseRoot: fixture.rootPath, Me: "lead", RootID: rootID, BaseRootID: rootID,
	}); err != nil {
		t.Fatal(err)
	}
	notes := 0
	row := doctorAgyPromptHook(fixture.home, func(_, _, _, _ string) {}, func(_, _, _, _ string) { notes++ })
	if row["state"] != remoteagy.PluginMissing || notes == 0 {
		t.Fatalf("opted-in doctor row = %+v, notes = %d", row, notes)
	}
}

// Review finding: doctor did not show that the enabled conversation was not
// the current agy binding, and treated plugin installation as proof of loading.
func TestDoctorAgyReportsConversationMismatchAndLoadingLimit(t *testing.T) {
	fixture, _ := agyCaptureFixture(t)
	fixture.config.NativeSession = "01a165af-5f6d-7270-bb60-671490b46ea2"
	fixture.saveConfig(t)
	rootID, err := fsq.StableTreeIdentity(fixture.rootPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := harnessidentity.AgyPublishBinding(harnessidentity.AgyBindingRecord{
		ConversationID: agyTestConversation, AppDataDir: fixture.home,
		Root: fixture.rootPath, BaseRoot: fixture.rootPath, Me: "lead", RootID: rootID, BaseRootID: rootID,
	}); err != nil {
		t.Fatal(err)
	}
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
		func(_, _, detail, _ string) { notes = append(notes, detail) })
	if row["conversation"] != "mismatch" || row["plugin_loading"] != "service-controlled" || row["probe"] != probeOK {
		t.Fatalf("doctor row = %+v", row)
	}
	joined := strings.Join(notes, "\n")
	if !strings.Contains(joined, "differs from current agy conversation") || !strings.Contains(joined, "may not load Agent Plugins") {
		t.Fatalf("doctor notes = %v", notes)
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
