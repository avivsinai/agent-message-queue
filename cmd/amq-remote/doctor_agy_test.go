//go:build unix

package main

import (
	"os"
	"testing"

	remoteagy "github.com/avivsinai/agent-message-queue/internal/remote/agy"
)

func TestDoctorAgySkipsMissingHookWithoutAgy(t *testing.T) {
	t.Setenv("PATH", "")
	notes := 0
	row := doctorAgyPromptHook(t.TempDir(), func(_, _, _, _ string) {}, func(_, _, _, _ string) { notes++ })
	if len(row) != 0 || notes != 0 {
		t.Fatalf("doctor reported an absent agy integration: row = %+v, notes = %d", row, notes)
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
		{name: "missing stable binary", script: "#!/bin/sh\nprintf '{}\\n'\n", wantProbe: probeClosed, wantFailed: true},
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
