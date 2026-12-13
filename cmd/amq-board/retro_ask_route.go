package main

import (
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type retroAskRouteSeat struct {
	Session         string `json:"session,omitempty"`
	Handle          string `json:"handle,omitempty"`
	Binding         string `json:"binding,omitempty"`
	SeatUnresolved  bool   `json:"seat_unresolved,omitempty"`
	AMQQuestions    int    `json:"amq_questions"`
	DialogQuestions int    `json:"dialog_questions"`
}

type retroAskSeatKey struct {
	session, handle string
}

// retroAskRoutes compares owner questions sent through AMQ with resolved
// question dialogs left in chat. It reads only typed identities and counts;
// message bodies and dialog labels never enter the report.
func retroAskRoutes(state board.Snapshot, since, until time.Time) ([]retroAskRouteSeat, error) {
	rootSessions, nativeSeats, ambiguousRoots, ambiguousNative := retroAskSeatMaps(state)
	rows := map[retroAskSeatKey]*retroAskRouteSeat{}
	unresolved := map[string]*retroAskRouteSeat{}
	for _, message := range state.Messages {
		if message.Kind != format.KindQuestion || message.From == thread.HumanHandle || !slices.Contains(message.To, thread.HumanHandle) {
			continue
		}
		created, err := time.Parse(time.RFC3339Nano, message.Created)
		if err != nil {
			return nil, fmt.Errorf("owner question %s has an invalid creation time", message.ID)
		}
		if created.Before(since) || !until.IsZero() && !created.Before(until) {
			continue
		}
		key := retroAskSeatKey{session: message.Session, handle: message.From}
		row := rows[key]
		if row == nil {
			row = &retroAskRouteSeat{Session: key.session, Handle: key.handle}
			rows[key] = row
		}
		row.AMQQuestions++
	}
	entries, err := dialog.History(since)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !until.IsZero() && !entry.At.Before(until) {
			continue
		}
		seat, ok := retroAskDialogSeat(entry.Binding, rootSessions, nativeSeats, ambiguousRoots, ambiguousNative)
		if !ok {
			row := unresolved[entry.Binding]
			if row == nil {
				row = &retroAskRouteSeat{Binding: entry.Binding, SeatUnresolved: true}
				unresolved[entry.Binding] = row
			}
			row.DialogQuestions++
			continue
		}
		row := rows[seat]
		if row == nil {
			row = &retroAskRouteSeat{Session: seat.session, Handle: seat.handle}
			rows[seat] = row
		}
		row.DialogQuestions++
	}
	result := make([]retroAskRouteSeat, 0, len(rows)+len(unresolved))
	for _, row := range rows {
		result = append(result, *row)
	}
	for _, row := range unresolved {
		result = append(result, *row)
	}
	slices.SortFunc(result, func(a, b retroAskRouteSeat) int {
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
	return result, nil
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

func retroAskDialogSeat(name string, roots map[string]string, native map[string]retroAskSeatKey, ambiguousRoots, ambiguousNative map[string]bool) (retroAskSeatKey, bool) {
	record, err := binding.ReadNamed(name)
	if err != nil {
		return retroAskSeatKey{}, false
	}
	if record.Mailbox() || record.Seat.Handle != "" {
		root, handle := record.PiSeat()
		rootKey := retroAskRootKey(root)
		session, ok := roots[rootKey]
		if !ok || ambiguousRoots[rootKey] || handle == "" {
			return retroAskSeatKey{}, false
		}
		return retroAskSeatKey{session: session, handle: handle}, true
	}
	provider := record.Harness
	if provider == "" {
		provider, _, _ = strings.Cut(record.Target, ":")
	}
	key := provider + "\x00" + record.NativeSession
	seat, ok := native[key]
	if !ok || ambiguousNative[key] || record.NativeSession == "" {
		return retroAskSeatKey{}, false
	}
	return seat, true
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

func writeRetroAskRoutes(w io.Writer, routes []retroAskRouteSeat, heading string) error {
	if _, err := fmt.Fprintln(w, heading); err != nil {
		return err
	}
	table := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(table, "SEAT\tAMQ QUESTIONS\tCHAT DIALOGS"); err != nil {
		return err
	}
	for _, row := range routes {
		seat := row.Handle
		if row.Session != "" {
			seat = row.Session + "/" + row.Handle
		}
		if row.SeatUnresolved {
			seat = row.Binding + " (seat unresolved)"
		}
		if _, err := fmt.Fprintf(table, "%s\t%d\t%d\n", seat, row.AMQQuestions, row.DialogQuestions); err != nil {
			return err
		}
	}
	return table.Flush()
}
