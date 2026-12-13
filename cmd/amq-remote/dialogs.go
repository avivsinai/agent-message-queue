package main

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/remote/machineagent"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

const (
	maxOpenDialogRows     = 64
	maxOpenBindingsScan   = 256
	maxOpenRequestsPerDir = 256
)

type openDialogRow struct {
	ID          string    `json:"id"`
	PromptID    string    `json:"prompt_id,omitempty"`
	Binding     string    `json:"binding"`
	Root        string    `json:"root"`
	Handle      string    `json:"handle"`
	Harness     string    `json:"harness,omitempty"`
	Tool        string    `json:"tool,omitempty"`
	ChannelName string    `json:"channel_name"`
	AnswerHint  string    `json:"answer_hint"`
	OpenedAt    time.Time `json:"opened_at"`
}

type openDialogReport struct {
	Schema    string          `json:"schema"`
	Machine   string          `json:"machine"`
	Truncated bool            `json:"truncated,omitempty"`
	Dialogs   []openDialogRow `json:"dialogs"`
}

type dialogTool struct {
	Tool    string  `json:"tool"`
	Dialogs int     `json:"dialogs"`
	Held    float64 `json:"held_seconds"`
}

type dialogSession struct {
	Binding string         `json:"binding"`
	Dialogs int            `json:"dialogs"`
	Held    float64        `json:"held_seconds"`
	Median  float64        `json:"held_median_seconds"`
	Max     float64        `json:"held_max_seconds"`
	By      map[string]int `json:"by"`
	Tools   []dialogTool   `json:"tools"`
}

type dialogReport struct {
	Schema   string          `json:"schema"`
	Since    time.Time       `json:"since"`
	Sessions []dialogSession `json:"sessions"`
}

func dialogs(args []string, stdout io.Writer, probe *jsonProbe) (any, int, error) {
	fs := flag.NewFlagSet("dialogs", flag.ContinueOnError)
	c := &common{}
	addJSONFlag(fs, c, probe)
	days := fs.Int("days", 14, "number of days of dialog history")
	openOnly := fs.Bool("open", false, "list currently open, posted remote dialogs ready for an owner answer (read-only)")
	if err := fs.Parse(args); err != nil {
		return nil, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "%v", err)
	}
	daysSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "days" {
			daysSet = true
		}
	})
	if fs.NArg() != 0 || (*openOnly && daysSet) || (!*openOnly && *days < 1) {
		return nil, protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "dialogs takes no positional arguments; use either --open or --days >= 1")
	}
	now := time.Now().UTC()
	if *openOnly {
		report, err := openRemoteDialogs(now)
		if err != nil {
			return nil, protocol.ExitActionRequired, err
		}
		if c.json {
			return report, 0, nil
		}
		return nil, 0, report.writeText(stdout)
	}
	var since time.Time
	// A very large window includes every timestamp the JSON report can represent.
	if int64(*days) <= (now.Unix()-since.Unix())/(24*60*60) {
		since = now.AddDate(0, 0, -*days)
	}
	history, err := dialog.History(since)
	if err != nil {
		return nil, protocol.ExitActionRequired, err
	}
	report := dialogReport{Schema: "amq/remote-dialogs/v1", Since: since, Sessions: summarizeDialogs(history.Entries)}
	if c.json {
		return report, 0, nil
	}
	return nil, 0, report.writeText(stdout, *days)
}

// openRemoteDialogs returns a bounded, strictly read-only projection of open,
// unanswered, posted, remotely answerable mailbox dialogs. It never prunes
// bindings, rewrites daemon metadata, creates dialog directories, or exposes
// prompt text.
func openRemoteDialogs(now time.Time) (openDialogReport, error) {
	machine := machineOf(now)
	report := openDialogReport{
		Schema:  "amq/remote-open-dialogs/v1",
		Machine: machine.State,
		Dialogs: []openDialogRow{},
	}
	if !machine.serves() {
		return report, nil
	}
	all, err := binding.List()
	if err != nil {
		if errors.Is(err, binding.ErrNone) || errors.Is(err, os.ErrNotExist) {
			return report, nil
		}
		return openDialogReport{}, err
	}
	slices.SortFunc(all, func(a, b binding.Binding) int {
		return cmp.Compare(a.Name, b.Name)
	})
	if len(all) > maxOpenBindingsScan {
		report.Truncated = true
		all = all[:maxOpenBindingsScan]
	}
	codexes := newCodexView()
	rows := make([]openDialogRow, 0, min(len(all), maxOpenDialogRows))
	for _, b := range all {
		if !b.Mailbox() || b.Handle == "" || b.Root == "" {
			continue
		}
		var state binding.State
		if b.AppServer.Thread != "" {
			state, _ = codexes.Liveness(b)
		} else {
			state, _ = b.Liveness()
		}
		if state != binding.Live {
			continue
		}
		ch, ok := machineagent.MachineChannelOf(b)
		if !ok || ch.State != "active" || strings.TrimSpace(ch.Name) == "" {
			continue
		}
		dir, err := dialog.DirRead(b.Name)
		if err != nil {
			continue
		}
		answerable := func(r dialog.Request) bool { return dialog.AnswerHint(r) != "" }
		remaining := maxOpenDialogRows - len(rows)
		if remaining <= 0 {
			// Probe at most 1 open posted answerable dialog to record overflow accurately.
			extra, dirTrunc, _ := dialog.OpenRequestsBounded(dir, func(id string) bool {
				return machineagent.DialogPosted(b.Name, id)
			}, answerable, 1, maxOpenRequestsPerDir)
			if dirTrunc || len(extra) > 0 {
				report.Truncated = true
				break
			}
			continue
		}
		reqs, dirTrunc, err := dialog.OpenRequestsBounded(dir, func(id string) bool {
			return machineagent.DialogPosted(b.Name, id)
		}, answerable, remaining, maxOpenRequestsPerDir)
		if err != nil {
			continue
		}
		if dirTrunc {
			report.Truncated = true
		}
		root := canonicalDialogRoot(b.Root)
		for _, r := range reqs {
			rows = append(rows, openDialogRow{
				ID:          r.ID,
				PromptID:    r.PromptID,
				Binding:     b.Name,
				Root:        root,
				Handle:      b.Handle,
				Harness:     b.Harness,
				Tool:        r.Tool,
				ChannelName: ch.Name,
				AnswerHint:  dialog.AnswerHint(r),
				OpenedAt:    r.OpenedAt.UTC(),
			})
		}
	}
	report.Dialogs = rows
	return report, nil
}

func canonicalDialogRoot(root string) string {
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		return resolved
	}
	return filepath.Clean(root)
}

func (r openDialogReport) writeText(w io.Writer) error {
	if len(r.Dialogs) == 0 {
		say(w, "No open posted remote dialogs (machine: %s).", r.Machine)
		return nil
	}
	table := tabwriter.NewWriter(w, 0, 1, 2, ' ', 0)
	say(table, "dialog\tbinding\thandle\tchannel\tanswer")
	for _, d := range r.Dialogs {
		say(table, "%s\t%s\t%s\t%s\t%s", d.ID, d.Binding, d.Handle, d.ChannelName, d.AnswerHint)
	}
	return table.Flush()
}

func summarizeDialogs(entries []dialog.HistoryEntry) []dialogSession {
	groups := map[string][]dialog.HistoryEntry{}
	for _, entry := range entries {
		groups[entry.Binding] = append(groups[entry.Binding], entry)
	}
	rows := make([]dialogSession, 0, len(groups))
	for name, group := range groups {
		row := dialogSession{Binding: name, Dialogs: len(group), By: map[string]int{}}
		var waits []float64
		tools := map[string]dialogTool{}
		for _, e := range group {
			if e.OpenedAt.IsZero() {
				continue
			}
			seconds := max(0, e.At.Sub(e.OpenedAt).Seconds())
			waits = append(waits, seconds)
			row.Held += seconds
			row.By[e.By]++
			tool := tools[e.Tool]
			tool.Tool = e.Tool
			tool.Dialogs++
			tool.Held += seconds
			tools[e.Tool] = tool
		}
		if n := len(waits); n > 0 {
			slices.Sort(waits)
			row.Median = (waits[(n-1)/2] + waits[n/2]) / 2
			row.Max = waits[n-1]
		}
		row.Tools = make([]dialogTool, 0, len(tools))
		for _, tool := range tools {
			row.Tools = append(row.Tools, tool)
		}
		slices.SortFunc(row.Tools, func(a, b dialogTool) int {
			return cmp.Or(cmp.Compare(b.Held, a.Held), cmp.Compare(a.Tool, b.Tool))
		})
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b dialogSession) int {
		return cmp.Or(cmp.Compare(b.Held, a.Held), cmp.Compare(a.Binding, b.Binding))
	})
	return rows
}

func (r dialogReport) writeText(w io.Writer, days int) error {
	var dialogs int
	var seconds float64
	for _, s := range r.Sessions {
		dialogs += s.Dialogs
		seconds += s.Held
	}
	say(w, "Approval dialogs, last %d days · %d dialogs · held %s", days, dialogs, heldTime(seconds))
	if dialogs == 0 {
		say(w, "No dialogs in this period.")
		return nil
	}
	table := tabwriter.NewWriter(w, 0, 1, 2, ' ', 0)
	say(table, "session\tdialogs\theld (total / median / max)\tanswered in\ttop tools by time held")
	for _, s := range r.Sessions {
		var answers, tools []string
		for _, by := range slices.Sorted(maps.Keys(s.By)) {
			label := by
			if by == dialog.ByTimeout {
				label = "expired"
			}
			answers = append(answers, fmt.Sprintf("%s %d", label, s.By[by]))
		}
		for _, tool := range s.Tools[:min(3, len(s.Tools))] {
			tools = append(tools, cmp.Or(tool.Tool, "(question)")+" "+heldTime(tool.Held))
		}
		say(table, "%s\t%d\t%s / %s / %s\t%s\t%s", s.Binding, s.Dialogs, heldTime(s.Held), heldTime(s.Median),
			heldTime(s.Max), strings.Join(answers, " · "), strings.Join(tools, " · "))
	}
	return table.Flush()
}

func heldTime(seconds float64) string {
	if seconds == 0 {
		return "0m"
	}
	if seconds < 60 {
		return "<1m"
	}
	minutes := int64(seconds/60 + 0.5)
	if minutes < 60 {
		return fmt.Sprintf("%dm", minutes)
	}
	return fmt.Sprintf("%dh%02dm", minutes/60, minutes%60)
}
