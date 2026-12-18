package main

import (
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

// Regression: PR #2695 review (comment 7822772216), only capable releases may report a pending refresh.
func TestBoardSelfRefreshCapabilityUsesRunningRelease(t *testing.T) {
	if boardSelfRefreshCapable("0.226.0") || !boardSelfRefreshCapable("0.227.0") {
		t.Fatal("running release capability does not match the self-refresh boundary")
	}
}

func TestOlderPublisherNoticesAllCapabilityStates(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(selfupgrade.EnvNoSelfUpgrade, "")
	tests := []struct {
		name, publisher, reader, want string
		capable                       bool
		switchOff                     bool
	}{
		{
			name:      "evidence absent means publisher predates self refresh",
			publisher: "0.200.0", reader: "0.201.0", capable: false,
			want: "published by amq-board 0.200.0, which predates self-refresh; run amq-board service restart once to move to 0.201.0",
		},
		{
			name:      "capable switch off names source and restart command",
			publisher: "0.200.0", reader: "0.201.0", capable: true, switchOff: true,
			want: "published by amq-board 0.200.0; installed is 0.201.0; self-refresh is off (AMQ_NO_SELF_UPGRADE); run amq-board service restart to move to 0.201.0",
		},
		{
			name:      "capable switch on takes newer release next pass",
			publisher: "0.200.0", reader: "0.201.0", capable: true,
			want: "published by amq-board 0.200.0; the watch takes 0.201.0 by itself at its next pass",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.switchOff {
				t.Setenv(selfupgrade.EnvNoSelfUpgrade, "1")
			}
			got := OlderPublisherNoticeWithCapability(test.publisher, test.reader, test.capable)
			if got != test.want {
				t.Fatalf("notice = %q; want %q", got, test.want)
			}
		})
	}
	if got := OlderPublisherNoticeWithCapability("0.201.0", "0.201.0", true); got != "" {
		t.Fatalf("same-version notice = %q, want none", got)
	}
	got := OlderPublisherNoticeWithCapability("0.200.0", "0.201.0", true)
	if strings.Count(got, "0.200.0") != 1 || strings.Count(got, "0.201.0") != 1 {
		t.Fatalf("switch-on notice versions = %q", got)
	}
}
