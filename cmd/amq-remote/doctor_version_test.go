package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

func TestDoctorNotesAnEndpointOfAnotherVersion(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	notes := func(reported string, upgrade *selfupgrade.Status) string {
		root, err := os.MkdirTemp("", "dev")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(root) })
		stateDir := filepath.Join(root, stateDirName)
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			t.Fatal(err)
		}
		srv, err := ipc.Listen(stateDir, nil)
		if err != nil {
			t.Fatal(err)
		}
		srv.SetVersion(reported)
		if upgrade != nil {
			srv.SetSelfUpgrade(func() *selfupgrade.Status { return upgrade })
		}
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go func() { _ = srv.Serve(ctx) }()
		var notes []string
		noteEndpointVersion(func(_, _, detail, _ string) { notes = append(notes, detail) }, root, stateDir)
		return strings.Join(notes, "\n")
	}
	for _, tc := range []struct {
		name    string
		version string
		upgrade *selfupgrade.Status
		want    []string
	}{
		{name: "sameReleaseDisabled", version: version, upgrade: &selfupgrade.Status{DisabledReason: "--no-self-upgrade"}, want: []string{}},
		{name: "predates", version: "0.0.1", want: []string{"predates automatic self-refresh", "later upgrades apply automatically"}},
		{name: "disabled", version: "0.0.1", upgrade: &selfupgrade.Status{DisabledReason: "--no-self-upgrade"}, want: []string{"self-upgrade disabled (--no-self-upgrade)", "restart onto"}},
		{name: "enabled", version: "0.0.1", upgrade: &selfupgrade.Status{Enabled: true}, want: []string{"will refresh to", "when idle"}},
		{name: "waitingPage", version: "0.0.1", upgrade: &selfupgrade.Status{Enabled: true, WaitingOn: "unread local confirmation page outcome"}, want: []string{"will refresh to", "waits for unread local confirmation page outcome"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := notes(tc.version, tc.upgrade)
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("notice = %q, missing %q", got, want)
				}
			}
			if tc.version == version && got != "" {
				t.Errorf("same-release notice = %q, want none", got)
			}
		})
	}
}
