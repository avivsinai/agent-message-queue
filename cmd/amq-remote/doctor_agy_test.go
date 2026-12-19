//go:build darwin

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/agyidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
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
	if err := agyidentity.PublishBinding(agyidentity.BindingRecord{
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
