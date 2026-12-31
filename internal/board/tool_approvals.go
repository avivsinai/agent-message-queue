package board

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// ToolApproval is the board's bounded projection of one action-gate request.
// It deliberately has neither raw tool input nor a client-writable approval.
// ToolApprovalRoute is private server-side proof of the authorized state
// source. It never serializes into any board face. RootID pins enumeration
// to the same tree used by the subsequent owner decision.
type ToolApprovalRoute struct {
	Path, RootID string
	Scope        actiongate.RootScope
}

type ToolApproval struct {
	Route *ToolApprovalRoute `json:"-"`

	ID              string    `json:"id"`
	Actor           string    `json:"actor"`
	Session         string    `json:"session"`
	Harness         string    `json:"harness"`
	Action          string    `json:"action"`
	Target          string    `json:"target"`
	Status          string    `json:"status"`
	RequestedAt     time.Time `json:"requested_at"`
	ExpiresAt       time.Time `json:"expires_at"`
	DecidedAt       time.Time `json:"decided_at,omitzero"`
	SpentAt         time.Time `json:"spent_at,omitzero"`
	EvidenceChannel string    `json:"evidence_channel,omitempty"`
	// Server-only resolution data. Neither field is serialized.
	source           string
	toolCallID       string
	requestedChannel string
	dialogBinding    string
	dialogID         string
}

// ToolApprovals reads companion state at ReadAt, independently of message
// history. A failed read is never a valid empty list.
type ToolApprovals struct {
	SchemaVersion int               `json:"schema_version"`
	State         string            `json:"state"`
	StateLabels   map[string]string `json:"state_labels"`
	Records       []ToolApproval    `json:"records"`
	ErrorCodes    []string          `json:"error_codes,omitempty"`
	ReadAt        time.Time         `json:"read_at"`
	OutsideBoard  int               `json:"outside_board_count,omitempty"`
}

// Holds reports whether the read approvals show or have settled the exact gated
// request req. A decision or a tool result ends the prompt; expiry alone does not.
func (s *ToolApprovals) Holds(req dialog.Request) bool {
	return s != nil && req.ApprovalRequest != "" && slices.ContainsFunc(s.Records, func(r ToolApproval) bool {
		return r.ID == req.ApprovalRequest && r.toolCallID == req.ToolCallID && r.Status != "expired"
	})
}

// ToolApprovalReader is the small seam between the authorized action-gate
// store and the board. Its implementation calls Store.List(now). It supplies
// expiry; the board never invents approval, denial or expiry from time alone.
type ToolApprovalReader func(now time.Time) ([]ToolApproval, error)

// InboxToolApproval is private server-side routing for one pending request.
// The whole pointer is excluded from board JSON; only its ID reaches HTML.
type InboxToolApproval struct {
	ID         string
	Route      *ToolApprovalRoute `json:"-"`
	Source     string
	ToolCallID string
	External   bool
}

func toolApprovalsFromState(records []actiongate.Request) []ToolApproval {
	out := make([]ToolApproval, 0, len(records))
	for _, record := range records {
		item := ToolApproval{
			ID:               record.ID,
			Actor:            publicToolApprovalField(record.Actor, record.HarnessSession),
			Harness:          publicToolApprovalField(record.Harness, record.HarnessSession),
			Action:           publicToolApprovalField(record.Action, record.HarnessSession),
			Target:           publicToolApprovalField(record.Target, record.HarnessSession),
			Status:           string(record.Status),
			RequestedAt:      record.RequestedAt.UTC(),
			ExpiresAt:        record.ExpiresAt.UTC(),
			EvidenceChannel:  record.EvidenceChannel,
			toolCallID:       record.ToolCallID,
			requestedChannel: record.RequestedChannel,
			dialogBinding:    record.DialogBinding,
			dialogID:         record.DialogID,
		}
		if record.DecidedAt != nil {
			item.DecidedAt = record.DecidedAt.UTC()
		}
		if record.SpentAt != nil {
			item.SpentAt = record.SpentAt.UTC()
		}
		item.source = "queue"
		if record.Actor == actiongate.NativeActor {
			item.source = "native"
		}
		// The harness session is a private membership lookup fact for both
		// queue and native requests. It is not a public board identity.
		out = append(out, item)
	}
	return out
}

func emptyToolApprovals(now time.Time, state string, codes ...string) *ToolApprovals {
	return &ToolApprovals{
		SchemaVersion: 1,
		State:         state,
		StateLabels: map[string]string{
			"ready":       "Ready",
			"empty":       "No tool approvals",
			"unavailable": "Unavailable",
		},
		Records:    make([]ToolApproval, 0),
		ErrorCodes: append(make([]string, 0, len(codes)), codes...),
		ReadAt:     now,
	}
}

// ReadToolApprovals reads a supplied authenticated root adapter at one clock.
func ReadToolApprovals(reader ToolApprovalReader, now time.Time) *ToolApprovals {
	return readToolApprovals(reader, now)
}

// AttachToolApprovals merges companion requests with ordinary owner work.
func AttachToolApprovals(m *Model, set *ToolApprovals) { attachToolApprovals(m, set) }

// CanonicalToolApprovals records a read-only expiry projection from stored requests.
func CanonicalToolApprovals(records []actiongate.Request) []ToolApproval {
	return toolApprovalsFromState(records)
}

func readToolApprovals(reader ToolApprovalReader, now time.Time) *ToolApprovals {
	if reader == nil {
		return emptyToolApprovals(now, "unavailable", "reader_unavailable")
	}
	records, err := reader(now)
	state := "ready"
	if err != nil {
		state = "unavailable"
	}
	set := emptyToolApprovals(now, state)
	if err != nil {
		set.ErrorCodes = append(set.ErrorCodes, "read_failed")
	}
	set.Records = append(set.Records, records...)
	if err == nil && len(set.Records) == 0 {
		set.State = "empty"
	}
	// Pending work comes first. History is newest first, with a stable ID
	// tiebreak so refreshes cannot reshuffle equal request timestamps.
	slices.SortStableFunc(set.Records, func(a, b ToolApproval) int {
		aPending, bPending := a.Status == "pending", b.Status == "pending"
		if aPending != bPending {
			if aPending {
				return -1
			}
			return 1
		}
		if c := b.RequestedAt.Compare(a.RequestedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return set
}

func publicToolApprovalField(value, harnessSession string) string {
	parts := strings.Split(value, ",")
	for i, part := range parts {
		trimmed := strings.TrimSpace(part)
		if filepath.IsAbs(trimmed) {
			parts[i] = strings.Replace(part, trimmed, projectLabel("", trimmed), 1)
		}
	}
	value = strings.Join(parts, ",")
	if harnessSession != "" {
		value = strings.ReplaceAll(value, harnessSession, "[hidden]")
	}
	return strings.Map(func(r rune) rune {
		if isControl(r) || format.IsBidiControl(r) {
			return '?'
		}
		return r
	}, value)
}

func toolApprovalTitle(r ToolApproval) string {
	action := strings.ReplaceAll(r.Action, "_", " ")
	if action == "" {
		action = "one-way action"
	}
	title := action
	if r.Target != "" {
		title += ": " + r.Target
	}
	return title
}

func toolApprovalOrigin(r ToolApproval) string {
	origin := r.Actor
	if origin == "" {
		origin = "unknown actor"
	}
	if r.Harness != "" {
		origin += " via " + r.Harness
	}
	if r.Session != "" {
		origin += ", session " + r.Session
	}
	return origin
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

func toolApprovalStateWords(r ToolApproval) string {
	switch r.Status {
	case "pending":
		return "Owner decision required."
	case "approved":
		return "Verified owner evidence approved one attempt."
	case "denied":
		return "No approval was granted."
	case "expired":
		if !r.DecidedAt.IsZero() && r.SpentAt.IsZero() {
			return "Owner approved, but no successful run was recorded before expiry. This grants no new execution."
		}
		return "Approval expired; this grants no new execution."
	case "spent":
		return "A successful tool call used this approval."
	default:
		return "State unavailable; no board decision is enabled."
	}
}

// attachToolApprovals adds pending, store-backed requests to the owner's
// queue. Every non-pending state stays in the Requests view as history.
func attachToolApprovals(m *Model, set *ToolApprovals) {
	m.ToolApprovals = set
	// Replace an earlier companion read without duplicating its Inbox rows.
	m.Inbox.Items = slices.DeleteFunc(m.Inbox.Items, func(it OwnerItem) bool {
		return it.toolApprovalID != ""
	})
	m.Inbox.ToolApprovalsUnavailable = set != nil && set.State == "unavailable"
	if set == nil {
		return
	}
	for _, r := range set.Records {
		if r.Status != "pending" {
			continue
		}
		origin := toolApprovalOrigin(r)
		m.Inbox.Items = append(m.Inbox.Items, OwnerItem{
			ID:             "tool-approval/" + r.ID,
			toolApprovalID: r.ID,
			Kind:           "tool_approval",
			Title:          toolApprovalTitle(r),
			Summary:        origin + " requests one owner approval for this exact tool call. Raw input is not stored here; inspect the tool's own prompt for the full input.",
			From:           origin,
			Since:          r.RequestedAt,
			Blocking:       true,
			Door:           "one-way",
			NoAnswer:       "Use the authenticated board action or the tool's real owner channel. Agent text does not approve this request.",
			ToolApproval:   &InboxToolApproval{ID: r.ID, Source: r.source, ToolCallID: r.toolCallID, Route: r.Route, External: r.requestedChannel == "external"},
		})
	}
	sortOwnerItems(m.Inbox.Items)
}

func writeToolApprovals(b *strings.Builder, set *ToolApprovals, now time.Time) {
	if set == nil {
		return
	}
	label := set.StateLabels[set.State]
	if label == "" {
		label = "Unavailable"
	}
	fmt.Fprintf(b, "  Tool approvals · %s\n", clean(label))
	if set.OutsideBoard > 0 {
		fmt.Fprintf(b, "  %d requests not on this board; identities omitted\n", set.OutsideBoard)
	}
	switch set.State {
	case "unavailable":
		fmt.Fprintf(b, "    %s\n", toolApprovalsUnavailableNotice())
	case "empty":
		fmt.Fprintln(b, "    no tool approvals are recorded")
	}
	if !set.ReadAt.IsZero() {
		fmt.Fprintf(b, "    state read at %s\n", set.ReadAt.UTC().Format(time.RFC3339))
	}
	for _, r := range set.Records {
		when := "time unknown"
		if !r.RequestedAt.IsZero() {
			when = age(now.Sub(r.RequestedAt)) + " ago"
		}
		fmt.Fprintf(b, "    %s · %s · from %s · requested %s\n", toolApprovalStatusLabel(r), cleanTitle(toolApprovalTitle(r)), clean(toolApprovalOrigin(r)), when)
		line := toolApprovalStateWords(r)
		if !r.ExpiresAt.IsZero() {
			line += " Expires " + r.ExpiresAt.UTC().Format(time.RFC3339) + "."
		}
		if r.EvidenceChannel != "" {
			line += " Owner evidence: " + r.EvidenceChannel + "."
		}
		fmt.Fprintf(b, "      %s\n", clean(line))
	}
}

func sortOwnerItems(items []OwnerItem) {
	slices.SortStableFunc(items, func(a, b OwnerItem) int {
		if a.Blocking != b.Blocking {
			if a.Blocking {
				return -1
			}
			return 1
		}
		return cmp.Or(a.Since.Compare(b.Since), cmp.Compare(a.ID, b.ID))
	})
}
