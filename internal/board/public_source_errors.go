package board

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	genericSourceFailure   = "source could not be read"
	genericCoverageFailure = "source coverage unavailable"
	genericCountFailure    = "mailbox count unavailable"
)

func publicExitReason(detail, prefix string) bool {
	if detail == prefix || detail == prefix+": deadline exceeded" || detail == prefix+": context canceled" {
		return true
	}
	start := prefix + " (exit "
	if !strings.HasPrefix(detail, start) || !strings.HasSuffix(detail, ")") {
		return false
	}
	code, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(detail, start), ")"))
	return err == nil && detail == fmt.Sprintf("%s (exit %d)", prefix, code)
}

// PublicCommandFailureReason preserves a producer's fixed reason and typed
// facts. Unknown saved text becomes the fixed reason.
func PublicCommandFailureReason(prefix, detail string) string {
	if publicExitReason(detail, prefix) {
		return detail
	}
	return prefix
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

func publicAMQReason(detail string) bool {
	for _, prefix := range []string{
		"env failed", "env output unreadable", "session list failed", "session list unreadable",
		"who failed", "who output unreadable", "thread open failed", "thread open output not accepted",
	} {
		if publicExitReason(detail, prefix) {
			return true
		}
	}
	for _, prefix := range []string{"doctor failed for session ", "doctor reported an error for session ", "doctor output unreadable for session "} {
		if base, ok := doctorReasonPrefix(detail, prefix); ok {
			return publicExitReason(detail, base)
		}
	}
	return false
}

func publicHistoryReason(detail string) bool {
	if detail == "message history publication stopped" || detail == "message history publication stopped: "+errEvidenceBound.Error() || detail == "history enumeration failed" || detail == "history export failed" {
		return true
	}
	for _, prefix := range []string{"history enumeration failed (exit ", "history export failed (exit "} {
		if strings.HasPrefix(detail, prefix) && strings.HasSuffix(detail, ")") {
			code, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(detail, prefix), ")"))
			if err == nil && detail == fmt.Sprintf("%s%d)", prefix, code) {
				return true
			}
		}
	}
	return false
}

func publicBeadsCoverageReason(detail string) bool {
	if strings.HasSuffix(detail, " mentioned bead ids over the lookup cap") {
		count := strings.TrimSuffix(detail, " mentioned bead ids over the lookup cap")
		n, err := strconv.Atoi(count)
		return err == nil && n >= 0
	}
	base := detail
	if i := strings.Index(base, " (exit "); i >= 0 {
		base = base[:i]
	} else {
		base = strings.TrimSuffix(base, ": deadline exceeded")
		base = strings.TrimSuffix(base, ": context canceled")
	}
	count := strings.TrimSuffix(base, " mentioned bead ids not resolved")
	n, err := strconv.Atoi(count)
	if err != nil || n < 0 || base != count+" mentioned bead ids not resolved" {
		return false
	}
	return detail == base || publicExitReason(detail, count)
}

func fixedSourceReason(name, detail string) string {
	prefixes := map[string][]string{
		"amq":      {"env failed", "env output unreadable", "session list failed", "session list unreadable", "who failed", "who output unreadable", "thread open failed", "thread open output not accepted"},
		"beads":    {"beads backend identity unavailable", "bd list failed", "bd list output unreadable"},
		"external": {"provider failed", "provider output unreadable", "provider output too large", "provider schema not supported", "provider status not supported"},
	}
	for _, prefix := range prefixes[name] {
		if strings.HasPrefix(detail, prefix) {
			return prefix
		}
	}
	if name == "amq" {
		for _, prefix := range []string{"doctor failed for session ", "doctor reported an error for session ", "doctor output unreadable for session "} {
			if base, ok := doctorReasonPrefix(detail, prefix); ok {
				return base
			}
		}
	}
	if name == "amq-history" {
		for _, prefix := range []string{"message history publication stopped", "history enumeration failed", "history export failed"} {
			if strings.HasPrefix(detail, prefix) {
				return prefix
			}
		}
	}
	return ""
}

func publicSourceFailure(src SourceView) SourceView {
	if !src.ReadFailed {
		return src
	}
	allowed := func(detail string) bool {
		if detail == genericSourceFailure {
			return true
		}
		switch src.Name {
		case "amq":
			return publicAMQReason(detail)
		case "beads":
			return publicExitReason(detail, "beads backend identity unavailable") || publicExitReason(detail, "bd list failed") || detail == "bd list output unreadable"
		case "external":
			for _, reason := range []string{"provider output unreadable", "provider output too large", "provider schema not supported", "provider status not supported"} {
				if detail == reason {
					return true
				}
			}
			return publicExitReason(detail, "provider failed")
		case "amq-history":
			return publicHistoryReason(detail)
		default:
			return true
		}
	}
	if src.Detail != "" {
		parts := strings.Split(src.Detail, "; ")
		for i, part := range parts {
			if allowed(part) {
				continue
			}
			parts[i] = fixedSourceReason(src.Name, part)
			if parts[i] == "" {
				parts[i] = genericSourceFailure
			}
		}
		src.Detail = strings.Join(parts, "; ")
	}
	coverageAllowed := func(detail string) bool {
		if detail == genericCoverageFailure {
			return true
		}
		switch src.Name {
		case "amq-history":
			return publicHistoryReason(detail)
		case "beads":
			return publicBeadsCoverageReason(detail)
		default:
			return true
		}
	}
	if src.Coverage.Detail != "" && !coverageAllowed(src.Coverage.Detail) {
		src.Coverage.Detail = fixedSourceReason(src.Name, src.Coverage.Detail)
		if src.Coverage.Detail == "" {
			src.Coverage.Detail = genericCoverageFailure
		}
	}
	return src
}

func publicMailboxCountError(detail string) string {
	switch detail {
	case "", genericCountFailure, "unread count unavailable", "dead-letter count unavailable", "unread count unavailable; dead-letter count unavailable":
		return detail
	default:
		return genericCountFailure
	}
}

func publicStationCountError(st Station) Station {
	raw := st.CountError
	safe := publicMailboxCountError(raw)
	if raw != "" {
		suffix := ": " + raw
		if strings.HasSuffix(st.StateWhy, suffix) {
			st.StateWhy = strings.TrimSuffix(st.StateWhy, suffix) + ": " + safe
		}
	}
	st.CountError = safe
	return st
}
