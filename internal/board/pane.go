package board

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const PaneSchema = "amq/board-pane/v1"
const PaneJSONLimit = 4 << 20
const paneWaitingLimit = 100
const paneSourceLimit = 32

type PaneColumn struct {
	ID    Column `json:"id"`
	Total int    `json:"total"`
}
type PaneSource struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Partial bool   `json:"partial"`
	// Detail explains a degraded source, so the live page can show a
	// publication error without reading the whole model.
	Detail     string `json:"detail,omitempty"`
	ReadFailed bool   `json:"read_failed,omitempty"`
}
type PaneStrip struct {
	TaskID  string    `json:"task_id,omitempty"`
	ID      string    `json:"id,omitempty"`
	Kind    string    `json:"kind,omitempty"`
	Title   string    `json:"title"`
	Summary string    `json:"summary,omitempty"`
	Reason  string    `json:"reason"`
	Since   time.Time `json:"since"`
	Command string    `json:"command"`
	Stage   Stage     `json:"stage,omitempty"`
	// Blocking marks a question that holds other work until it is ruled on:
	// a task card has no such flag, and beads or pull requests leave it false.
	Blocking bool `json:"blocking,omitempty"`
}

// PaneModel is a bounded presentation of current tasks, never an evidence export.
type PaneModel struct {
	Schema              string       `json:"schema"`
	Generation          uint64       `json:"generation"`
	OverlayRevision     string       `json:"overlay_revision,omitempty"`
	GeneratedAt         time.Time    `json:"generated_at"`
	PublishedAt         time.Time    `json:"published_at"`
	ConfirmedAt         time.Time    `json:"confirmed_at,omitzero"`
	Stale               bool         `json:"stale"`
	PublishedAgeSeconds int64        `json:"published_age_seconds"`
	AnswerHoldMS        int64        `json:"answer_hold_ms"`
	Dir                 string       `json:"dir"`
	Project             string       `json:"project"`
	Columns             []PaneColumn `json:"columns"`
	CurrentTotal        int          `json:"current_total"`
	Waiting             []PaneStrip  `json:"waiting"`
	WaitingTotal        int          `json:"waiting_total"`
	WaitingOmitted      int          `json:"waiting_omitted"`
	Sources             []PaneSource `json:"sources"`
	SourcesOmitted      int          `json:"sources_omitted"`
}

func paneText(text string, limit int) string {
	out := make([]rune, 0, limit)
	for _, r := range text {
		switch r {
		case '\t', '\n', '\r', '\v', '\f', '\u2028', '\u2029':
			r = ' '
		default:
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				continue
			}
		}
		if len(out) == limit {
			return string(out[:limit-1]) + "…"
		}
		out = append(out, r)
	}
	return string(out)
}
func paneCommand(command string) bool {
	if strings.TrimSpace(command) == "" || !utf8.ValidString(command) || utf8.RuneCountInString(command) > 4096 {
		return false
	}
	for _, r := range command {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

// ProjectPane retains complete current counts while bounding display rows.
func ProjectPane(model Model) PaneModel {
	model = publicPathModel(model)
	label := paneText(projectLabel(model.Project, model.Dir), 160)
	p := PaneModel{Schema: PaneSchema, Generation: model.Generation, OverlayRevision: model.OverlayRevision, GeneratedAt: model.GeneratedAt, PublishedAt: model.PublishedAt, ConfirmedAt: model.ConfirmedAt, Stale: model.Stale, PublishedAgeSeconds: model.PublishedAgeSeconds, AnswerHoldMS: int64(model.Config.AnswerHold / time.Millisecond), Dir: label, Project: label, Columns: []PaneColumn{}, Waiting: []PaneStrip{}, Sources: []PaneSource{}}
	// Needs you counts every Inbox item on every face, in its own order.
	// card; every other Inbox row names its path-safe id, kind and reason.
	p.WaitingTotal = len(model.Inbox.Items)
	cardByID := map[string]Card{}
	for _, column := range model.Columns {
		total := len(column.Cards)
		p.Columns = append(p.Columns, PaneColumn{ID: column.ID, Total: total})
		p.CurrentTotal += total
		if column.ID == ColumnWaiting {
			for _, card := range column.Cards {
				cardByID[card.ID] = card
			}
		}
	}
	for _, it := range model.Inbox.Items {
		if len(p.Waiting) == paneWaitingLimit {
			break
		}
		if card, ok := cardByID[it.ID]; ok {
			strip := PaneStrip{TaskID: paneText(card.ID, 256), Title: paneText(card.Title, 160), Summary: paneText(cardSentence(card), 160), Reason: paneText(card.Reason.Text, 160), Since: card.Reason.Since, Stage: card.Stage}
			for _, action := range card.Actions {
				if action.Purpose != ActionContext || !paneCommand(action.Command) {
					continue
				}
				strip.Command = action.Command
				break
			}
			p.Waiting = append(p.Waiting, strip)
			continue
		}
		strip := PaneStrip{ID: inboxAnchor(it.ID), Kind: it.Kind, Title: paneText(it.Title, 160), Summary: paneText(it.Summary, 160), Reason: "", Since: it.Since, Blocking: it.Blocking}
		if it.Read != nil && paneCommand(it.Read.Command) {
			strip.Command = it.Read.Command
		}
		if it.Read == nil || !paneCommand(it.Read.Command) {
			for _, a := range it.Answer {
				if a.Purpose == ActionContext && paneCommand(a.Command) {
					strip.Command = a.Command
					break
				}
			}
		}
		p.Waiting = append(p.Waiting, strip)
	}
	p.WaitingOmitted = p.WaitingTotal - len(p.Waiting)
	// The cap must never drop a publication error: board-state first, then
	// the other degraded sources, then the healthy ones, each in model order.
	rank := func(v SourceView) int {
		switch {
		case (v.Name == "board-state" || v.Name == "board-collector") && v.Status == StatusDegraded:
			return 0
		case v.Status == StatusDegraded:
			return 1
		}
		return 2
	}
	ordered := append([]SourceView(nil), model.Sources...)
	sort.SliceStable(ordered, func(i, j int) bool { return rank(ordered[i]) < rank(ordered[j]) })
	for _, source := range ordered {
		if len(p.Sources) == paneSourceLimit {
			break
		}
		entry := PaneSource{Name: paneText(source.Name, 40), Status: paneText(string(source.Status), 20), Partial: source.Partial, ReadFailed: source.ReadFailed}
		if source.Status == StatusDegraded {
			entry.Detail = paneText(source.Detail, 200)
		}
		p.Sources = append(p.Sources, entry)
	}
	p.SourcesOmitted = len(model.Sources) - len(p.Sources)
	return p
}

// PaneJSON is shared by the CLI and cached HTTP route. Overflow emits no data.
func PaneJSON(model Model) ([]byte, error) {
	data, err := json.Marshal(ProjectPane(model))
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	if len(data) > PaneJSONLimit {
		return nil, errors.New("board pane projection exceeds 4 MiB")
	}
	return data, nil
}
