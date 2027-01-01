package board

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	facts "github.com/avivsinai/agent-message-queue/usage"
)

const (
	genericSourceFailure   = "source could not be read"
	genericCoverageFailure = "source coverage unavailable"
	genericCountFailure    = "mailbox count unavailable"
	genericLimitFailure    = "plan limit reason unavailable"
)

var (
	containerRef   = regexp.MustCompile(`^container:[0-9a-f]{12}$`)
	messageIDRef   = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	codexFormatRef = regexp.MustCompile(`^format goals_[0-9]+\.sqlite not supported$`)

	nativeFixedSourceReasons = []string{
		"sqlite3 not found",
		"codex home is unavailable", "codex home path is invalid", "codex home is absent", "goals_1.sqlite not found",
		"codex goals format not supported", "codex goals database is unreadable", "codex goal owners are unavailable",
		"codex goal sessions are unavailable", "codex goals database could not be read; the next sync reads it again",
		"the goals database changed during the read; the next sync reads it again", "codex goals data is unreadable",
		"Claude home unknown", "Claude home is unavailable", "Claude home unavailable", "Claude home path invalid", "Claude home is absent",
		"project worktrees unknown", "project worktrees are unavailable", "Claude task lists unreadable", "Claude task lists are unreadable",
		"host attribution unavailable", "Claude task detail unavailable",
	}
	publicFixedSourceReasons = map[string][]string{
		"*":   {"disabled in configuration", "source failed"},
		"amq": {"amq not on PATH", "env output unreadable", "session list unreadable", "who output unreadable", "thread open output not accepted"},
		"amq-history": {
			"message history publication stopped", "message history publication stopped: " + errEvidenceBound.Error(),
			"history enumeration schema or root not accepted", "history acquisition bound reached", "history root has no enumerated message identities",
			"history root outside canonical base", "history root has no agents", "history message identity exceeds argument bound",
			"history acquisition deadline reached", "history export unreadable", "history body bound reached", "history message identity not accepted",
		},
		"github": {
			"gh not on PATH", "no github.com origin remote and no forges.github.repos",
			"cache not written: response names no viewer", "GraphQL response unreadable", "GitHub GraphQL query failed",
		},
		"beads":          {"bd not on PATH", "no beads home in this project", "beads backend identity unreadable", "beads backend changed during acquisition", "beads command directory does not resolve to the acquired database", "bd list output unreadable", "if the tracker schema differs, one designated seat must migrate and push the shared tracker", "every other seat keeps its current bd and pulls (COOP.md#tracker-schema-upgrade)"},
		"ext:":           {"provider output unreadable", "provider output too large", "provider schema not supported", "provider status not supported", "provider reported degraded status"},
		"codex-goals":    nativeFixedSourceReasons,
		"claude-tasks":   nativeFixedSourceReasons,
		"board-capacity": {"board snapshot capacity reached; ingestion stopped"},
	}
)

func allowedFixedSourceReason(name, detail string) bool {
	for _, reason := range publicFixedSourceReasons[name] {
		if detail == reason {
			return true
		}
	}
	return false
}

func publicExitReason(detail, prefix string) bool {
	if detail == prefix {
		return true
	}
	for _, suffix := range []string{": deadline exceeded", ": context canceled", ": permission denied", ": not found", ": timeout"} {
		if detail == prefix+suffix {
			return true
		}
	}
	start := prefix + " (exit "
	if !strings.HasPrefix(detail, start) || !strings.HasSuffix(detail, ")") {
		return false
	}
	code, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(detail, start), ")"))
	return err == nil && detail == fmt.Sprintf("%s (exit %d)", prefix, code)
}

func numberedReason(detail, format string) bool {
	var n int
	_, err := fmt.Sscanf(detail, format, &n)
	return err == nil && n >= 0 && detail == fmt.Sprintf(format, n)
}

// forgeShippedWindow starts the coverage window of a forge read that did
// not reach the whole Shipped window: the time of the oldest merged or
// closed item it read follows.
const forgeShippedWindow = "merged PRs and closed issues since "

func timestampReason(detail, prefix string, nano bool) bool {
	text, ok := strings.CutPrefix(detail, prefix)
	if !ok {
		return false
	}
	layout := time.RFC3339
	if nano {
		layout = time.RFC3339Nano
	}
	at, err := time.Parse(layout, text)
	return err == nil && text == at.UTC().Format(layout)
}

func doctorReasonPrefix(detail, prefix string) (string, bool) {
	if !strings.HasPrefix(detail, prefix) {
		return "", false
	}
	rest := strings.TrimPrefix(detail, prefix)
	session := rest
	if rest == "base root" || strings.HasPrefix(rest, "base root:") || strings.HasPrefix(rest, "base root (exit ") {
		session = "base root"
	} else {
		for i, r := range rest {
			if r == ':' || r == ' ' {
				session = rest[:i]
				break
			}
		}
	}
	return prefix + session, session == "base root" || validHandle(session)
}

// AMQStateFailure names the scope of one failed doctor command. The base
// queue, when present, is separate from the named sessions.
func AMQStateFailure(sessions int, base bool) string {
	scope := fmt.Sprintf("%d sessions", sessions)
	if sessions == 1 {
		scope = "1 session"
	}
	if base {
		if sessions == 0 {
			scope = "the base queue"
		} else {
			scope += " and the base queue"
		}
	}
	return "AMQ state of " + scope + " was not read"
}

func publicAMQReason(detail string) bool {
	if strings.HasPrefix(detail, "AMQ state of ") {
		var n int
		if _, err := fmt.Sscanf(detail, "AMQ state of %d", &n); err != nil || n < 1 {
			return publicExitReason(detail, AMQStateFailure(0, true))
		}
		return publicExitReason(detail, AMQStateFailure(n, false)) || publicExitReason(detail, AMQStateFailure(n, true))
	}
	for _, prefix := range []string{"env failed", "session list failed", "who failed", "thread open failed"} {
		if publicExitReason(detail, prefix) {
			return true
		}
	}
	if allowedFixedSourceReason("amq", detail) {
		return true
	}
	for _, prefix := range []string{"doctor failed for session ", "doctor reported an error for session ", "doctor output unreadable for session "} {
		if base, ok := doctorReasonPrefix(detail, prefix); ok {
			return publicExitReason(detail, base)
		}
	}
	return false
}

func publicHistoryReason(detail string) bool {
	if allowedFixedSourceReason("amq-history", detail) {
		return true
	}
	if numberedReason(detail, "history enumeration skipped %d records") {
		return true
	}
	if id, ok := strings.CutPrefix(detail, "conflicting content for message ID: "); ok {
		return messageIDRef.MatchString(id)
	}
	if rest, ok := strings.CutPrefix(detail, "enumerated message body missing in "); ok {
		scope, id, found := strings.Cut(rest, ": ")
		session, named := strings.CutPrefix(scope, "session ")
		return found && messageIDRef.MatchString(id) && (scope == "base session" || named && validHandle(session))
	}
	return publicExitReason(detail, "history enumeration failed") || publicExitReason(detail, "history export failed")
}

func publicGitHubRepoCap(detail string) bool {
	var count, cap int
	_, err := fmt.Sscanf(detail, "%d repos configured; at most %d", &count, &cap)
	return err == nil && count >= 0 && cap >= 0 && detail == fmt.Sprintf("%d repos configured; at most %d", count, cap)
}

func publicGitHubCachedReason(detail string) bool {
	var rest string
	if after, ok := strings.CutPrefix(detail, "GitHub refresh failed: "); ok {
		rest = after
	} else if after, ok := strings.CutPrefix(detail, "GitHub refresh failed at "); ok {
		stamp, tail, found := strings.Cut(after, ": ")
		if !found || !timestampReason(stamp, "", false) {
			return false
		}
		rest = tail
	} else {
		return false
	}
	if middle, ok := strings.CutSuffix(rest, "; no cached data"); ok {
		return PublicSourceDetail("github", middle) == middle
	}
	middle, tail, ok := strings.Cut(rest, "; showing data from ")
	if !ok {
		return false
	}
	stamp, trailing, hasTrailing := strings.Cut(tail, "; ")
	if !timestampReason(stamp, "", false) || PublicSourceDetail("github", middle) != middle {
		return false
	}
	return !hasTrailing || PublicSourceDetail("github", trailing) == trailing
}

func publicGitHubReason(detail string) bool {
	if publicGitHubRepoCap(detail) || publicGitHubCachedReason(detail) {
		return true
	}
	if allowedFixedSourceReason("github", detail) {
		return true
	}
	for _, prefix := range []string{"gh api graphql failed", "review request search failed", "cache not written", "failure not recorded"} {
		if publicExitReason(detail, prefix) {
			return true
		}
	}
	return false
}

func publicNativeReason(detail string) bool {
	if allowedFixedSourceReason("codex-goals", detail) {
		return true
	}
	return timestampReason(detail, "database freshness ", true) || codexFormatRef.MatchString(detail)
}

func publicNativeRefReason(detail string) bool {
	for _, prefix := range []string{"Claude home ", "Claude task lists unreadable in "} {
		rest, ok := strings.CutPrefix(detail, prefix)
		if !ok {
			continue
		}
		for _, suffix := range []string{"", " is absent", " unavailable"} {
			if ref := strings.TrimSuffix(rest, suffix); ref != rest || suffix == "" {
				if containerRef.MatchString(ref) {
					return true
				}
			}
		}
	}
	return false
}

func publicDetailSegment(name, detail string) bool {
	if allowedFixedSourceReason("*", detail) {
		return true
	}
	switch {
	case name == "amq":
		return publicAMQReason(detail)
	case name == "beads":
		return allowedFixedSourceReason(name, detail) || publicExitReason(detail, "beads backend command failed") || publicExitReason(detail, "beads backend path unavailable") || publicExitReason(detail, "bd list failed")
	case name == "github":
		return publicGitHubReason(detail)
	case name == "amq-history":
		return publicHistoryReason(detail)
	case name == "board-capacity":
		return allowedFixedSourceReason(name, detail)
	case strings.HasPrefix(name, "ext:"):
		return allowedFixedSourceReason("ext:", detail) || publicExitReason(detail, "provider failed")
	case name == "codex-goals", name == "claude-tasks":
		return publicNativeReason(detail) || publicNativeRefReason(detail) || publicNativeCoverageReason(detail)
	default:
		return false
	}
}

func fixedSourceReason(name, detail string) string {
	if strings.HasPrefix(detail, "source failed") {
		return "source failed"
	}
	prefixes := map[string][]string{
		"amq":         {"env failed", "env output unreadable", "session list failed", "session list unreadable", "who failed", "who output unreadable", "thread open failed", "thread open output not accepted"},
		"beads":       {"beads backend command failed", "beads backend path unavailable", "beads backend identity unavailable", "beads backend identity unreadable", "bd list failed", "bd list output unreadable"},
		"github":      {"gh api graphql failed", "review request search failed", "cache not written", "failure not recorded"},
		"amq-history": {"message history publication stopped", "history enumeration failed", "history export failed"},
	}
	for _, prefix := range prefixes[name] {
		if strings.HasPrefix(detail, prefix) {
			if prefix == "beads backend identity unavailable" {
				return "beads backend identity unreadable"
			}
			return prefix
		}
	}
	if strings.HasPrefix(name, "ext:") && strings.HasPrefix(detail, "provider failed") {
		return "provider failed"
	}
	if name == "claude-tasks" {
		return legacyClaudePublicDetail
	}
	if name == "amq" {
		for _, prefix := range []string{"doctor failed for session ", "doctor reported an error for session ", "doctor output unreadable for session "} {
			if base, ok := doctorReasonPrefix(detail, prefix); ok {
				return base
			}
		}
	}
	return ""
}

// PublicSourceDetail preserves only reasons a current source producer can
// emit. Older or unknown text becomes a fixed reason without retaining text.
func PublicSourceDetail(name, detail string) string {
	if detail == "" {
		return ""
	}
	if publicDetailSegment(name, detail) {
		return detail
	}
	parts := strings.Split(detail, "; ")
	for i, part := range parts {
		if publicDetailSegment(name, part) {
			continue
		}
		parts[i] = fixedSourceReason(name, part)
		if parts[i] == "" {
			parts[i] = genericSourceFailure
		}
	}
	return strings.Join(parts, "; ")
}

func publicAMQCoverageReason(detail string) bool {
	for _, format := range []string{
		"%d unreadable messages", "%d messages with unresolved lineage", "%d ambiguous replies",
		"%d obligations over the limit", "%d requests sent to other projects", "%d obligations with an invalid key or handle",
	} {
		if numberedReason(detail, format) {
			return true
		}
	}
	for _, noun := range []string{"mailbox", "mailboxes"} {
		var count int
		format := "%d " + noun + " not counted: "
		if _, err := fmt.Sscanf(detail, format, &count); err == nil && count >= 0 {
			prefix := fmt.Sprintf(format, count)
			if names, ok := strings.CutPrefix(detail, prefix); ok && publicSeatList(names) {
				return true
			}
		}
	}
	var count, limit int
	if _, err := fmt.Sscanf(detail, "%d session_file dropped (exceeds %d bytes): ", &count, &limit); err == nil && count >= 0 && limit >= 0 {
		prefix := fmt.Sprintf("%d session_file dropped (exceeds %d bytes): ", count, limit)
		if names, ok := strings.CutPrefix(detail, prefix); ok && publicSeatList(names) {
			return true
		}
	}
	return false
}

func publicSeatList(names string) bool {
	if names == "" {
		return false
	}
	for _, name := range strings.Split(names, ", ") {
		session, handle, ok := strings.Cut(name, "/")
		if !ok || (session != "base root" && !validHandle(session)) || !validHandle(handle) {
			return false
		}
	}
	return true
}

func publicBeadsCoverageReason(detail string) bool {
	if numberedReason(detail, "%d beads with an invalid id") || numberedReason(detail, "%d mentioned bead ids over the lookup cap") {
		return true
	}
	for _, suffix := range []string{"", ": deadline exceeded", ": context canceled", ": permission denied", ": not found", ": timeout"} {
		base := strings.TrimSuffix(detail, suffix)
		if numberedReason(base, "%d mentioned bead ids not resolved") {
			return true
		}
	}
	if i := strings.Index(detail, " (exit "); i > 0 && publicExitReason(detail, detail[:i]) {
		return numberedReason(detail[:i], "%d mentioned bead ids not resolved")
	}
	return false
}

func publicGitHubCoverageReason(detail string) bool {
	for _, format := range []string{"%d more PRs not fetched", "%d more issues not fetched", "%d more review requests not fetched", "%d records failed validation"} {
		if numberedReason(detail, format) {
			return true
		}
	}
	return timestampReason(detail, "merged PRs and closed issues before ", false)
}

func publicNativeCoverageReason(detail string) bool {
	for _, reason := range []string{
		"no eligible native goal containers; payload scope not assessed", "native fact identity or scope rejected",
		"aggregate native acquisition byte budget reached", "native home bound reached", "native task file bound reached", "host attribution unavailable",
		"unsupported list filename", "native task ID unsupported", "native task status unsupported",
		"a Claude task list binding changed during the read", "the next sync reads it again", "a task record had no valid identity or scope and was skipped",
		"context canceled", "context deadline exceeded", "Claude home is absent", "Claude home unavailable",
		"Claude list binding changed during acquisition", "Claude task detail unavailable",
	} {
		if detail == reason {
			return true
		}
	}
	for _, prefix := range []string{"unbound native task list ", "bound native list missing or unsupported: ", "native list unreadable ", "native task unreadable ", "native task incomplete ", "native task schema unsupported "} {
		rest, ok := strings.CutPrefix(detail, prefix)
		if !ok {
			continue
		}
		if prefix == "unbound native task list " {
			list, home, found := strings.Cut(rest, " in ")
			return found && containerRef.MatchString(list) && containerRef.MatchString(home)
		}
		list, home, found := strings.Cut(rest, " in ")
		return found && containerRef.MatchString(list) && containerRef.MatchString(home)
	}
	return false
}

func publicSourceCoverage(name, detail string) string {
	if detail == "" {
		return ""
	}
	valid := func(part string) bool {
		switch {
		case name == "amq":
			return publicAMQCoverageReason(part)
		case name == "beads":
			return publicBeadsCoverageReason(part)
		case name == "github":
			return publicGitHubCoverageReason(part)
		case name == "amq-history":
			return publicHistoryReason(part)
		case name == "board-capacity":
			return part == "board snapshot capacity reached; ingestion stopped"
		case strings.HasPrefix(name, "ext:"):
			return numberedReason(part, "%d items failed validation") || numberedReason(part, "%d items over the 2000 cap")
		case name == "codex-goals", name == "claude-tasks":
			return publicNativeCoverageReason(part)
		default:
			return false
		}
	}
	if valid(detail) {
		return detail
	}
	parts := strings.Split(detail, "; ")
	for i, part := range parts {
		if valid(part) {
			continue
		}
		parts[i] = fixedSourceReason(name, part)
		if parts[i] == "" {
			parts[i] = genericCoverageFailure
		}
	}
	return strings.Join(parts, "; ")
}

func publicMailboxCountError(detail string) string {
	switch detail {
	case "", genericCountFailure, "unread count unavailable", "dead-letter count unavailable", "unread count unavailable; dead-letter count unavailable":
		return detail
	default:
		return genericCountFailure
	}
}

func publicPlanFailureText(detail string) bool {
	for _, code := range []string{
		"not_installed", "unsupported_platform", "unsupported_version", "timeout", "output_limit", "exit", "malformed", "rpc_error",
		"not_logged_in", "home_mismatch", "journal_unreadable", "journal_recovered", "reservation_failed", "cache_unreadable", "cache_write_failed", "lock_unavailable", "unknown",
	} {
		if publicPlanFailureReason(facts.Failure{Code: code}) == detail {
			return true
		}
	}
	return false
}

func publicSavedLimitReason(reason string) string {
	if reason == "" {
		return ""
	}
	for _, fixed := range []string{
		usage.SessionFormatUnknown, usage.ClaudeRelayOff, usage.CodexNoRateLimitReport,
		"limit unknown (agy records no plan limits)", "limit unknown (pi records no plan limits)",
		"plan windows reported; this version does not read them", "windows not reported by this plan", "windows not reported by the harness",
		"credit balance not reported in the app-server reply", "spend cap not reported in the app-server reply", "status line relay off",
	} {
		if reason == fixed {
			return reason
		}
	}
	for _, prefix := range []string{"plan facts not read (", "last app-server read failed ("} {
		if strings.HasPrefix(reason, prefix) && strings.HasSuffix(reason, ")") {
			detail := strings.TrimSuffix(strings.TrimPrefix(reason, prefix), ")")
			if publicPlanFailureText(detail) {
				return reason
			}
			return prefix + "collection failed)"
		}
	}
	if strings.HasPrefix(reason, "limit unknown (") {
		return "limit unknown (reason unavailable)"
	}
	return genericLimitFailure
}

func publicUsageErrorView(view *UsageView) *UsageView {
	if view == nil {
		return nil
	}
	out := *view
	out.Accounts = append(view.Accounts[:0:0], view.Accounts...)
	for i := range out.Accounts {
		out.Accounts[i].Limits = append(out.Accounts[i].Limits[:0:0], out.Accounts[i].Limits...)
		for j := range out.Accounts[i].Limits {
			out.Accounts[i].Limits[j].Reason = publicSavedLimitReason(out.Accounts[i].Limits[j].Reason)
		}
	}
	return &out
}

func publicErrorSnapshot(s Snapshot) Snapshot {
	s.Input.Results = append(s.Input.Results[:0:0], s.Input.Results...)
	for i := range s.Input.Results {
		s.Input.Results[i] = publicClaudeResult(s, s.Input.Results[i])
		name := s.Input.Results[i].Name
		result := &s.Input.Results[i].Result
		result.Detail = PublicSourceDetail(name, result.Detail)
		result.Coverage.Detail = publicSourceCoverage(name, result.Coverage.Detail)
		if result.Coverage.Scope != "" && (name != "claude-tasks" || result.Coverage.Scope != "filesystem task lists; storageV5 is not read") {
			result.Coverage.Scope = genericCoverageFailure
		}
		if result.Coverage.Window != "" && (name != "github" || !timestampReason(result.Coverage.Window, forgeShippedWindow, false)) {
			result.Coverage.Window = genericCoverageFailure
		}
		result.Roster = append(result.Roster[:0:0], result.Roster...)
		for j := range result.Roster {
			result.Roster[j].CountError = publicMailboxCountError(result.Roster[j].CountError)
		}
	}
	s.Usage = publicUsageErrorView(s.Usage)
	return s
}
