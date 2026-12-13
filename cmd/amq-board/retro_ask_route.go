package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type retroAskRouteSeat = board.RetroAskRouteSeat

type retroAskRouteFacts struct {
	DialogUnavailable      string    `json:"dialog_unavailable,omitempty"`
	DialogUnavailableCause string    `json:"dialog_unavailable_cause,omitempty"`
	AMQLowerBound          bool      `json:"amq_lower_bound,omitempty"`
	LowerBound             bool      `json:"lower_bound,omitempty"`
	HistoryRotated         bool      `json:"history_rotated,omitempty"`
	OldestRetained         time.Time `json:"oldest_retained,omitzero"`
	SkippedLines           int       `json:"skipped_lines,omitempty"`
	UndatedQuestions       int       `json:"undated_questions,omitempty"`
	UnattributedQuestions  int       `json:"unattributed_questions,omitempty"`
}

type retroAskRouteResult struct {
	routes []retroAskRouteSeat
	facts  retroAskRouteFacts
}

type retroAskSeatKey struct {
	session, handle string
}

type retroDialogBinding struct {
	seat    retroAskSeatKey
	boundAt time.Time
	ok      bool
	skip    bool
	native  bool
	redact  bool
}

type retroAskBindingFacts struct {
	tombstones     map[string]binding.Binding
	tombstonesRead bool
}

func readRetroAskBindingFacts() retroAskBindingFacts {
	records, err := binding.Tombstones()
	facts := retroAskBindingFacts{tombstones: map[string]binding.Binding{}, tombstonesRead: err == nil}
	for _, record := range records {
		facts.tombstones[record.Name] = record
	}
	return facts
}

// retroAskRoutes compares owner questions sent through AMQ with resolved
// question dialogs left in chat. It reads only typed identities and counts;
// message bodies and dialog labels never enter the report.
func retroAskRoutes(state board.Snapshot, since, until time.Time) retroAskRouteResult {
	history, err := dialog.History(since)
	return retroAskRoutesFromHistory(state, since, until, history, err, readRetroAskBindingFacts())
}

func retroAskRoutesForCompare(state board.Snapshot, current, previous board.RetroWindow) (retroAskRouteResult, retroAskRouteResult) {
	history, err := dialog.History(previous.Since)
	bindingFacts := readRetroAskBindingFacts()
	return retroAskRoutesFromHistory(state, current.Since, current.Until, history, err, bindingFacts),
		retroAskRoutesFromHistory(state, previous.Since, previous.Until, history, err, bindingFacts)
}

func retroAskRoutesFromHistory(state board.Snapshot, since, until time.Time, history dialog.HistoryReport, historyErr error, bindingFacts retroAskBindingFacts) retroAskRouteResult {
	result := retroAskRouteResult{routes: []retroAskRouteSeat{}}
	result.facts = retroAskRouteFacts{
		HistoryRotated: history.Rotated, OldestRetained: history.OldestRetained, SkippedLines: history.SkippedLines,
		AMQLowerBound: state.AMQHistoryLowerBound(since),
		LowerBound:    historyErr != nil || history.SkippedLines > 0 || history.Rotated,
	}
	if historyErr != nil {
		result.facts.DialogUnavailable = "history_unavailable"
		result.facts.DialogUnavailableCause = retroHistoryErrorCode(historyErr)
	}
	rootSessions, nativeSeats, ambiguousRoots, ambiguousNative := retroAskSeatMaps(state)
	rows := map[retroAskSeatKey]*retroAskRouteSeat{}
	unresolved := map[string]*retroAskRouteSeat{}
	for _, message := range state.Messages {
		if message.Kind != format.KindQuestion || message.From == thread.HumanHandle || !slices.Contains(message.To, thread.HumanHandle) {
			continue
		}
		created, err := time.Parse(time.RFC3339Nano, message.Created)
		if err != nil {
			result.facts.UndatedQuestions++
			continue
		}
		if created.Before(since) || !until.IsZero() && !created.Before(until) {
			continue
		}
		sender, ok := state.MessageSender(message)
		if !ok {
			result.facts.UnattributedQuestions++
			continue
		}
		if sender.Project != "" {
			continue
		}
		key := retroAskSeatKey{session: sender.Session, handle: sender.Handle}
		row := rows[key]
		if row == nil {
			row = &retroAskRouteSeat{Session: key.session, Handle: key.handle}
			rows[key] = row
		}
		row.AMQQuestions++
	}
	bindings := map[string]retroDialogBinding{}
	if historyErr == nil {
		for _, entry := range history.Entries {
			if entry.At.Before(since) || !until.IsZero() && !entry.At.Before(until) || entry.Kind == dialog.HistoryKindPermission {
				continue
			}
			var row *retroAskRouteSeat
			if entry.Binding != binding.LegacyName && binding.ValidName(entry.Binding) != nil {
				row = unresolved["invalid binding"]
				if row == nil {
					row = &retroAskRouteSeat{Binding: "invalid binding", SeatUnresolved: true}
					unresolved["invalid binding"] = row
				}
			} else {
				resolution, cached := bindings[entry.Binding]
				if !cached {
					resolution = retroAskDialogSeat(entry.Binding, rootSessions, nativeSeats, ambiguousRoots, ambiguousNative, bindingFacts)
					bindings[entry.Binding] = resolution
				}
				if resolution.skip {
					continue
				}
				if resolution.redact {
					row = unresolved["binding unavailable"]
					if row == nil {
						row = &retroAskRouteSeat{Binding: "binding unavailable", SeatUnresolved: true}
						unresolved["binding unavailable"] = row
					}
				} else if resolution.ok && (!resolution.native || !resolution.boundAt.After(entry.OpenedAt)) {
					row = rows[resolution.seat]
					if row == nil {
						row = &retroAskRouteSeat{Session: resolution.seat.session, Handle: resolution.seat.handle}
						rows[resolution.seat] = row
					}
				} else {
					row = unresolved[entry.Binding]
					if row == nil {
						row = &retroAskRouteSeat{Binding: entry.Binding, SeatUnresolved: true}
						unresolved[entry.Binding] = row
					}
				}
			}
			if entry.Kind == dialog.HistoryKindQuestion {
				row.DialogQuestions++
			} else {
				row.UnknownKindDialogs++
			}
		}
	}
	for _, row := range rows {
		if result.facts.DialogUnavailable != "" {
			row.DialogUnavailable = true
		}
		result.routes = append(result.routes, *row)
	}
	for _, row := range unresolved {
		if result.facts.DialogUnavailable != "" {
			row.DialogUnavailable = true
		}
		result.routes = append(result.routes, *row)
	}
	slices.SortFunc(result.routes, func(a, b retroAskRouteSeat) int {
		if a.SeatUnresolved != b.SeatUnresolved {
			if a.SeatUnresolved {
				return 1
			}
			return -1
		}
		if a.SeatUnresolved {
			return strings.Compare(a.Binding, b.Binding)
		}
		if a.Session != b.Session {
			return strings.Compare(a.Session, b.Session)
		}
		return strings.Compare(a.Handle, b.Handle)
	})
	return result
}

func retroAskSeatMaps(state board.Snapshot) (map[string]string, map[string]retroAskSeatKey, map[string]bool, map[string]bool) {
	roots := map[string]string{}
	native := map[string]retroAskSeatKey{}
	ambiguousRoots := map[string]bool{}
	ambiguousNative := map[string]bool{}
	for _, named := range state.Input.Results {
		amq := named.Result.AMQ
		if amq == nil {
			continue
		}
		addRoot := func(root, session string) {
			key := retroAskRootKey(root)
			if key == "" {
				return
			}
			if previous, ok := roots[key]; ok && previous != session {
				ambiguousRoots[key] = true
			}
			roots[key] = session
		}
		addRoot(amq.BaseRoot, "")
		for _, session := range amq.Sessions {
			addRoot(session.Path, session.Name)
		}
		for _, conversation := range amq.Conversations {
			if conversation.State != "ready" || conversation.Provider == "" || conversation.ID == "" {
				continue
			}
			key := conversation.Provider + "\x00" + conversation.ID
			seat := retroAskSeatKey{session: conversation.Session, handle: conversation.Handle}
			if previous, ok := native[key]; ok && previous != seat {
				ambiguousNative[key] = true
			}
			native[key] = seat
		}
	}
	return roots, native, ambiguousRoots, ambiguousNative
}

func retroAskDialogSeat(name string, roots map[string]string, native map[string]retroAskSeatKey, ambiguousRoots, ambiguousNative map[string]bool, bindingFacts retroAskBindingFacts) retroDialogBinding {
	record, err := binding.ReadNamed(name)
	retired := false
	if errors.Is(err, binding.ErrNone) {
		if !bindingFacts.tombstonesRead {
			return retroDialogBinding{redact: true}
		}
		var ok bool
		record, ok = bindingFacts.tombstones[name]
		if !ok {
			return retroDialogBinding{redact: true}
		}
		retired = true
	} else if err != nil {
		return retroDialogBinding{redact: true}
	}
	recordRoot := record.Root
	if record.Mailbox() || record.Seat.Handle != "" {
		recordRoot, _ = record.PiSeat()
	}
	rootKey := retroAskRootKey(recordRoot)
	if _, ok := roots[rootKey]; !ok {
		return retroDialogBinding{skip: true}
	}
	if retired {
		return retroDialogBinding{}
	}
	resolution := retroDialogBinding{native: !record.Mailbox() && record.Seat.Handle == ""}
	if resolution.native {
		resolution.boundAt, err = time.Parse(time.RFC3339, record.BoundAt)
		if err != nil {
			return resolution
		}
	}
	if record.Mailbox() || record.Seat.Handle != "" {
		root, handle := record.PiSeat()
		seatRoot := retroAskRootKey(root)
		session, ok := roots[seatRoot]
		if !ok {
			return retroDialogBinding{skip: true}
		}
		if ambiguousRoots[seatRoot] || handle == "" {
			return resolution
		}
		resolution.seat = retroAskSeatKey{session: session, handle: handle}
		resolution.ok = true
		return resolution
	}
	if ambiguousRoots[rootKey] {
		return resolution
	}
	provider := record.Harness
	if provider == "" {
		provider, _, _ = strings.Cut(record.Target, ":")
	}
	key := provider + "\x00" + record.NativeSession
	seat, ok := native[key]
	if !ok || ambiguousNative[key] || record.NativeSession == "" {
		return resolution
	}
	resolution.seat = seat
	resolution.ok = true
	return resolution
}

func retroHistoryErrorCode(err error) string {
	switch {
	case errors.Is(err, fsq.ErrNotRegularFile):
		return "not_regular_file"
	case errors.Is(err, fsq.ErrPathIsSymlink):
		return "path_is_symlink"
	case errors.Is(err, os.ErrPermission):
		return "permission_denied"
	default:
		return "read_failed"
	}
}

func retroAskRootKey(root string) string {
	if root == "" {
		return ""
	}
	root = filepath.Clean(root)
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	return root
}

func writeRetroAskRoutes(w io.Writer, result retroAskRouteResult, heading string) error {
	if _, err := fmt.Fprintln(w, heading); err != nil {
		return err
	}
	if result.facts.DialogUnavailable != "" {
		unavailable := result.facts.DialogUnavailable
		if result.facts.DialogUnavailableCause != "" {
			unavailable += " (" + result.facts.DialogUnavailableCause + ")"
		}
		if _, err := fmt.Fprintln(w, "Dialog counts unavailable: "+unavailable); err != nil {
			return err
		}
	}
	if result.facts.AMQLowerBound {
		if _, err := fmt.Fprintln(w, "AMQ question counts are a lower bound (partial history)."); err != nil {
			return err
		}
	}
	if result.facts.LowerBound {
		if _, err := fmt.Fprintln(w, "Dialog counts are a lower bound."); err != nil {
			return err
		}
	}
	if !result.facts.OldestRetained.IsZero() {
		if _, err := fmt.Fprintln(w, "Oldest retained dialog: "+result.facts.OldestRetained.UTC().Format(time.RFC3339)); err != nil {
			return err
		}
	}
	if result.facts.SkippedLines > 0 {
		if _, err := fmt.Fprintf(w, "Malformed history lines skipped: %d\n", result.facts.SkippedLines); err != nil {
			return err
		}
	}
	if result.facts.UndatedQuestions > 0 {
		if _, err := fmt.Fprintf(w, "Undated owner questions: %d\n", result.facts.UndatedQuestions); err != nil {
			return err
		}
	}
	if result.facts.UnattributedQuestions > 0 {
		if _, err := fmt.Fprintf(w, "Unattributed owner questions: %d\n", result.facts.UnattributedQuestions); err != nil {
			return err
		}
	}
	table := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(table, "SEAT\tAMQ QUESTIONS\tCHAT DIALOGS\tUNKNOWN KIND"); err != nil {
		return err
	}
	for _, row := range result.routes {
		seat := board.RetroAskRouteLabel(row)
		amq := strconv.Itoa(row.AMQQuestions)
		if result.facts.AMQLowerBound {
			amq = "at least " + amq
		}
		dialogs := strconv.Itoa(row.DialogQuestions)
		unknown := strconv.Itoa(row.UnknownKindDialogs)
		if row.DialogUnavailable {
			dialogs, unknown = "unavailable", "unavailable"
		} else if result.facts.LowerBound {
			dialogs, unknown = "at least "+dialogs, "at least "+unknown
		}
		if _, err := fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", seat, amq, dialogs, unknown); err != nil {
			return err
		}
	}
	return table.Flush()
}
