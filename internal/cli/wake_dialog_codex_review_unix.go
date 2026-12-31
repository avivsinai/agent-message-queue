//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
)

// A Codex turn can be set to review its own permission requests
// (approvals_reviewer = "auto_review"). Its PermissionRequest hook runs all
// the same, the hook input does not name the reviewer, and the setting does
// not prove that no person is asked: Codex still gives some requests of such
// a turn to the person. So the setting only delays the report. The session
// file then tells the rest: a tool result that Codex can write only after
// the request was decided ends the wait, and with no such result the request
// is reported once the reviewer's own time is over. All of this decides who
// is told that a prompt waits; the wake's hold never reads it.

// codexSelfReviewLimit is how long a self-reviewed request stays unreported
// without proof that it was decided. Codex gives its reviewer 90 seconds for
// one request, all attempts together, unless auto_review.timeout_ms says
// otherwise; this is that time rounded up.
const codexSelfReviewLimit = 2 * time.Minute

const (
	// maxCodexTurnScan bounds the one backward read when an approval opens.
	// It ends at the turn's start, and a long turn can hold tens of megabytes.
	maxCodexTurnScan = 64 << 20
	// codexTurnScanTime bounds the time of a backward read: the marker is
	// written after it, and Codex stops the hook after 5 seconds.
	codexTurnScanTime = time.Second
	// maxCodexReviewScan bounds each later read from the approval's offset.
	maxCodexReviewScan = 4 << 20
	// maxCodexOpenCalls bounds the call ids a marker carries.
	maxCodexOpenCalls = 32
)

// codexApproval is one Codex permission request as its session file showed
// it when the hook ran. It carries no command text.
type codexApproval struct {
	// Transcript is the asking thread's session file; Offset is the end of
	// its last complete line when the request opened.
	Transcript string `json:"transcript,omitempty"`
	Offset     int64  `json:"offset,omitempty"`
	TurnID     string `json:"turn_id,omitempty"`
	OpenedAt   string `json:"opened_at"`
	// Reviewer is the approvals_reviewer of the turn; empty when the file
	// did not name one when the request opened.
	Reviewer string `json:"reviewer,omitempty"`
	// OpenCalls are the tool calls and running Code Mode cells one of which
	// asked. CallsKnown false means that they are not all known, or that the
	// request can outlive its call, so no result proves it decided.
	OpenCalls  []codexOpenCall `json:"open_calls,omitempty"`
	CallsKnown bool            `json:"calls_known,omitempty"`
}

// codexOpenCall is a tool call without a result, a Code Mode cell that
// still runs behind a result, or a wait call (Call) on such a cell (Cell).
type codexOpenCall struct {
	Call string `json:"call,omitempty"`
	Cell string `json:"cell,omitempty"`
}

type codexReviewState uint8

const (
	// codexPersonDecides is every marker without proof of a self-review
	// setting: the prompt waits for a person.
	codexPersonDecides codexReviewState = iota
	// codexReviewDecided: the session moved on after the request.
	codexReviewDecided
	// codexReviewRunning: no proof yet, inside codexSelfReviewLimit.
	codexReviewRunning
	// codexReviewStalled: no proof after codexSelfReviewLimit.
	codexReviewStalled
)

// quiet reports a request that is not shown as waiting for a person.
func (s codexReviewState) quiet() bool {
	return s == codexReviewDecided || s == codexReviewRunning
}

// codexSelfReview is the one rule for whether a Codex approval marker waits
// for a person. since is the opening time of the oldest request that did not
// move on, set only for codexReviewStalled.
func codexSelfReview(marker wakeDialogMarker, now time.Time) (state codexReviewState, since time.Time) {
	if !codexApprovalMarker(marker) {
		return codexPersonDecides, time.Time{}
	}
	state = codexReviewDecided
	for _, approval := range codexMarkerApprovals(marker) {
		self, decided := approval.evidence()
		if !self {
			return codexPersonDecides, time.Time{}
		}
		if decided {
			continue
		}
		opened, err := time.Parse(time.RFC3339, approval.OpenedAt)
		if err != nil || opened.After(now.Add(wakeDialogRecheck)) {
			// A future time (a clock set back) cannot be aged.
			return codexPersonDecides, time.Time{}
		}
		if now.Sub(opened) <= codexSelfReviewLimit {
			state = max(state, codexReviewRunning)
			continue
		}
		state = codexReviewStalled
		if since.IsZero() || opened.Before(since) {
			since = opened
		}
	}
	return state, since
}

// codexReviewStalledText tells the person why a self-reviewed request is
// reported after all.
func codexReviewStalledText(since, now time.Time) string {
	return fmt.Sprintf("Codex is set to review this request itself, but nothing moved for %d min; look at the terminal.",
		int(now.Sub(since).Minutes()))
}

// openCodexApproval reads the asking turn's facts for a new marker. It
// never fails: a fact it cannot read stays empty, and an approval without a
// reviewer waits for a person.
func openCodexApproval(in wakeDialogHookInput, openedAt string) codexApproval {
	approval := codexApproval{Transcript: in.TranscriptPath, TurnID: in.TurnID, OpenedAt: openedAt}
	file, size, err := openCodexTranscript(in.TranscriptPath)
	if err != nil {
		return approval
	}
	defer func() { _ = file.Close() }()
	turn, err := readCodexTurnBack(file, size, maxCodexTurnScan, in.TurnID)
	if err != nil {
		return approval
	}
	approval.Offset = turn.end
	approval.Reviewer = turn.reviewer
	if turn.started && len(turn.open) <= maxCodexOpenCalls && !codexNetworkRequest(in.ToolInput) {
		approval.OpenCalls, approval.CallsKnown = turn.open, true
	}
	return approval
}

// codexNetworkRequest reports a request for network access. It comes from a
// process that already runs, which can outlive the call that started it.
func codexNetworkRequest(input json.RawMessage) bool {
	var fields struct {
		Description string `json:"description"`
	}
	return json.Unmarshal(input, &fields) == nil && strings.HasPrefix(fields.Description, "network-access ")
}

// codexApprovalsWith is the approvals of a new marker, one for each thread:
// next, and every present one that is not proven decided. Codex runs
// subagents beside the main thread and one marker holds them all, so a
// request of one thread must not hide a prompt of another.
//
// An undecided request of next's own thread becomes part of next. It keeps its
// opening time, so later requests do not start its limit again. It can also
// come from a process that outlived its call, which next.OpenCalls does not
// name; then no result proves the two decided. The reviewer can change inside
// a turn, and a person's request stays one.
//
// Each Codex thread writes its own session file, runs one turn at a time and
// drops the requests of a turn that ends. So a request of the same file from
// another known turn waits for nobody and leaves the marker here: no hook
// closes it when a subagent's turn ends. Without both turn ids nothing
// proves that, and the request stays.
func codexApprovalsWith(present []wakeDialogEntry, next codexApproval) []codexApproval {
	var out []codexApproval
	for _, entry := range present {
		var marker wakeDialogMarker
		if entry.readErr != nil || json.Unmarshal(entry.raw, &marker) != nil || !codexApprovalMarker(marker) {
			continue
		}
		if _, gone := wakeDialogHostGone(entry.raw); gone {
			continue
		}
		for _, old := range codexMarkerApprovals(marker) {
			sameThread := old.Transcript == next.Transcript
			turnsKnown := old.TurnID != "" && next.TurnID != ""
			sameTurn := turnsKnown && old.TurnID == next.TurnID
			if sameThread && old.Transcript != "" && turnsKnown && !sameTurn {
				continue
			}
			if _, decided := old.evidence(); decided {
				continue
			}
			if !sameThread {
				out = append(out, old)
				continue
			}
			next.OpenedAt = min(old.OpenedAt, next.OpenedAt)
			next.CallsKnown = next.CallsKnown && old.CallsKnown && sameTurn
			if old.Reviewer != "" && !codexSelfReviewer(old.Reviewer) {
				next.Reviewer = old.Reviewer
			}
		}
	}
	return append(out, next)
}

// codexMarkerApprovals is the approvals of a Codex approval marker. One
// without the field, which an amq before it wrote, is one request with no
// known session file or reviewer, so a person decides it.
func codexMarkerApprovals(marker wakeDialogMarker) []codexApproval {
	if len(marker.Approvals) == 0 {
		return []codexApproval{{TurnID: marker.TurnID, OpenedAt: marker.OpenedAt}}
	}
	return marker.Approvals
}

func codexApprovalMarker(marker wakeDialogMarker) bool {
	return marker.Harness == harness.Codex && marker.Event == "PermissionRequest"
}

// evidence reads what the session file says now: self reports a turn set to
// review its own requests, decided a request that Codex has decided. A file
// that cannot be read reports neither.
func (a codexApproval) evidence() (self, decided bool) {
	if a.Reviewer != "" && !codexSelfReviewer(a.Reviewer) {
		return false, false
	}
	file, size, err := openCodexTranscript(a.Transcript)
	if err != nil || size < a.Offset {
		return false, false
	}
	defer func() { _ = file.Close() }()
	end := min(size, a.Offset+maxCodexReviewScan)
	if a.Reviewer == "" {
		// The turn's record can reach the file after the hook ran.
		turn, err := readCodexTurnBack(file, end, 2*maxCodexReviewScan, a.TurnID)
		return err == nil && codexSelfReviewer(turn.reviewer), false
	}
	if !a.CallsKnown {
		return true, false
	}
	data := make([]byte, end-a.Offset)
	n, err := file.ReadAt(data, a.Offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, false
	}
	return true, codexCallsEnded(a.OpenCalls, data[:n])
}

func codexSelfReviewer(name string) bool {
	return name == "auto_review" || name == "guardian_subagent"
}

// codexCallsEnded reports whether data, the session file after an approval
// opened, holds the final result of every call that can have asked. The hook
// input names no call, so one result among several proves nothing. Codex
// writes the calls of a response before any of their results, so a call seen
// before the first result can have asked too, and a later one cannot.
func codexCallsEnded(calls []codexOpenCall, data []byte) bool {
	open := slices.Clone(calls)
	waits := map[string]string{}
	for _, call := range open {
		waits[call.Call] = call.Cell
	}
	ended := false
	for {
		line, rest, complete := bytes.Cut(data, []byte{'\n'})
		if !complete {
			return false
		}
		data = rest
		record := parseCodexRollout(line)
		if record.call != "" {
			waits[record.call] = record.waitCell
			if !ended {
				open = append(open, codexOpenCall{Call: record.call, Cell: record.waitCell})
			}
		}
		if record.result == "" {
			continue
		}
		before := len(open)
		open = slices.DeleteFunc(open, func(call codexOpenCall) bool {
			return call.Call == record.result || record.cellEnded && call.Cell != "" && call.Cell == waits[record.result]
		})
		if len(open) == before {
			continue
		}
		ended = true
		if record.runningCell != "" {
			open = append(open, codexOpenCall{Cell: record.runningCell})
		}
		if len(open) == 0 {
			return true
		}
	}
}

// codexTurn is what a session file up to end says about one turn.
type codexTurn struct {
	// end is the end of the last complete line read.
	end int64
	// started reports that the read reached the start of the turn, so open
	// names every call and running cell without a final result.
	started  bool
	reviewer string
	open     []codexOpenCall
}

// readCodexTurnBack reads file backward from end to the start of turnID, at
// most limit bytes and codexTurnScanTime. The newest record of the turn
// names its reviewer.
func readCodexTurnBack(file io.ReaderAt, end, limit int64, turnID string) (codexTurn, error) {
	turn := codexTurn{}
	if turnID == "" {
		return turn, errors.New("the hook input names no turn")
	}
	results := map[string]codexRolloutRecord{}
	endedCells := map[string]bool{}
	visit := func(line []byte) bool {
		record := parseCodexRollout(line)
		switch {
		case record.contextTurn == turnID && turn.reviewer == "":
			turn.reviewer = record.reviewer
		case record.startTurn == turnID:
			turn.started = true
		case record.result != "":
			results[record.result] = record
		case record.call != "":
			result, done := results[record.call]
			if result.cellEnded && record.waitCell != "" {
				endedCells[record.waitCell] = true
			}
			open := codexOpenCall{Call: record.call, Cell: record.waitCell}
			if done {
				open = codexOpenCall{Cell: result.runningCell}
			}
			if open != (codexOpenCall{}) && !endedCells[open.Cell] && !slices.Contains(turn.open, open) {
				turn.open = append(turn.open, open)
			}
		}
		return !turn.started
	}
	const block = 1 << 20
	floor := max(end-limit, 0)
	var partial []byte
	begun := time.Now()
	for pos := end; pos > floor && time.Since(begun) < codexTurnScanTime; {
		n := min(block, pos-floor)
		data := make([]byte, int(n)+len(partial))
		if read, err := file.ReadAt(data[:n], pos-n); int64(read) != n {
			return codexTurn{}, fmt.Errorf("read Codex session file: %w", err)
		}
		copy(data[n:], partial)
		pos -= n
		for {
			i := bytes.LastIndexByte(data, '\n')
			if i < 0 {
				break
			}
			if turn.end == 0 {
				turn.end = pos + int64(i) + 1
			} else if !visit(data[i+1:]) {
				return turn, nil
			}
			data = data[:i]
		}
		partial = data
		if pos == 0 && turn.end != 0 {
			visit(partial)
		}
	}
	return turn, nil
}

// codexRolloutRecord is the part of one session file line this reader uses;
// a line of any other kind reads as the zero value.
type codexRolloutRecord struct {
	contextTurn, reviewer string
	startTurn             string
	// call is the id of a tool call; waitCell the Code Mode cell that a wait
	// call names.
	call, waitCell string
	// result is the call id of a tool result. runningCell names the Code
	// Mode cell that still runs behind it; cellEnded reports one that ended.
	result, runningCell string
	cellEnded           bool
}

func parseCodexRollout(line []byte) codexRolloutRecord {
	var out codexRolloutRecord
	if !bytes.Contains(line, []byte(`"call_id"`)) && !bytes.Contains(line, []byte(`"turn_context"`)) &&
		!bytes.Contains(line, []byte(`"task_started"`)) && !bytes.Contains(line, []byte(`"turn_started"`)) {
		return out
	}
	var record struct {
		Type    string `json:"type"`
		Payload struct {
			Type      string          `json:"type"`
			TurnID    string          `json:"turn_id"`
			Reviewer  string          `json:"approvals_reviewer"`
			CallID    string          `json:"call_id"`
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			Output    json.RawMessage `json:"output"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &record) != nil {
		return out
	}
	payload := record.Payload
	switch record.Type {
	case "turn_context":
		out.contextTurn, out.reviewer = payload.TurnID, payload.Reviewer
	case "event_msg":
		if payload.Type == "task_started" || payload.Type == "turn_started" {
			out.startTurn = payload.TurnID
		}
	case "response_item":
		switch payload.Type {
		case "function_call", "custom_tool_call", "local_shell_call":
			out.call = payload.CallID
			var text string
			var arguments struct {
				CellID string `json:"cell_id"`
			}
			if payload.Name == "wait" && json.Unmarshal(payload.Arguments, &text) == nil && json.Unmarshal([]byte(text), &arguments) == nil {
				out.waitCell = arguments.CellID
			}
		case "function_call_output", "custom_tool_call_output":
			out.result = payload.CallID
			// Code Mode writes the state of its cell as the first line.
			status, _, _ := strings.Cut(codexOutputText(payload.Output), "\n")
			if cell, ok := strings.CutPrefix(status, "Script running with cell ID "); ok {
				out.runningCell = strings.TrimSpace(cell)
			}
			out.cellEnded = slices.Contains([]string{"Script completed", "Script failed", "Script terminated"}, strings.TrimSpace(status))
		}
	}
	return out
}

// codexOutputText is the first text of a tool result: a string, or a list
// of content items.
func codexOutputText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var items []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &items) == nil && len(items) > 0 {
		return items[0].Text
	}
	return ""
}

func openCodexTranscript(path string) (*os.File, int64, error) {
	if !filepath.IsAbs(path) {
		return nil, 0, fmt.Errorf("session file path %q is not absolute", path)
	}
	file, err := openWakeMetadataFile(path)
	if err != nil {
		return nil, 0, fmt.Errorf("open Codex session file: %w", err)
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("not a regular file")
	}
	if err != nil {
		_ = file.Close()
		return nil, 0, fmt.Errorf("stat Codex session file: %w", err)
	}
	return file, info.Size(), nil
}
