package plan

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const (
	// OrderSummary states the shared priority-and-remaining-time order once
	// above the move rows instead of repeating it on every row.
	OrderSummary = "In order of priority and the time that is left."
	// NoSeatLabel names a move row that belongs to no live seat.
	NoSeatLabel = "no agent"
	// SyncCommand is the background command that publishes the stored plan.
	SyncCommand = "amq-board sync --watch"
)

// PresentOptions controls optional display projection for Present.
type PresentOptions struct {
	// Freshness is the maximum age before StaleNote is populated. Zero disables
	// the stale note.
	Freshness time.Duration
	// AccountName maps a raw account ID from an "account.<id>[.<window>]"
	// unknown field to a display-safe name, or "" to omit the account key.
	// When nil, Present omits any account ID that looks like a file path.
	AccountName func(accountID string) string
}

// Presentation is the shared display model used by both the CLI and the board.
type Presentation struct {
	StaleNote  string
	Constraint string
	Stages     []StageSummary
	OrderNote  string
	Moves      []MoveRow
	Notices    []string
	Unknown    []string
	From       string
}

type StageSummary struct {
	Name      string
	Open      int
	Admission int
	Takers    string
	Detail    string
}

type MoveRow struct {
	Seat     string
	Verb     Verb
	ItemID   string
	Item     string
	FullItem string
	Reason   string
}

// Summary formats a reason for a compact move row using the shared numberWords
// table from words.go so newly added reason fields stay in sync. For default
// ReasonOrder moves it omits the repeated order text (shown once above the
// rows) and omits seat-selection tie-breakers (reviewer rejection rate and
// open builds), which stay in String for --why and in JSON output.
func (r Reason) Summary() string {
	var numbers []string
	for _, word := range numberWords {
		if word.name == "reviewer_rejection_rate" {
			continue
		}
		if word.name == "open_builds" && (r.Code == ReasonOrder || r.Code == ReasonBuilder) {
			continue
		}
		if v, ok := r.Numbers[word.name]; ok && v >= 0 {
			numbers = append(numbers, word.text(v))
		}
	}
	var text string
	switch {
	case r.Code == ReasonOrder && r.Text == reasonText[ReasonOrder] && len(numbers) > 0:
		text = strings.Join(numbers, ", ")
	case len(numbers) > 0:
		text = r.Text + ": " + strings.Join(numbers, ", ")
	default:
		text = r.Text
	}
	if end, err := time.Parse(time.RFC3339, r.WaitFor); err == nil {
		return text + "; until " + end.Format("Mon 15:04 MST")
	}
	if r.WaitFor != "" {
		text += "; waits for " + r.WaitFor
	}
	return text
}

// Present builds the shared display model of a stored World and Plan for both
// the CLI and the board.
func Present(world World, computed Plan, now time.Time, opts PresentOptions) Presentation {
	out := Presentation{
		Constraint: computed.Constraint,
	}
	for _, stage := range computed.Stages {
		if stage.Open == 0 {
			continue
		}
		takers := ""
		if stage.Available > 0 || (stage.Stage == Building && (stage.Blocked != 0 || stage.Backlog != 0)) {
			takers = stage.Takers()
		}
		out.Stages = append(out.Stages, StageSummary{
			Name:      stage.Stage.Word(),
			Open:      stage.Open,
			Admission: stage.Admission,
			Takers:    takers,
			Detail:    stageDetail(stage.Admission, takers),
		})
	}
	seatName, itemName, fullItemName := SeatNames(world), ItemNames(world), fullItemNames(world)
	for _, move := range computed.Moves {
		if move.Because.Code == ReasonOrder && move.Because.Text == reasonText[ReasonOrder] {
			out.OrderNote = OrderSummary
		}
		seat := seatName(move.Seat)
		if seat == "" {
			seat = NoSeatLabel
		}
		out.Moves = append(out.Moves, MoveRow{
			Seat:     seat,
			Verb:     move.Verb,
			ItemID:   move.Item,
			Item:     itemName(move.Item),
			FullItem: fullItemName(move.Item),
			Reason:   move.Because.Summary(),
		})
	}
	out.Notices = computed.ProjectLines()
	out.Unknown = presentUnknowns(computed.Unknown, world, seatName, opts.AccountName)
	if !computed.ComputedAt.IsZero() && !now.IsZero() {
		age := max(0, now.Sub(computed.ComputedAt))
		ageWords := Age(age)
		if opts.Freshness > 0 && age > opts.Freshness {
			out.StaleNote = fmt.Sprintf("This plan is %s old. Check that %s runs.", ageWords, SyncCommand)
		}
		out.From = fmt.Sprintf("From: snapshot %d, %s old. Advice only.", computed.Generation, ageWords)
	} else {
		out.From = fmt.Sprintf("From: snapshot %d. Advice only.", computed.Generation)
	}
	return out
}

// SeatNames returns the handle of a seat, with its session when the handle is
// not unique, and the whole identity for a seat outside the world.
func SeatNames(world World) func(string) string {
	seats, handles := map[string]Seat{}, map[string]int{}
	for _, seat := range world.Seats {
		seats[SeatID(seat.Host, seat.Session, seat.Handle)] = seat
		handles[seat.Handle]++
	}
	return func(id string) string {
		if id == "" {
			return ""
		}
		seat, known := seats[id]
		switch {
		case !known:
			return id
		case handles[seat.Handle] > 1:
			return seat.Session + "/" + seat.Handle
		}
		return seat.Handle
	}
}

// ItemNames returns the item ID with its title truncated to 40 runes.
func ItemNames(world World) func(string) string {
	titles := map[string]string{}
	for _, item := range world.Items {
		titles[item.ID] = item.Title
	}
	return func(id string) string {
		if id == "" {
			return ""
		}
		title := []rune(titles[id])
		if len(title) > 40 {
			title = append(title[:39], '…')
		}
		return strings.TrimSpace(id + " " + string(title))
	}
}

func fullItemNames(world World) func(string) string {
	titles := map[string]string{}
	for _, item := range world.Items {
		titles[item.ID] = item.Title
	}
	return func(id string) string {
		if id == "" {
			return ""
		}
		return strings.TrimSpace(id + " " + titles[id])
	}
}

// Age formats a plan age as seconds under a minute and Span above.
func Age(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%.0f s", max(0, d.Seconds()))
	}
	return Span(d.Hours())
}

// UnknownSummary returns the folded disclosure label for unknown inputs.
func UnknownSummary(n int) string {
	if n == 1 {
		return "1 thing is not known"
	}
	return fmt.Sprintf("%d things are not known", n)
}

func stageDetail(admission int, takers string) string {
	var parts []string
	if admission > 0 {
		parts = append(parts, fmt.Sprintf("up to %d per worker", admission))
	}
	if takers != "" {
		parts = append(parts, takers)
	}
	return strings.Join(parts, "; ")
}

func presentUnknowns(unknowns []Unknown, world World, seatName func(string) string, accountName func(string) string) []string {
	type missing struct {
		field, effect string
		login         bool
	}
	var order []missing
	seen := map[missing]bool{}
	touched := map[missing][]string{}
	for _, u := range unknowns {
		field, isLogin := sanitizeUnknownAccount(world, u.Field, accountName)
		key := missing{field: field, effect: u.Effect, login: isLogin}
		if !seen[key] {
			seen[key] = true
			order = append(order, key)
		}
		if target := strings.TrimSpace(u.Item + " " + seatName(u.Seat)); target != "" {
			touched[key] = append(touched[key], target)
		}
	}
	out := make([]string, 0, len(order))
	for _, key := range order {
		who := touched[key]
		if key.login {
			subject := key.field
			if len(who) > 3 {
				subject += fmt.Sprintf(", used by %s and %d more", strings.Join(who[:3], ", "), len(who)-3)
			} else if len(who) > 0 {
				subject += ", used by " + strings.Join(who, ", ")
			}
			out = append(out, subject+": "+key.effect)
			continue
		}
		subject := strings.ReplaceAll(key.field, "_", " ")
		switch key.field {
		case "author":
			if len(who) > 0 {
				subject = "who built " + strings.Join(who, ", ")
			}
		case "holder":
			if len(who) > 0 {
				subject = "who holds " + strings.Join(who, ", ")
			}
		default:
			if len(who) > 3 {
				subject += fmt.Sprintf(" of %s and %d more", strings.Join(who[:3], ", "), len(who)-3)
			} else if len(who) > 0 {
				subject += " of " + strings.Join(who, ", ")
			}
		}
		if title, ok := startingTimeTitle(key.field); ok {
			out = append(out, title+" are "+key.effect+".")
			continue
		}
		out = append(out, subject+": "+key.effect)
	}
	return out
}

func startingTimeTitle(field string) (string, bool) {
	switch field {
	case "build_time":
		return "Build times", true
	case "review_time":
		return "Review times", true
	case "repair_time":
		return "Repair times", true
	case "release_time":
		return "Release times", true
	case "review_pass_rate":
		return "Review pass rates", true
	default:
		return "", false
	}
}

func sanitizeUnknownAccount(world World, field string, accountName func(string) string) (string, bool) {
	rest, isAccount := strings.CutPrefix(field, "account.")
	if !isAccount {
		return field, false
	}
	accountID, windowName := splitAccountField(world, rest)
	var pub string
	if accountName != nil {
		pub = accountName(accountID)
	} else if !filepath.IsAbs(accountID) && !strings.ContainsAny(accountID, `/\`) {
		pub = accountID
	}
	if strings.ContainsAny(windowName, `/\`) {
		windowName = ""
	}
	switch {
	case pub != "" && windowName != "":
		return "login " + pub + " (" + windowName + ")", true
	case pub != "":
		return "login " + pub, true
	case windowName != "":
		return "login (" + windowName + ")", true
	default:
		return "login", true
	}
}

func splitAccountField(world World, rest string) (accountID, windowName string) {
	matched := ""
	consider := func(id string) {
		if id == "" || len(id) <= len(matched) {
			return
		}
		if rest == id || strings.HasPrefix(rest, id+".") {
			matched = id
		}
	}
	for _, account := range world.Accounts {
		consider(account.ID)
	}
	for _, seat := range world.Seats {
		consider(seat.Account)
	}
	if matched != "" {
		return matched, strings.TrimPrefix(strings.TrimPrefix(rest, matched), ".")
	}
	if dot := strings.LastIndexByte(rest, '.'); dot > 0 && !strings.ContainsAny(rest[dot+1:], `/\`) {
		if prev := rest[dot-1]; prev != '/' && prev != '\\' {
			return rest[:dot], rest[dot+1:]
		}
	}
	return rest, ""
}
