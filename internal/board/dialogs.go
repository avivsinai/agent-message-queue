package board

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

const boardDialogFileMax = 256 << 10

// DialogTerminalReason is the fixed public reason for a terminal-only card.
const DialogTerminalReason = "answer in terminal"

// signedDialogDisplayText limits signed approvals to text the owner can see exactly.
func signedDialogDisplayText(text string) bool {
	if text == "" {
		return false
	}
	for index := 0; index < len(text); index++ {
		if text[index] != '\n' && (text[index] < 0x20 || text[index] > 0x7e) {
			return false
		}
	}
	return true
}

// DialogItem is server-only dialog evidence. It never enters a board JSON or
// HTML model: AttachDialogs copies only the card facts and private write route.
type DialogItem struct {
	ID      string
	Binding string
	// Mailbox marks a launched seat's request. The seat's own prompt card
	// says more than a terminal-only dialog card, so it wins over one.
	Mailbox        bool
	Route          dialog.BoardBinding
	SeatSession    string
	SeatHandle     string
	Request        dialog.Request
	Digest         string
	TerminalReason string
	// Ended marks a request that no longer waits for an answer. It draws no
	// card; it only tells which prompt the seat's own prompt card can show.
	Ended bool
	// DecidedAt is when the owner decided an ended request at the board. An
	// ended request without it can still wait in the terminal.
	DecidedAt time.Time
}

// InboxDialog is the private server-side route of one ordinary dialog card.
// The browser receives only the card ID and an action digest covering the
// request and binding in its POST form.
type InboxDialog struct {
	ID              string
	Binding         string
	Digest          string
	Options         map[string]int
	OptionNumbers   []int
	FreeText        bool
	Permission      bool
	ApprovalRequest string
	ToolCallID      string
	ApprovalOption  string
	DenialOption    string
	ApprovalLabel   string
	ApprovalTool    string
	ApprovalText    string
	ApprovalRoute   *ToolApprovalRoute
}

// SelectDialog resolves one unique card from the freshly projected model.
func SelectDialog(m Model, item string) (InboxDialog, bool) {
	var selected InboxDialog
	found := false
	for _, owner := range m.Inbox.Items {
		if owner.ID != item || owner.dialog == nil {
			continue
		}
		if found {
			return InboxDialog{}, false
		}
		selected, found = *owner.dialog, true
	}
	return selected, found
}

// SelectDialogApprovalReplay rereads the saved request for an exact approved
// replay without making the resolved card actionable again.
func SelectDialogApprovalReplay(m Model, requestID, toolCallID string) (InboxDialog, bool) {
	var selected InboxDialog
	found := false
	if m.ToolApprovals == nil {
		return selected, false
	}
	for _, record := range m.ToolApprovals.Records {
		if record.ID != requestID || record.toolCallID != toolCallID || record.Status != "approved" ||
			record.EvidenceChannel != "board" || record.Route == nil || record.requestedChannel == "external" {
			continue
		}
		if found {
			return InboxDialog{}, false
		}
		dir, err := dialog.DirRead(record.dialogBinding)
		if err != nil {
			return InboxDialog{}, false
		}
		phase, request, _, visible, err := dialog.Lookup(dir, record.dialogID)
		if err != nil || phase != dialog.PhaseResolved || visible == nil || visible.Outcome != dialog.OutcomeAllowed ||
			request.ApprovalRequest != requestID || request.ToolCallID != toolCallID {
			return InboxDialog{}, false
		}
		raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(dir, "requests", record.dialogID+".json"), boardDialogFileMax)
		if err != nil {
			return InboxDialog{}, false
		}
		boardBinding, _, err := dialog.ReadBoardBinding(record.dialogBinding)
		if err != nil {
			return InboxDialog{}, false
		}
		selected = InboxDialog{ID: request.ID, Binding: record.dialogBinding,
			Digest:  dialog.BoardActionDigest(dialog.RequestDigest(raw), boardBinding),
			Options: map[string]int{}, Permission: true, ApprovalRequest: requestID, ToolCallID: toolCallID, ApprovalRoute: record.Route}
		if request.Complete && !request.Truncated && signedDialogDisplayText(request.Tool) && signedDialogDisplayText(request.Text) {
			selected.ApprovalTool, selected.ApprovalText = request.Tool, request.Text
		}
		for _, option := range request.Options {
			number := strconv.Itoa(option.N)
			if option.Deny {
				selected.DenialOption = number
			}
			selected.Options[number] = option.N
			selected.OptionNumbers = append(selected.OptionNumbers, option.N)
			if !option.Deny && option.Scope == dialog.ScopeOnce && option.Value == "allow" && selected.ApprovalText != "" && selected.ApprovalTool != "" {
				if selected.ApprovalOption != "" {
					return InboxDialog{}, false
				}
				selected.ApprovalOption, selected.ApprovalLabel = number, option.Label
			}
		}
		found = selected.ApprovalOption != ""
	}
	return selected, found
}

// OpenDialogs strictly reads open requests. A corrupt request, answer, or
// resolution produces one terminal-only item with a fixed reason; it never
// suppresses a readable sibling. Only a requests-directory failure is fatal.
// ended are the readable requests that no longer wait for an answer.
func OpenDialogs(dir string, now time.Time) (open, ended []DialogItem, err error) {
	entries, err := os.ReadDir(filepath.Join(dir, "requests"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	items := make([]DialogItem, 0, len(entries))
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !dialog.ValidDialogID(id) {
			continue
		}
		terminal := func() {
			items = append(items, DialogItem{ID: id, TerminalReason: DialogTerminalReason})
		}
		phase, req, answer, resolved, err := dialog.Lookup(dir, id)
		if err != nil {
			terminal()
			continue
		}
		if phase != dialog.PhaseOpen {
			item := DialogItem{ID: id, Request: req, Ended: true}
			if answer != nil && answer.By == dialog.ByBoard &&
				(phase == dialog.PhaseAnswered && !dialog.HookGone(req) || phase == dialog.PhaseResolved && resolved.By == dialog.ByBoard) {
				item.DecidedAt = answer.At
			}
			ended = append(ended, item)
			continue
		}
		raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(dir, "requests", id+".json"), boardDialogFileMax)
		if err != nil {
			terminal()
			continue
		}
		req = dialog.Request{}
		if json.Unmarshal(raw, &req) != nil || req.ID != id {
			terminal()
			continue
		}
		if !req.ExpiresAt.IsZero() && !now.Before(req.ExpiresAt) {
			ended = append(ended, DialogItem{ID: id, Request: req, Ended: true})
			continue
		}
		items = append(items, DialogItem{ID: id, Request: req, Digest: dialog.RequestDigest(raw)})
	}
	slices.SortStableFunc(items, func(a, b DialogItem) int {
		if c := a.Request.OpenedAt.Compare(b.Request.OpenedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return items, ended, nil
}

// AttachDialogs replaces terminal-only prompt cards with verified open
// requests. Only question text and choices, or a fixed permission summary,
// reach OwnerItem. Request bytes, tool input, binding roots and parser errors
// stay in the server-only DialogItem.
func AttachDialogs(m *Model, items []DialogItem) {
	m.Inbox.Items = slices.DeleteFunc(m.Inbox.Items, func(it OwnerItem) bool { return strings.HasPrefix(it.ID, "agent-dialog/") })
	seatPrompts := map[string]OwnerItem{}
	for _, it := range m.Inbox.Items {
		seatPrompts[it.ID] = it
	}
	handleCounts := map[string]int{}
	for _, item := range items {
		if !item.Ended {
			handleCounts[item.SeatHandle]++
		}
	}
	cards := make([]OwnerItem, 0, len(items))
	replaceIDs := map[string]bool{}
	samePrompts := map[string]int{}
	decided, undecided := map[string]bool{}, map[string]bool{}
	type terminalCard struct {
		seat string
		card OwnerItem
	}
	var mailboxTerminal []terminalCard
	for _, item := range items {
		seat := "dialog/" + item.SeatSession + "/" + item.SeatHandle
		seatPrompt, hasSeat := seatPrompts[seat]
		hasSeat = hasSeat && item.SeatHandle != ""
		exactSeat := hasSeat && seatPrompt.dialogPromptID != "" && seatPrompt.dialogPromptID == item.Request.PromptID
		if !item.DecidedAt.IsZero() {
			// A prompt that opened after the decision is a newer one. A
			// marker has whole seconds.
			if hasSeat && seatPrompt.Since.Before(item.DecidedAt.Truncate(time.Second)) {
				if exactSeat {
					replaceIDs[seat] = true
				} else if samePromptEvent(seatPrompt, item.Request) {
					decided[seat] = true
				}
			}
			continue
		}
		sameEvent := hasSeat && samePromptEvent(seatPrompt, item.Request)
		if sameEvent {
			undecided[seat] = true
		}
		if item.Ended {
			continue
		}
		if dialog.External(item.Request) && !item.Mailbox {
			external := true
			if m.ToolApprovals != nil {
				for _, record := range m.ToolApprovals.Records {
					if record.ID == item.Request.ApprovalRequest && record.toolCallID == item.Request.ToolCallID && record.requestedChannel != "external" {
						external = false
					}
				}
			}
			if external {
				continue
			}
		}
		opened := item.Request.OpenedAt
		if !opened.IsZero() && m.GeneratedAt.Sub(opened) <= m.Config.DialogWait {
			continue
		}
		card := dialogOwnerItemFromRequest(m, item)
		if card.dialog == nil {
			// A terminal-only dialog keeps every unmatched prompt card.
			if exactSeat {
				continue
			}
		} else if exactSeat {
			replaceIDs[seat] = true
		} else if sameEvent {
			samePrompts[seat]++
		}
		if item.SeatSession != "" && handleCounts[item.SeatHandle] > 1 {
			card.From = item.SeatHandle + " (" + item.SeatSession + ")"
		}
		if card.dialog == nil && item.Mailbox {
			mailboxTerminal = append(mailboxTerminal, terminalCard{seat, card})
			continue
		}
		cards = append(cards, card)
	}
	for seat, matches := range samePrompts {
		if matches == 1 {
			replaceIDs[seat] = true
		}
	}
	// A request that ended with no decision can still wait in the terminal, so
	// a decided one hides the seat's prompt only when it is the only match.
	for seat := range decided {
		if !undecided[seat] {
			replaceIDs[seat] = true
		}
	}
	for _, terminal := range mailboxTerminal {
		if _, hasSeat := seatPrompts[terminal.seat]; !hasSeat || replaceIDs[terminal.seat] {
			cards = append(cards, terminal.card)
		}
	}
	m.Inbox.Items = slices.DeleteFunc(m.Inbox.Items, func(it OwnerItem) bool {
		return replaceIDs[it.ID]
	})
	m.Inbox.Items = append(m.Inbox.Items, cards...)
	sortOwnerItems(m.Inbox.Items)
}

// samePromptEvent reports whether a seat's prompt card and req show one prompt
// that has no prompt ID on either side, as a Claude PermissionRequest has none.
// Both hooks run for the same event, so the tool is the same and the open times
// are at most the marker hook's own timeout apart. Two equal prompts match too:
// the caller must see only one.
func samePromptEvent(seatPrompt OwnerItem, req dialog.Request) bool {
	tool := req.Tool
	if req.Harness == "claude" && req.Kind == dialog.HistoryKindQuestion && tool == "" {
		tool = "AskUserQuestion" // the Claude hook stores a question without its tool
	}
	return seatPrompt.dialogPromptID == "" && req.PromptID == "" &&
		tool != "" && seatPrompt.dialogTool == tool &&
		!seatPrompt.Since.IsZero() && !req.OpenedAt.IsZero() &&
		req.OpenedAt.Sub(seatPrompt.Since).Abs() <= dialogguard.ClaudeHookTimeout
}

// FoldDialogOverlayRevision adds dialog visibility and exact rendered request
// digests to the owner-overlay change signal. The public revision is an HMAC;
// request text, bindings and raw digests never become the revision itself.
func FoldDialogOverlayRevision(m *Model) {
	type card struct {
		ID, Digest, NoAnswer string
		Blocking             bool
	}
	previous := m.OverlayRevision
	if m.dialogOverlayFolded {
		previous = m.dialogOverlayBase
	}
	state := struct {
		Previous   string
		Incomplete bool
		Cards      []card
	}{Previous: previous, Incomplete: m.Inbox.DialogsUnavailable}
	for _, item := range m.Inbox.Items {
		if !strings.HasPrefix(item.ID, "agent-dialog/") {
			continue
		}
		row := card{ID: item.ID, NoAnswer: item.NoAnswer, Blocking: item.Blocking}
		if item.dialog != nil {
			row.Digest = item.dialog.Digest
		}
		state.Cards = append(state.Cards, row)
	}
	raw, _ := json.Marshal(state)
	mac := hmac.New(sha256.New, m.labelKey)
	_, _ = mac.Write(raw)
	m.OverlayRevision = "sha256:" + hex.EncodeToString(mac.Sum(nil))
	m.dialogOverlayBase, m.dialogOverlayFolded = previous, true
}

func dialogOwnerItemFromRequest(m *Model, item DialogItem) OwnerItem {
	from := item.SeatHandle
	if from == "" {
		from = item.Request.Harness
	}
	owner := OwnerItem{
		ID:       "agent-dialog/" + item.ID,
		Kind:     "prompt",
		Title:    "Agent dialog needs a terminal answer",
		Summary:  "The board could not verify an open answerable request. Answer in terminal.",
		NoAnswer: DialogTerminalReason,
		Since:    item.Request.OpenedAt,
		Blocking: item.TerminalReason == "",
		From:     from,
	}
	if item.TerminalReason != "" || item.Digest == "" {
		return owner
	}
	req := item.Request
	gated := req.ApprovalRequest != "" || req.ToolCallID != ""
	validGated := req.ApprovalRequest != "" && req.ToolCallID != "" && req.Kind == dialog.HistoryKindPermission
	classRequest := req
	if validGated {
		classRequest.ApprovalRequest, classRequest.ToolCallID = "", ""
	}
	class := dialog.ClassifyBoardRequest(classRequest)
	if req.ID != item.ID || class == dialog.BoardAnswerTerminal || gated && !validGated {
		return dialogOwnerItemFromRequest(m, DialogItem{ID: item.ID, SeatHandle: item.SeatHandle, Request: dialog.Request{OpenedAt: req.OpenedAt, Harness: req.Harness}, TerminalReason: DialogTerminalReason})
	}
	route := &InboxDialog{ID: req.ID, Binding: item.Binding, Digest: dialog.BoardActionDigest(item.Digest, item.Route), Options: map[string]int{}, FreeText: req.FreeText, Permission: class == dialog.BoardAnswerDeny}
	if validGated {
		route.ApprovalRequest, route.ToolCallID = req.ApprovalRequest, req.ToolCallID
		if req.Complete && !req.Truncated && signedDialogDisplayText(req.Tool) && signedDialogDisplayText(req.Text) {
			route.ApprovalTool, route.ApprovalText = req.Tool, req.Text
		}
		if m.ToolApprovals != nil {
			for _, record := range m.ToolApprovals.Records {
				if record.ID != req.ApprovalRequest || record.toolCallID != req.ToolCallID || record.Route == nil || record.Status != "pending" || record.requestedChannel == "external" {
					continue
				}
				if route.ApprovalRoute != nil {
					return dialogOwnerItemFromRequest(m, DialogItem{ID: item.ID, SeatHandle: item.SeatHandle, Request: dialog.Request{OpenedAt: req.OpenedAt, Harness: req.Harness}, TerminalReason: DialogTerminalReason})
				}
				value := *record.Route
				route.ApprovalRoute = &value
			}
		}
		if route.ApprovalRoute == nil {
			return dialogOwnerItemFromRequest(m, DialogItem{ID: item.ID, SeatHandle: item.SeatHandle, Request: dialog.Request{OpenedAt: req.OpenedAt, Harness: req.Harness}, TerminalReason: DialogTerminalReason})
		}
	}
	if class == dialog.BoardAnswerQuestion {
		owner.Kind, owner.Title = "question", req.Text
		owner.Summary = req.Text
		owner.NoAnswer = ""
		for _, option := range req.Options {
			owner.Options = append(owner.Options, OwnerOption{Label: option.Label})
			route.Options[strconv.Itoa(option.N)] = option.N
			route.OptionNumbers = append(route.OptionNumbers, option.N)
		}
	} else {
		owner.Kind, owner.Title = "permission", "Permission request"
		owner.Summary = "Deny here or answer in the agent's terminal. Allow requires signed owner approval."
		owner.NoAnswer = "Allow requires the full request on this board. Answer in the terminal to inspect it."
		for _, option := range req.Options {
			if validGated && route.ApprovalText != "" && route.ApprovalTool != "" && !option.Deny && option.Scope == dialog.ScopeOnce && option.Value == "allow" {
				if route.ApprovalOption != "" {
					return dialogOwnerItemFromRequest(m, DialogItem{ID: item.ID, SeatHandle: item.SeatHandle, Request: dialog.Request{OpenedAt: req.OpenedAt, Harness: req.Harness}, TerminalReason: DialogTerminalReason})
				}
				route.ApprovalOption, route.ApprovalLabel = strconv.Itoa(option.N), option.Label
				owner.Options = append(owner.Options, OwnerOption{Label: option.Label})
				route.OptionNumbers = append(route.OptionNumbers, option.N)
			}
			if option.Deny {
				route.DenialOption = strconv.Itoa(option.N)
				owner.Options = append(owner.Options, OwnerOption{Label: "Deny"})
				route.OptionNumbers = append(route.OptionNumbers, option.N)
			}
			route.Options[strconv.Itoa(option.N)] = option.N
		}
		if validGated && route.ApprovalOption != "" {
			owner.NoAnswer = ""
		}
	}
	owner.dialog = route
	return owner
}
