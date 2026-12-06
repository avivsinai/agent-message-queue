package main

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

// bead agent-message-queue-ttue: the operator-facing publisher notice is
// the one surface under which the running watch's self-refresh plan is
// stated. The switch-on form commits to taking the installed release at
// the next quiet moment; the switch-off form names the source that turned
// it off and the explicit restart command. Both json and text output route
// through this single function.
func TestOlderPublisherNotice(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	base := func() time.Time { return time.Unix(0, 0) }
	_ = base
	t.Run("older publisher", func(t *testing.T) {
		// switch off by env so the source is named explicitly.
		t.Setenv("AMQ_NO_SELF_UPGRADE", "1")
		got := OlderPublisherNotice("0.200.0", "0.201.0")
		want := "the watch runs 0.200.0; installed is 0.201.0; self-refresh is off (AMQ_NO_SELF_UPGRADE); run amq-board service install to move to 0.201.0."
		if got != want {
			t.Fatalf("notice = %q, want %q", got, want)
		}
	})
	t.Run("older publisher switch on", func(t *testing.T) {
		got := OlderPublisherNotice("0.200.0", "0.201.0")
		want := "the watch runs 0.200.0; installed is 0.201.0; the watch takes 0.201.0 by itself at its next quiet moment."
		if got != want {
			t.Fatalf("notice = %q, want %q", got, want)
		}
	})
	t.Run("same version", func(t *testing.T) {
		got := OlderPublisherNotice("0.201.0", "0.201.0")
		if got != "" {
			t.Fatalf("same-version notice = %q, want none", got)
		}
	})
	t.Run("switch state", func(t *testing.T) {
		// sanity that the same NewKillSwitch(false, nil) report the notice
		// uses matches a direct probe; the publisher notice is what should
		// already be in JSON form for any top-level status.
		t.Setenv("AMQ_NO_SELF_UPGRADE", "true")
		off, source := selfupgrade.NewKillSwitch(false, nil).Off()
		if !off || source != "AMQ_NO_SELF_UPGRADE" {
			t.Fatalf("switch off source = %q, off = %t", source, off)
		}
	})
}

// OlderPublisherNotice should mention each version argument once and the
// running reader exactly once on the switch-on form (twice on the
// switch-off form, whose restart command re-names it for the operator).
func TestOlderPublisherNoticeVersionCounts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	got := OlderPublisherNotice("0.200.0", "0.201.0")
	if strings.Count(got, "0.200.0") != 1 || strings.Count(got, "0.201.0") != 2 {
		t.Fatalf("switch-on form repeated versions wrongly: %q", got)
	}
	t.Setenv("AMQ_NO_SELF_UPGRADE", "1")
	got = OlderPublisherNotice("0.200.0", "0.201.0")
	if strings.Count(got, "0.200.0") != 1 || strings.Count(got, "0.201.0") != 2 {
		t.Fatalf("switch-off form repeated versions wrongly: %q", got)
	}
}
