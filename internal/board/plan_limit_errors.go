package board

import facts "github.com/avivsinai/agent-message-queue/usage"

func publicPlanFailureReason(failure facts.Failure) string {
	switch failure.Code {
	case facts.FailNotInstalled:
		return "not installed"
	case facts.FailUnsupportedPlatform:
		return "unsupported platform"
	case facts.FailUnsupportedVersion:
		return "unsupported version"
	case facts.FailTimeout:
		return "command timed out"
	case facts.FailOutputLimit:
		return "output limit"
	case facts.FailExit:
		return "command failed"
	case facts.FailMalformed:
		return "malformed response"
	case facts.FailRPC:
		return "RPC error"
	case facts.FailNotLoggedIn:
		return "not logged in"
	case facts.FailHomeMismatch:
		return "home mismatch"
	case facts.FailJournal:
		return "journal unreadable"
	case facts.FailJournalRecovered:
		return "journal recovered"
	case facts.FailReservation:
		return "collection reservation failed"
	case facts.FailCacheRead:
		return "usage cache unreadable"
	case facts.FailCacheWrite:
		return "usage cache write failed"
	case facts.FailLock:
		return "usage lock unavailable"
	default:
		return "collection failed"
	}
}
