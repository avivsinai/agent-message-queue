package cli

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge/link"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
)

const (
	// whoAllBudget bounds the work with all peers together. The exchanges end
	// earlier, so a miss can still be recorded inside the budget.
	whoAllBudget      = 5 * time.Second
	whoExchangeBudget = 4500 * time.Millisecond
	// Split the remaining time between committing a result and printing
	// all rows. A busy cache must never consume the whole command budget.
	whoCommitBudget = (whoAllBudget - whoExchangeBudget) / 2
)

// whoPeer is a snapshot of one binding with a paired host.
type whoPeer struct {
	Unavailable error    // no safe pairing snapshot, so even cached rows are withheld
	LinkID      string   // also pins the transport key and physical delivery root
	Pairing     [32]byte // the full digest of the pairing
	Key         ed25519.PublicKey
	Binding     xferv3.WhoBinding // the issuer and what it may show here
	// Open returns a new authenticated connection, or an error when ctx ends.
	Open func(ctx context.Context) (whoLink, error)
	// WhileCurrent runs fn once while nothing can change the pairing and it
	// is still the one in this snapshot. Otherwise it returns an error and
	// does not run fn. It must not wait longer than ctx or for the network.
	WhileCurrent func(ctx context.Context, fn func()) error
}

type whoAllRequest struct {
	Local   whoLocal
	Peers   []whoPeer
	Session string // show only this session; no peer learns the name
	JSON    bool
	Now     func() time.Time
	Out     io.Writer
	Notes   io.Writer
}

// whoRow is one line of the list. Null and "unknown" mean that the host did
// not say or was never reached. A null handle stands for a host with no agent
// to show, and an empty session is the base queue.
type whoRow struct {
	Host        string     `json:"host"`
	Local       bool       `json:"local"`
	Person      *string    `json:"person"`
	Project     *string    `json:"project"`
	Session     *string    `json:"session"`
	Handle      *string    `json:"handle"`
	Harness     string     `json:"harness"`
	State       string     `json:"state"`
	Since       *time.Time `json:"since"`
	Task        string     `json:"task,omitempty"`
	AsOf        *time.Time `json:"as_of"`
	SilentSince *time.Time `json:"silent_since"`
}

// writeWhoAll lists the agents of this host and of each given peer. A peer
// that does not answer shows its last valid list, or an unknown one, and does
// not hold up the others.
func writeWhoAll(ctx context.Context, req whoAllRequest) error {
	card, err := req.Local.Card(req.Now())
	if err != nil {
		return err
	}
	rows := whoRows(req.Local.Binding, card, time.Time{})
	for i := range rows {
		rows[i].Local = true
	}

	budget, cancel := context.WithTimeout(ctx, whoAllBudget)
	defer cancel()
	results := make([]whoResult, len(req.Peers))
	var workers sync.WaitGroup
	for i, peer := range req.Peers {
		workers.Go(func() { results[i] = peer.list(budget, ctx, req.Now) })
	}
	workers.Wait()
	// The user stopped the command, so a missing answer says nothing.
	if err := ctx.Err(); err != nil {
		return err
	}
	for i, peer := range req.Peers {
		rows = append(rows, whoRows(peer.Binding, results[i].record.card, results[i].record.SilentSince)...)
		if results[i].note != "" {
			if _, err := fmt.Fprintf(req.Notes, "note: %s: %s\n", peer.Binding.Issuer, results[i].note); err != nil {
				return err
			}
		}
	}
	if req.Session != "" {
		rows = slices.DeleteFunc(rows, func(row whoRow) bool { return !row.mayBeIn(req.Session) })
		if len(rows) == 0 {
			return NotFoundError("session %q not found", req.Session)
		}
	}
	slices.SortStableFunc(rows, func(a, b whoRow) int {
		return cmp.Or(strings.Compare(a.Host, b.Host), strings.Compare(whoText(a.Project, ""), whoText(b.Project, "")),
			strings.Compare(whoText(a.Session, ""), whoText(b.Session, "")), strings.Compare(whoText(a.Handle, ""), whoText(b.Handle, "")))
	})
	if req.JSON {
		return writeJSON(req.Out, rows)
	}
	return writeWhoTable(req.Out, rows)
}

type whoResult struct {
	record whoRecord
	note   string
}

// list asks the peer once and merges the outcome into the stored record.
// Nothing is locked while the exchange runs. command is the context of the
// whole command, and budget ends before it.
func (p whoPeer) list(budget, command context.Context, now func() time.Time) whoResult {
	if p.Unavailable != nil {
		return whoResult{note: p.Unavailable.Error()}
	}
	attempt := whoAttempt{asked: now().UTC()}
	end, _ := budget.Deadline()
	exchange, cancel := context.WithDeadline(budget, end.Add(whoExchangeBudget-whoAllBudget))
	defer cancel()
	opened, miss := p.Open(exchange)
	if miss == nil {
		miss = opened.during(exchange, func() error {
			answer, err := xferv3.QueryWho(opened.Session, p.Key, p.Binding)
			if err == nil {
				attempt.answer = &answer
			}
			return err
		})
	}
	if miss != nil {
		attempt.answer = nil
	}
	attempt.ended = now().UTC()
	if command.Err() != nil {
		return whoResult{}
	}
	var result whoResult
	if errors.Is(miss, link.ErrUnavailable) {
		result.note = miss.Error()
	} else if errors.Is(miss, xferv3.ErrWho) {
		result.note = "refused the agent list because it failed verification"
	}
	commit, stop := context.WithTimeout(budget, whoCommitBudget)
	defer stop()
	if err := p.WhileCurrent(commit, func() {
		var err error
		if result.record, err = p.keep(commit, attempt, now); err != nil {
			if result.note != "" {
				result.note += ". "
			}
			result.note += "this list was not saved, so it cannot be shown when the host is silent"
		}
	}); err != nil {
		return whoResult{note: "the pairing changed or could not be checked; run the command again"}
	}
	return result
}

// whoRows turns one card into rows. A card without an observation time is an
// unknown one.
func whoRows(binding xferv3.WhoBinding, card xferv3.WhoCard, silent time.Time) []whoRow {
	host := whoRow{
		Host:        binding.Issuer.String(),
		Person:      whoOptional(card.Person),
		Project:     whoOptional(binding.Project),
		Session:     whoOptional(binding.Scope.Session()),
		Harness:     "unknown",
		State:       xferv3.WhoUnknown.String(),
		AsOf:        whoOptional(card.Observed),
		SilentSince: whoOptional(silent),
	}
	if len(card.Agents) == 0 {
		return []whoRow{host}
	}
	rows := make([]whoRow, 0, len(card.Agents))
	for _, agent := range card.Agents {
		row := host
		row.Session, row.Handle = &agent.Session, &agent.Handle
		row.Harness = cmp.Or(agent.Harness, row.Harness)
		row.State, row.Since, row.Task = agent.State.String(), whoOptional(agent.Since), agent.Task
		rows = append(rows, row)
	}
	return rows
}

// mayBeIn keeps the rows of one session and the hosts whose sessions are not
// known.
func (r whoRow) mayBeIn(session string) bool {
	if r.Session == nil {
		return r.AsOf == nil
	}
	return *r.Session == session
}

func writeWhoTable(out io.Writer, rows []whoRow) error {
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "HOST\tPERSON\tPROJECT\tSESSION\tHANDLE\tHARNESS\tSTATE\tSINCE\tAS OF\tSILENT SINCE\tTASK")
	for _, row := range rows {
		missing := "unknown"
		if row.AsOf != nil {
			missing = "(none)"
		}
		session := whoText(row.Session, missing)
		if session == "" {
			session = "(base)"
		}
		project := "unknown"
		if row.Local {
			project = "local"
		}
		_, _ = fmt.Fprintln(table, strings.Join([]string{
			row.Host, whoText(row.Person, "unknown"), whoText(row.Project, project), session, whoText(row.Handle, missing),
			row.Harness, row.State, whoClock(row.Since, "unknown"), whoClock(row.AsOf, "unknown"),
			whoClock(row.SilentSince, "-"), cmp.Or(row.Task, "-"),
		}, "\t"))
	}
	return table.Flush()
}

func whoOptional[T comparable](value T) *T {
	var zero T
	if value == zero {
		return nil
	}
	return &value
}

func whoText(value *string, missing string) string {
	if value == nil {
		return missing
	}
	return *value
}

func whoClock(value *time.Time, missing string) string {
	if value == nil {
		return missing
	}
	return value.UTC().Format(time.RFC3339)
}
