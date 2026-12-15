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
	ID            string
	Binding       string
	Digest        string
	Options       map[string]int
	OptionNumbers []int
	FreeText      bool
	Permission    bool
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
	seatPrompts, prompts := map[string]string{}, map[string]bool{}
	for _, it := range m.Inbox.Items {
		seatPrompts[it.ID] = it.dialogPromptID
		prompts[it.dialogPromptID] = it.dialogPromptID != ""
	}
	handleCounts := map[string]int{}
	for _, item := range items {
		handleCounts[item.SeatHandle]++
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
		seatPrompt, hasSeat := seatPrompts[seat]
		exactSeat := item.SeatHandle != "" && hasSeat && seatPrompt == item.Request.PromptID
		card := dialogOwnerItemFromRequest(item)
		if card.dialog == nil {
			// A terminal-only dialog keeps every unmatched prompt card.
			if exactSeat || item.Request.PromptID != "" && prompts[item.Request.PromptID] {
				continue
			}
		} else {
			replaceIDs[seat] = exactSeat
			replacePrompts[item.Request.PromptID] = item.Request.PromptID != ""
		}
		if item.SeatSession != "" && handleCounts[item.SeatHandle] > 1 {
			card.From = item.SeatHandle + " (" + item.SeatSession + ")"
		}
		cards = append(cards, card)
	}
	m.Inbox.Items = slices.DeleteFunc(m.Inbox.Items, func(it OwnerItem) bool {
		return replaceIDs[it.ID] || it.dialogPromptID != "" && replacePrompts[it.dialogPromptID]
	})
	m.Inbox.Items = append(m.Inbox.Items, cards...)
	sortOwnerItems(m.Inbox.Items)
}

// FoldDialogOverlayRevision adds dialog visibility and exact rendered request
// digests to the owner-overlay change signal. The public revision is an HMAC;
// request text, bindings and raw digests never become the revision itself.
func FoldDialogOverlayRevision(m *Model) {
	type card struct {
		ID, Digest, NoAnswer string
		Blocking             bool
	}
	state := struct {
		Previous   string
		Incomplete bool
		Cards      []card
	}{Previous: m.OverlayRevision, Incomplete: m.Inbox.DialogsUnavailable}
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
	class := dialog.ClassifyBoardRequest(req)
	if req.ID != item.ID || class == dialog.BoardAnswerTerminal {
		return dialogOwnerItemFromRequest(DialogItem{ID: item.ID, SeatHandle: item.SeatHandle, Request: dialog.Request{OpenedAt: req.OpenedAt, Harness: req.Harness}, TerminalReason: dialogTerminalReason})
	}
	route := &InboxDialog{ID: req.ID, Binding: item.Binding, Digest: item.Digest, Options: map[string]int{}, FreeText: req.FreeText, Permission: class == dialog.BoardAnswerDeny}
	if class == dialog.BoardAnswerQuestion {
		owner.Kind, owner.Title = "question", req.Text
		owner.Summary = "Answer the agent's question here or in its terminal."
		owner.NoAnswer = ""
		for _, option := range req.Options {
			owner.Options = append(owner.Options, OwnerOption{Label: option.Label})
			route.Options[strconv.Itoa(option.N)] = option.N
			route.OptionNumbers = append(route.OptionNumbers, option.N)
		}
	} else {
		owner.Kind, owner.Title = "permission", "Permission request"
		owner.Summary = "Deny here or answer in the agent's terminal. Allow requires signed owner approval."
		owner.NoAnswer = "Allow is not available on this board yet. Answer in terminal to inspect the full request."
		for _, option := range req.Options {
			route.Options[strconv.Itoa(option.N)] = option.N
			if option.Deny {
				owner.Options = []OwnerOption{{Label: "Deny"}}
				route.OptionNumbers = []int{option.N}
			}
		}
	}
	owner.dialog = route
	return owner
}
