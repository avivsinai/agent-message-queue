package board

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

const boardDialogFileMax = 256 << 10
const dialogTerminalReason = "answer in terminal"

// DialogItem is server-only dialog evidence. It never enters a board JSON or
// HTML model: AttachDialogs copies only the card facts and private write route.
type DialogItem struct {
	ID             string
	Binding        string
	SeatSession    string
	SeatHandle     string
	Request        dialog.Request
	Digest         string
	TerminalReason string
}

// InboxDialog is the private server-side route of one ordinary dialog card.
// The browser receives only the card ID and request digest in its POST form.
type InboxDialog struct {
	ID         string
	Binding    string
	Digest     string
	Options    map[string]int
	FreeText   bool
	Permission bool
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

// OpenDialogs strictly reads open requests. A corrupt request, answer, or
// resolution produces one terminal-only item with a fixed reason; it never
// suppresses a readable sibling. Only a requests-directory failure is fatal.
func OpenDialogs(dir string, now time.Time) ([]DialogItem, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "requests"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	items := make([]DialogItem, 0, len(entries))
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !dialog.ValidDialogID(id) {
			continue
		}
		terminal := func() {
			items = append(items, DialogItem{ID: id, TerminalReason: dialogTerminalReason})
		}
		phase, _, _, _, err := dialog.Lookup(dir, id)
		if err != nil {
			terminal()
			continue
		}
		if phase != dialog.PhaseOpen {
			continue
		}
		raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(dir, "requests", id+".json"), boardDialogFileMax)
		if err != nil {
			terminal()
			continue
		}
		var req dialog.Request
		if json.Unmarshal(raw, &req) != nil || req.ID != id {
			terminal()
			continue
		}
		if !req.ExpiresAt.IsZero() && !now.Before(req.ExpiresAt) {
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
	return items, nil
}

// AttachDialogs replaces terminal-only prompt cards with verified open
// requests. Only question text and choices, or a fixed permission summary,
// reach OwnerItem. Request bytes, tool input, binding roots and parser errors
// stay in the server-only DialogItem.
func AttachDialogs(m *Model, items []DialogItem) {
	m.Inbox.Items = slices.DeleteFunc(m.Inbox.Items, func(it OwnerItem) bool { return strings.HasPrefix(it.ID, "agent-dialog/") })
	seats, prompts := map[string]bool{}, map[string]bool{}
	for _, it := range m.Inbox.Items {
		seats[it.ID] = true
		prompts[it.dialogPromptID] = it.dialogPromptID != ""
	}
	cards := make([]OwnerItem, 0, len(items))
	replaceIDs := map[string]bool{}
	replacePrompts := map[string]bool{}
	for _, item := range items {
		if dialog.External(item.Request) || item.Request.ToolCallID != "" {
			continue
		}
		opened := item.Request.OpenedAt
		if !opened.IsZero() && m.GeneratedAt.Sub(opened) <= m.Config.DialogWait {
			continue
		}
		seat := "dialog/" + item.SeatSession + "/" + item.SeatHandle
		card := dialogOwnerItemFromRequest(item)
		if card.dialog == nil {
			// A terminal-only dialog keeps the seat's own prompt card.
			if item.SeatHandle != "" && seats[seat] || item.Request.PromptID != "" && prompts[item.Request.PromptID] {
				continue
			}
		} else {
			replaceIDs[seat] = item.SeatHandle != ""
			replacePrompts[item.Request.PromptID] = item.Request.PromptID != ""
		}
		cards = append(cards, card)
	}
	m.Inbox.Items = slices.DeleteFunc(m.Inbox.Items, func(it OwnerItem) bool {
		return replaceIDs[it.ID] || it.dialogPromptID != "" && replacePrompts[it.dialogPromptID]
	})
	m.Inbox.Items = append(m.Inbox.Items, cards...)
	sortOwnerItems(m.Inbox.Items)
}

func dialogOwnerItemFromRequest(item DialogItem) OwnerItem {
	from := item.SeatHandle
	if from == "" {
		from = item.Request.Harness
	}
	owner := OwnerItem{
		ID:       "agent-dialog/" + item.ID,
		Kind:     "prompt",
		Title:    "Agent dialog needs a terminal answer",
		Summary:  "The board could not verify an open answerable request. Answer in terminal.",
		NoAnswer: dialogTerminalReason,
		Since:    item.Request.OpenedAt,
		Blocking: item.TerminalReason == "",
		From:     from,
	}
	if item.TerminalReason != "" || item.Digest == "" {
		return owner
	}
	req := item.Request
	route := &InboxDialog{ID: req.ID, Binding: item.Binding, Digest: item.Digest, Options: map[string]int{}, FreeText: req.FreeText, Permission: req.Kind == dialog.HistoryKindPermission}
	labels := map[string]bool{}
	numbers := map[int]bool{}
	denies := 0
	valid := req.ID == item.ID && (req.Kind == dialog.HistoryKindQuestion || req.Kind == dialog.HistoryKindPermission)
	for _, option := range req.Options {
		label := option.Label
		if label == "" || option.N <= 0 || labels[label] || numbers[option.N] {
			valid = false
		}
		labels[label], numbers[option.N] = true, true
		route.Options[label] = option.N
		if option.Deny {
			denies++
		}
		if req.Kind == dialog.HistoryKindQuestion || option.Deny {
			owner.Options = append(owner.Options, OwnerOption{Label: label})
		}
	}
	if req.Kind == dialog.HistoryKindQuestion {
		valid = valid && req.Text != "" && (len(req.Options) > 0 || req.FreeText)
		owner.Kind, owner.Title = "question", req.Text
		owner.Summary = "Answer the agent's question here or in its terminal."
	} else {
		valid = valid && denies == 1 && len(owner.Options) == 1
		owner.Kind, owner.Title = "permission", "Permission request"
		if req.Tool != "" {
			owner.Title += " (" + req.Tool + ")"
		}
		owner.Summary = "Deny here or answer in the agent's terminal. Allow requires signed owner approval."
		owner.NoAnswer = "Allow is not available on this board yet. Answer in terminal to inspect the full request."
	}
	if !valid {
		return dialogOwnerItemFromRequest(DialogItem{ID: item.ID, Request: dialog.Request{OpenedAt: req.OpenedAt, Harness: req.Harness}, TerminalReason: dialogTerminalReason})
	}
	owner.dialog = route
	return owner
}
