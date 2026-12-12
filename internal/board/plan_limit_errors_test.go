package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	facts "github.com/avivsinai/agent-message-queue/usage"
)

func TestPublicPlanFailureReasonUsesClosedCodes(t *testing.T) {
	for _, test := range []struct{ code, want string }{
		{facts.FailNotInstalled, "not installed"},
		{facts.FailUnsupportedPlatform, "unsupported platform"},
		{facts.FailUnsupportedVersion, "unsupported version"},
		{facts.FailTimeout, "command timed out"},
		{facts.FailOutputLimit, "output limit"},
		{facts.FailExit, "command failed"},
		{facts.FailMalformed, "malformed response"},
		{facts.FailRPC, "RPC error"},
		{facts.FailNotLoggedIn, "not logged in"},
		{facts.FailHomeMismatch, "home mismatch"},
		{facts.FailJournal, "journal unreadable"},
		{facts.FailJournalRecovered, "journal recovered"},
		{facts.FailReservation, "collection reservation failed"},
		{facts.FailCacheRead, "usage cache unreadable"},
		{facts.FailCacheWrite, "usage cache write failed"},
		{facts.FailLock, "usage lock unavailable"},
		{"unrecognized", "collection failed"},
	} {
		if got := publicPlanFailureReason(facts.Failure{Code: test.code, Detail: "open /private/usage"}); got != test.want {
			t.Errorf("%s reason = %q, want %q", test.code, got, test.want)
		}
	}
}

func TestPlanLimitFailureDoesNotPublishRawDetail(t *testing.T) {
	const private = "/private/usage/cache"
	failures := []facts.Fact[facts.Failure]{{Value: facts.Failure{Code: facts.FailCacheRead, Detail: "open " + private + ": permission denied"}, Evidence: facts.Evidence{ObservedAt: time.Now()}}}
	limits := renderPlanLimits(nil, facts.Result{}, failures, usage.Codex, "/private/home", time.Now())
	if len(limits) != 1 || limits[0].Reason != "plan facts not read (usage cache unreadable)" {
		t.Fatalf("limits = %+v", limits)
	}
	if strings.Contains(limits[0].Reason, private) {
		t.Fatalf("raw cache path reached the public reason: %q", limits[0].Reason)
	}
}
