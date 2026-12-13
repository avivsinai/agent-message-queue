package board

import (
	"strconv"
	"time"
)

type pageToolApprovals struct {
	Records     []pageToolApproval
	StateLabel  string
	Empty       bool
	ReadAt      string
	Unavailable string
	Outside     int
	OutsideText string
}

type pageToolApproval struct {
	ID, Title, Origin      string
	Evidence               string
	State, Detail          string
	Requested, RequestedAt string
	Expires, ExpiresAt     string
}

func buildToolApprovalsPage(set *ToolApprovals, now time.Time) *pageToolApprovals {
	if set == nil {
		return nil
	}
	page := &pageToolApprovals{
		StateLabel: set.StateLabels[set.State],
		Empty:      set.State == "empty",
		ReadAt:     clockWords(set.ReadAt),
	}
	if page.StateLabel == "" {
		page.StateLabel = "Unavailable"
	}
	page.Outside = set.OutsideBoard
	if set.OutsideBoard > 0 {
		page.OutsideText = strconv.Itoa(set.OutsideBoard) + " not on this board; no request identity is shown"
	}
	if set.State == "unavailable" {
		page.Unavailable = "Tool approval state could not be read. Pending requests may be missing. The gate still fails closed; unknown requests cannot be approved here."
	}
	for _, record := range set.Records {
		row := pageToolApproval{
			ID:       inboxAnchor("tool-approval-record/" + record.ID),
			Title:    cleanTitle(toolApprovalTitle(record)),
			Origin:   clean(toolApprovalOrigin(record)),
			Evidence: clean(record.EvidenceChannel),
			State:    toolApprovalStatusLabel(record),
			Detail:   toolApprovalStateWords(record),
			Expires:  clockWords(record.ExpiresAt),
		}
		if row.Title == "" {
			row.Title = "Tool approval"
		}
		if !record.RequestedAt.IsZero() {
			row.Requested = age(now.Sub(record.RequestedAt)) + " ago"
			row.RequestedAt = record.RequestedAt.UTC().Format(time.RFC3339)
		} else {
			row.Requested = "time unknown"
		}
		if !record.ExpiresAt.IsZero() {
			row.ExpiresAt = record.ExpiresAt.UTC().Format(time.RFC3339)
		}
		page.Records = append(page.Records, row)
	}
	return page
}

func toolApprovalStatusLabel(record ToolApproval) string {
	if record.Status == "expired" && !record.DecidedAt.IsZero() && record.SpentAt.IsZero() {
		// SHORTCUT: expiry text cannot tell never-ran from ran-and-failed until Store.List exposes the attempt outcome.
		return "Approved, expired before a successful run"
	}
	switch record.Status {
	case "pending":
		return "Pending"
	case "approved":
		return "Approved"
	case "denied":
		return "Denied"
	case "expired":
		return "Expired"
	case "spent":
		return "Spent"
	default:
		return "State unavailable"
	}
}

func toolApprovalsUnavailableNotice() string {
	return "Tool approval state could not be read. Pending requests may be missing. Use the tool's real owner channel; the gate still fails closed."
}
