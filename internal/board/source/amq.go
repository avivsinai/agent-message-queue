// Package source holds the board's in-tree sources. Each one only runs
// read-only commands through board.Runner (argv, never a shell) and maps the
// captured output with a pure function.
package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// ThreadOpenSchema is the obligation format this reader accepts.
const ThreadOpenSchema = "amq/thread-open/v1"

var errDoctorReported = errors.New("doctor reported an error")

// AMQ reads the project's queue through the amq CLI only. It never opens a
// file under an AMQ root.
type AMQ struct {
	// MaxAge is passed to `amq thread open --max-age` when set.
	MaxAge string
	// SessionEnv authenticates launch commands for the named child session.
	// A nil resolver uses the read environment unchanged.
	SessionEnv func(context.Context, board.Env, string) (board.Env, error)
}

func (AMQ) Name() string { return "amq" }

func (AMQ) Discover(env board.Env) (bool, board.Result) {
	if _, err := env.LookPath("amq"); err != nil {
		return false, board.Result{Detail: "amq not on PATH"}
	}
	return true, board.Result{}
}

// AMQCapture is the raw output of every AMQ command one read runs.
type AMQCapture struct {
	Env                      []byte
	EnvErr                   error
	SessionList              []byte
	SessionErr               error
	Who                      []byte
	WhoErr                   error
	DoctorBatchErr           error
	DoctorObservedAt         time.Time
	Doctor                   map[string][]byte // session name -> doctor --ops --json
	DoctorErr                map[string]error
	ClosePreview             map[string][]byte // session name -> launch close --dry-run --json
	CloseErr                 map[string]error
	ThreadOpen               []byte
	ThreadErr                error
	InstructionList          []byte
	InstructionErr           error
	InstructionHistoryUnread bool
	UnrecordedList           []byte
	UnrecordedErr            error
	ObservedAt               time.Time
}

// Each reader owns its capture fields. Only timings, preview maps and
// failure reporting are shared between readers.
type amqRead struct {
	AMQCapture
	pending sync.WaitGroup
	mu      sync.Mutex
	timings []string
	failure any
}

// Return a worker panic to the source boundary in board.Acquire after
// every reader finishes. A failed source cannot stop the watch.
func (r *amqRead) start(read func()) {
	r.pending.Go(func() {
		defer func() {
			if p := recover(); p != nil {
				r.mu.Lock()
				r.failure = p
				r.mu.Unlock()
			}
		}()
		read()
	})
}

func (r *amqRead) run(ctx context.Context, env board.Env, argv []string) ([]byte, error) {
	start := time.Now()
	data, err := env.Run.Run(ctx, env.Dir, argv)
	elapsed := time.Since(start)
	// Log only fixed operation names. Arguments can name paths and seats.
	name := argv[1]
	if name == "instruction" && !slices.Contains(argv, "--state") {
		name = "unrecorded"
	}
	r.mu.Lock()
	r.timings = append(r.timings, fmt.Sprintf("%s=%s", name, elapsed.Round(time.Millisecond)))
	r.mu.Unlock()
	return data, err
}

func (a AMQ) Read(ctx context.Context, env board.Env) board.Result {
	var c amqRead
	c.Env, c.EnvErr = c.run(ctx, env, []string{"amq", "env", "--json"})
	c.SessionList, c.SessionErr = c.run(ctx, env, []string{"amq", "session", "list", "--json"})
	if c.SessionErr == nil {
		// Independent reads share the deadline, not each other's failures.
		c.start(func() {
			argv := []string{"amq", "thread", "open", "--all-sessions", "--include-base", "--json"}
			if a.MaxAge != "" {
				argv = append(argv, "--max-age", a.MaxAge)
			}
			c.ThreadOpen, c.ThreadErr = c.run(ctx, env, argv)
		})
		c.start(func() { c.Who, c.WhoErr = c.run(ctx, env, []string{"amq", "who", "--json"}) })
		if sessions, _, err := parseSessionList(c.SessionList); err == nil {
			c.start(func() {
				readDoctorFacts(ctx, env, sessions, &c)
				c.DoctorObservedAt = env.Now()
			})
			a.startClosePreviews(ctx, env, sessions, &c)
		}
		if env.HasInstructionLifecycle {
			c.start(func() {
				c.InstructionList, c.InstructionErr = c.run(ctx, env, instructionListArgv(c.Env))
				if tooLarge := instructionHistoryTooLarge(c.InstructionErr); tooLarge || instructionDeviationsFlagUnsupported(c.InstructionErr) {
					c.InstructionList, c.InstructionErr = c.run(ctx, env, instructionListOpenRootArgv(instructionBaseRoot(c.Env)))
					c.InstructionHistoryUnread = tooLarge
				}
			})
		} else {
			c.InstructionList = []byte("[]")
		}
		if env.HasUnrecordedCapture {
			c.start(func() { c.UnrecordedList, c.UnrecordedErr = c.run(ctx, env, unrecordedInstructionListArgv(c.Env)) })
		} else {
			// No base-root candidate means a known zero without a slow read.
			c.UnrecordedList = []byte("[]")
		}
		c.pending.Wait()
		if c.failure != nil {
			panic(c.failure)
		}
	}
	c.ObservedAt = env.Now()
	result := BuildAMQ(c.AMQCapture)
	if result.Status == board.StatusDegraded || c.InstructionErr != nil || c.UnrecordedErr != nil {
		log.Printf("amq-board: AMQ read timings: %s", strings.Join(c.timings, " "))
	}
	return result
}

// Close previews are independent session reads. Bound their fan-out so one
// slow session cannot serialize every later session into the source deadline.
const maxConcurrentClosePreviews = 4

func (a AMQ) startClosePreviews(ctx context.Context, env board.Env, sessions []sessionRow, c *amqRead) {
	c.ClosePreview = make(map[string][]byte)
	c.CloseErr = make(map[string]error)
	sem := make(chan struct{}, maxConcurrentClosePreviews)
	for _, s := range sessions {
		if s.Name == "" {
			continue
		}
		c.start(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			previewCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			var data []byte
			var err error
			previewEnv := env
			if a.SessionEnv != nil {
				previewEnv, err = a.SessionEnv(previewCtx, env, s.Name)
			}
			if err == nil {
				data, err = c.run(previewCtx, previewEnv, []string{"amq", "launch", "close", "--session", s.Name, "--dry-run", "--json"})
			}
			c.mu.Lock()
			c.ClosePreview[s.Name], c.CloseErr[s.Name] = data, err
			c.mu.Unlock()
		})
	}
}

func readDoctorFacts(ctx context.Context, env board.Env, sessions []sessionRow, c *amqRead) {
	if len(sessions) == 0 {
		return
	}
	c.Doctor = make(map[string][]byte, len(sessions))
	c.DoctorErr = make(map[string]error)
	data, err := c.run(ctx, env, []string{"amq", "doctor", "--facts", "--all-sessions", "--json"})
	if exitcode.GetExitCode(err) == exitcode.ExitUsage && strings.HasSuffix(err.Error(), "flag provided but not defined: -facts") {
		for _, s := range sessions {
			c.Doctor[s.Name], c.DoctorErr[s.Name] = c.run(ctx, env, []string{"amq", "doctor", "--ops", "--json", "--root", s.Path})
		}
		return
	}
	var rows map[string]json.RawMessage
	if err == nil {
		err = json.Unmarshal(data, &rows)
	}
	if err != nil {
		c.DoctorBatchErr = err
		return
	}
	for _, s := range sessions {
		if rows[s.Path] == nil {
			c.DoctorErr[s.Name] = errors.New("queue missing from doctor facts")
		} else {
			c.Doctor[s.Name] = rows[s.Path]
		}
	}
}

// amqFeeds are the columns AMQ obligations can fill.
var amqFeeds = []board.Column{board.ColumnWaiting, board.ColumnRequests, board.ColumnInFlight}

// BuildAMQ maps one AMQ capture into a result. It is pure.
func BuildAMQ(c AMQCapture) (res board.Result) {
	res = board.Result{Status: board.StatusOK, ObservedAt: c.ObservedAt, Feeds: amqFeeds, AMQ: &board.AMQContext{Sessions: []board.SessionInfo{}}}
	var problems []string
	fail := func(format string, args ...any) {
		res.Status = board.StatusDegraded
		problems = append(problems, fmt.Sprintf(format, args...))
	}
	// A mailbox doctor could not count keeps an unknown count on its roster
	// row and is a coverage gap; only a failed or unreadable command
	// degrades the source.
	var uncounted []string
	var droppedSessionFiles []string
	invalidMailboxes := 0
	defer func() {
		res.Detail = strings.Join(problems, "; ")
		if n := len(uncounted); n > 0 {
			noun := "mailbox"
			if n > 1 {
				noun = "mailboxes"
			}
			note := fmt.Sprintf("%d %s not counted: %s", n, noun, strings.Join(uncounted, ", "))
			res.Coverage.Skipped += n
			if res.Coverage.Detail != "" {
				note = res.Coverage.Detail + "; " + note
			}
			res.Coverage.Detail = note
		}
		recordInvalidMailboxGap(&res.Coverage, invalidMailboxes)
		if n := len(droppedSessionFiles); n > 0 {
			note := fmt.Sprintf("%d session_file dropped (exceeds %d bytes): %s", n, maxSessionFileBytes, strings.Join(droppedSessionFiles, ", "))
			res.Coverage.Skipped += n
			if res.Coverage.Detail != "" {
				note = res.Coverage.Detail + "; " + note
			}
			res.Coverage.Detail = note
		}
	}()

	// Project and peers only enrich the rest; without them the read goes on,
	// degraded, because cross-project answer actions need the peer set.
	var env struct {
		BaseRoot string            `json:"base_root"`
		Project  string            `json:"project"`
		Peers    map[string]string `json:"peers"`
	}
	if c.EnvErr != nil {
		fail("%s", board.PublicCommandDetail("env failed", c.EnvErr))
	} else if err := json.Unmarshal(c.Env, &env); err != nil {
		fail("env output unreadable")
	} else {
		res.AMQ.BaseRoot = env.BaseRoot
		res.AMQ.Project = env.Project
		for p := range env.Peers {
			res.AMQ.Peers = append(res.AMQ.Peers, p)
			if info, err := os.Stat(env.Peers[p]); err != nil || !info.IsDir() {
				res.AMQ.PeerRootsGone = append(res.AMQ.PeerRootsGone, p)
			}
		}
		sort.Strings(res.AMQ.Peers)
		sort.Strings(res.AMQ.PeerRootsGone)
	}

	if c.SessionErr != nil {
		fail("%s", board.PublicCommandDetail("session list failed", c.SessionErr))
		res.ReadFailed = true
		return res
	}
	sessions, skipped, err := parseSessionList(c.SessionList)
	if err != nil {
		fail("session list unreadable")
		res.ReadFailed = true
		return res
	}
	res.AMQ.SkippedSessions = skipped
	for i := range sessions {
		s := &sessions[i]
		var invalid int
		s.agents, invalid = validMailboxNames(s.agents)
		invalidMailboxes += invalid
		info := s.SessionInfo
		if s.Name != "" {
			info.Agents = s.agents
			state, stateErr := parseLaunchCloseState(s.Name, c.ClosePreview[s.Name])
			if stateErr != nil || c.CloseErr[s.Name] != nil && state.Outcome != "action_required" || state.Outcome == "error" {
				state.Outcome, state.Generation, state.Reason = "unknown", "", "close_preview_unavailable"
				state.ClosedAt = nil
			}
			info.Close = &state
		}
		res.AMQ.Sessions = append(res.AMQ.Sessions, info)
		res.AMQ.Conversations = append(res.AMQ.Conversations, s.conversations...)
		droppedSessionFiles = append(droppedSessionFiles, s.droppedSessionFiles...)
	}

	who := map[[2]string]whoAgent{}
	if c.WhoErr != nil {
		fail("%s", board.PublicCommandDetail("who failed", c.WhoErr))
	} else if w, err := parseWho(c.Who); err != nil {
		fail("who output unreadable")
	} else {
		who = w
	}
	observed := c.DoctorObservedAt
	if observed.IsZero() {
		observed = c.ObservedAt
	}
	for i, s := range sessions {
		counted := map[string]board.RosterEntry{}
		display := board.SessionLabel(s.Name)
		if c.DoctorBatchErr != nil {
			if i == 0 {
				n := len(sessions)
				base := sessions[n-1].Name == ""
				if base {
					n--
				}
				fail("%s", board.PublicCommandDetail(board.AMQStateFailure(n, base), c.DoctorBatchErr))
			}
		} else if err := c.DoctorErr[s.Name]; err != nil {
			fail("%s", board.PublicCommandDetail("doctor failed for session "+display, err))
		} else if entries, gate, err := parseDoctorOps(s.Name, c.Doctor[s.Name], observed); err != nil {
			if errors.Is(err, errDoctorReported) {
				fail("doctor reported an error for session %s", display)
			} else {
				fail("doctor output unreadable for session %s", display)
			}
		} else {
			for _, e := range entries {
				if fsq.ValidateHandle(e.Handle) != nil {
					continue
				}
				if e.CountError != "" {
					uncounted = append(uncounted, display+"/"+e.Handle)
				}
				// doctor --ops carries no presence note; who does.
				w := who[[2]string{s.Name, e.Handle}]
				e.Note, e.NoteAt = w.Note, w.NoteAt
				if e.Harness == "" && w.Identity != nil {
					e.Harness = w.Identity.Harness
				}
				mergeLaunchIdentity(&e, w.Identity, c.ObservedAt)
				counted[e.Handle] = e
			}
			if gate != nil && gate.OpenCount > 0 {
				res.AMQ.Gates = append(res.AMQ.Gates, *gate)
			}
		}
		for _, h := range s.agents {
			if e, ok := counted[h]; ok {
				res.Roster = append(res.Roster, e)
				continue
			}
			// doctor --ops reports configured agents only. For any other
			// mailbox, liveness comes from who (its presence and verified
			// notifier facts); unread and DLQ stay unknown.
			w := who[[2]string{s.Name, h}]
			e := board.RosterEntry{
				Session:        s.Name,
				Handle:         h,
				Human:          h == reservedHuman,
				ValidHandle:    fsq.ValidateHandle(h) == nil,
				PresenceSource: w.PresenceSource,
				NotifierStatus: w.NotifierStatus,
				NotifierMode:   w.NotifierMode,
				NotifierReason: w.NotifierReason,
				Note:           w.Note,
				NoteAt:         w.NoteAt,
				PresenceStatus: "unknown",
			}
			if w.Identity != nil {
				e.Harness = w.Identity.Harness
				e.StartedAt = startedAt(w.Identity, c.ObservedAt)
				applyIdentityFacts(&e, w.Identity)
			}
			if w.Active {
				e.PresenceStatus = "active"
			}
			res.Roster = append(res.Roster, e)
		}
	}

	if c.ThreadErr != nil {
		fail("%s", board.PublicCommandDetail("thread open failed", c.ThreadErr))
		res.ReadFailed = true
	} else if parsed, err := parseThreadOpen(c.ThreadOpen); err != nil {
		fail("thread open output not accepted")
		res.ReadFailed = true
	} else {
		res.Items, res.Coverage, res.Version = parsed.Items, parsed.Coverage, parsed.Version
		res.Follows, res.FollowsRead, res.FollowReadErrors = parsed.Follows, parsed.FollowRead, parsed.FollowReadErrors
	}
	if c.InstructionErr != nil {
		log.Printf("amq-board: %s", board.PublicCommandDetail("instruction list failed", c.InstructionErr))
	}
	if c.InstructionErr == nil && c.InstructionList != nil {
		res.Instructions, res.InstructionsTruncated, err = readInstructionList(c.InstructionList)
		res.InstructionHistoryUnread = c.InstructionHistoryUnread
		res.InstructionsRead = err == nil
	}
	if c.UnrecordedErr != nil {
		log.Printf("amq-board: %s", board.PublicCommandDetail("unrecorded instruction read failed", c.UnrecordedErr))
	}
	if c.UnrecordedErr == nil && c.UnrecordedList != nil {
		rows, err := readUnrecordedInstructionTimes(c.UnrecordedList, c.ObservedAt)
		if err != nil {
			log.Printf("amq-board: %s", board.PublicCommandDetail("unrecorded instruction read failed", err))
		} else {
			res.Unrecorded, res.UnrecordedRead = rows, true
		}
	}
	return res
}

func instructionBaseRoot(envData []byte) string {
	var env struct {
		BaseRoot string `json:"base_root"`
	}
	if json.Unmarshal(envData, &env) == nil {
		return env.BaseRoot
	}
	return ""
}

func instructionListArgv(envData []byte) []string {
	return instructionListRootArgv(instructionBaseRoot(envData))
}

func instructionListOpenRootArgv(baseRoot string) []string {
	argv := []string{"amq", "instruction", "list"}
	if baseRoot != "" {
		argv = append(argv, "--root", baseRoot, "--ignore-session-pin")
	}
	return append(argv, "--me", reservedHuman, "--state", "open", "--json")
}

func instructionListRootArgv(baseRoot string) []string {
	argv := instructionListOpenRootArgv(baseRoot)
	return slices.Insert(argv, len(argv)-1, "--include-deviations")
}

func instructionDeviationsFlagUnsupported(err error) bool {
	return exitcode.GetExitCode(err) == exitcode.ExitUsage && strings.Contains(err.Error(), "flag provided but not defined: -include-deviations")
}

// instructionHistoryTooLarge reports that the history-inclusive list
// outgrew the command output bound; open rows are then read alone.
func instructionHistoryTooLarge(err error) bool {
	var limit *board.OutputLimitError
	return errors.As(err, &limit)
}

const ownerInstructionDeviationLimit = 128

// ownerInstructionRowBytes is a row's encoded size in the owner sidecar.
func ownerInstructionRowBytes(row board.OwnerInstruction) int {
	data, _ := json.Marshal(row)
	root, _ := json.Marshal(row.Root)
	return len(data) + len(root) + 2
}

func unrecordedInstructionListArgv(envData []byte) []string {
	var env struct {
		BaseRoot string `json:"base_root"`
	}
	if json.Unmarshal(envData, &env) == nil {
		return unrecordedInstructionListArgvForRoot(env.BaseRoot)
	}
	return unrecordedInstructionListArgvForRoot("")
}

func unrecordedInstructionListArgvForRoot(baseRoot string) []string {
	argv := []string{"amq", "instruction", "list"}
	if baseRoot != "" {
		argv = append(argv, "--root", baseRoot, "--ignore-session-pin")
	}
	return append(argv, "--me", reservedHuman, "--json")
}

func readInstructionList(data []byte) ([]board.OwnerInstruction, int, error) {
	var projections []instruction.Projection
	if err := json.Unmarshal(data, &projections); err != nil {
		return nil, 0, err
	}
	rows := make([]board.OwnerInstruction, 0, len(projections))
	var history []int
	current := 0
	for _, projection := range projections {
		retainedState := projection.Lifecycle.State == instruction.StateOpen || projection.Lifecycle.State == instruction.StateDeviated
		retainedOrigin := projection.Lifecycle.PromotionID != "" || projection.Lifecycle.Imported != nil
		if projection.ErrorCode == "" && (!retainedState || !retainedOrigin) {
			continue
		}
		if projection.ErrorCode != "" && projection.Lifecycle.PromotionID == "" && projection.Lifecycle.Type != "owner_import" {
			continue
		}
		row := board.OwnerInstruction{
			Root: projection.Record.Namespace, ID: projection.Record.MessageID, Type: projection.Lifecycle.Type,
			State: projection.Lifecycle.State, Created: projection.Record.Created,
			PromotedBy:  projection.Lifecycle.PromotedBy,
			PromotionID: projection.Lifecycle.PromotionID, CurrentID: projection.Lifecycle.CurrentID, PromotedAt: projection.Lifecycle.PromotedAt,
			AcceptedID: projection.Lifecycle.AcceptedID, Assignee: projection.Lifecycle.Assignee, Words: projection.Record.Words,
			Reason: projection.Lifecycle.Reason, ErrorCode: projection.ErrorCode, Promises: projection.Lifecycle.Promises,
			Imported: projection.Lifecycle.Imported,
		}
		if projection.Record.Capture != nil && projection.Record.Capture.Source.Seat != "" {
			row.SourceSeat = projection.Record.Capture.Source.Seat
		}
		if row.Type == "" {
			row.Type = projection.Record.Type
		}
		if row.ErrorCode != "" {
			row.State = "error"
		}
		if row.ErrorCode == "" && row.State == instruction.StateDeviated {
			history = append(history, len(rows))
		} else {
			current += ownerInstructionRowBytes(row)
		}
		rows = append(rows, row)
	}
	// Current rows are never budgeted. History keeps its most recent lifecycle
	// changes inside the sidecar room the current rows leave.
	slices.SortStableFunc(history, func(a, b int) int {
		if c := strings.Compare(rows[b].CurrentID, rows[a].CurrentID); c != 0 {
			return c
		}
		return strings.Compare(rows[b].ID, rows[a].ID)
	})
	budget := board.OwnerInstructionStateLimit - (64 << 10) - current
	drop := map[int]bool{}
	for n, index := range history {
		size := ownerInstructionRowBytes(rows[index])
		if n >= ownerInstructionDeviationLimit || size > budget {
			for _, rest := range history[n:] {
				drop[rest] = true
			}
			break
		}
		budget -= size
	}
	kept := rows[:0]
	for index, row := range rows {
		if !drop[index] {
			kept = append(kept, row)
		}
	}
	return kept, len(drop), nil
}

func readUnrecordedInstructionTimes(data []byte, now time.Time) ([]board.OwnerCapture, error) {
	var projections []instruction.Projection
	if err := json.Unmarshal(data, &projections); err != nil {
		return nil, err
	}
	rows := make([]board.OwnerCapture, 0, len(projections))
	for _, projection := range projections {
		if projection.ErrorCode != "" {
			if projection.Record.MessageID != "" {
				return nil, fmt.Errorf("owner capture %s lifecycle: %s", projection.Record.MessageID, projection.ErrorCode)
			}
			return nil, fmt.Errorf("owner capture record could not be read")
		}
		if projection.Lifecycle.State != instruction.StateUnpromoted ||
			projection.Lifecycle.PromotionID != "" || !projection.Record.Verify().OwnerVerified {
			continue
		}
		created, err := time.Parse(time.RFC3339Nano, projection.Record.Created)
		if err != nil || created.After(now) {
			continue
		}
		rows = append(rows, board.OwnerCapture{Created: created.UTC().Format(time.RFC3339Nano)})
	}
	return rows, nil
}

func parseLaunchCloseState(session string, data []byte) (board.LaunchCloseState, error) {
	var report struct {
		Schema, Session, Generation, Outcome, Reason, Binding string
		DryRun                                                bool       `json:"dry_run"`
		ClosedAt                                              *time.Time `json:"closed_at"`
	}
	result := board.LaunchCloseState{}
	if err := json.Unmarshal(data, &report); err != nil {
		return result, err
	}
	if report.Schema != "amq/launch-close/v1" || report.Session != session || !report.DryRun {
		return result, fmt.Errorf("invalid launch close preview for %s", session)
	}
	result.Outcome, result.Generation, result.Reason, result.Binding = report.Outcome, report.Generation, report.Reason, report.Binding
	result.ClosedAt = report.ClosedAt
	return result, nil
}

// recordInvalidMailboxGap keeps malformed mailbox names out of public output.
func recordInvalidMailboxGap(coverage *board.Coverage, count int) {
	if count == 0 {
		return
	}
	noun := "name"
	if count != 1 {
		noun = "names"
	}
	note := fmt.Sprintf("%d invalid mailbox %s", count, noun)
	coverage.Skipped += count
	if coverage.Detail != "" {
		note = coverage.Detail + "; " + note
	}
	coverage.Detail = note
}

// maxSessionFileBytes bounds a recorded session_file path before it is stored
// in the snapshot.
const maxSessionFileBytes = 4096

type sessionRow struct {
	board.SessionInfo
	agents              []string
	conversations       []board.Conversation
	droppedSessionFiles []string
}

// parseSessionList returns the listed sessions and the names that session
// list skipped, such as a session directory it could not read.
func parseSessionList(data []byte) ([]sessionRow, []string, error) {
	var out struct {
		Sessions []struct {
			Name          string                   `json:"name"`
			Path          string                   `json:"path"`
			Kind          string                   `json:"kind"`
			Agents        []string                 `json:"agents"`
			Reboot        *board.LaunchRebootState `json:"reboot"`
			Conversations []struct {
				Handle      string `json:"handle"`
				Provider    string `json:"provider"`
				ID          string `json:"id"`
				State       string `json:"state"`
				Source      string `json:"source"`
				SessionFile string `json:"session_file"`
			} `json:"conversations"`
		} `json:"sessions"`
		Base *struct {
			Path   string   `json:"path"`
			Agents []string `json:"agents"`
		} `json:"base"`
		Skipped []struct {
			Name string `json:"name"`
		} `json:"skipped"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, nil, err
	}
	var sessions []sessionRow
	for _, s := range out.Sessions {
		if s.Kind != "canonical" || fsq.ValidateHandle(s.Name) != nil || s.Path == "" {
			continue
		}
		row := sessionRow{SessionInfo: board.SessionInfo{Name: s.Name, Path: s.Path, Agents: s.Agents, Reboot: s.Reboot}, agents: s.Agents}
		for _, c := range s.Conversations {
			if fsq.ValidateHandle(c.Handle) != nil || c.ID == "" {
				continue
			}
			sessionFile := c.SessionFile
			if len(sessionFile) > maxSessionFileBytes {
				sessionFile = ""
				row.droppedSessionFiles = append(row.droppedSessionFiles, s.Name+"/"+c.Handle)
			}
			row.conversations = append(row.conversations, board.Conversation{
				Session: s.Name, Handle: c.Handle, Provider: c.Provider, ID: c.ID, State: c.State, Source: c.Source, SessionFile: sessionFile,
			})
		}
		sessions = append(sessions, row)
	}
	// Seats of the base queue have no session. They come in the optional
	// base block, named by path alone, with an empty session name on every
	// fact they produce; the base block appears only when at least one base
	// mailbox exists.
	if out.Base != nil && out.Base.Path != "" && len(out.Base.Agents) > 0 {
		sessions = append(sessions, sessionRow{SessionInfo: board.SessionInfo{Name: "", Path: out.Base.Path}, agents: out.Base.Agents})
	}
	skipped := make([]string, 0, len(out.Skipped))
	for _, s := range out.Skipped {
		skipped = append(skipped, s.Name)
	}
	return sessions, skipped, nil
}

type whoAgent struct {
	Active         bool      `json:"active"`
	PresenceSource string    `json:"presence_source"`
	NotifierStatus string    `json:"notifier_status"`
	NotifierMode   string    `json:"notifier_mode"`
	NotifierReason string    `json:"notifier_reason"`
	Note           string    `json:"note"`
	NoteAt         string    `json:"note_at"`
	Identity       *identity `json:"identity"`
}

// identity is the harness AMQ recorded for a mailbox (who and doctor
// --ops).
type identity struct {
	Harness    string                     `json:"harness"`
	Launch     *agentidentity.LaunchFacts `json:"launch"`
	ObservedAt string                     `json:"observed_at"`
}

// mergeLaunchIdentity keeps model and activation from one observation.
// Different observations across who/doctor describe uncertain incarnations;
// erase both rather than combining a new model with an older start.
func mergeLaunchIdentity(entry *board.RosterEntry, identity *identity, observed time.Time) {
	if identity == nil {
		return
	}
	start := startedAt(identity, observed)
	if start.IsZero() {
		if identity.Launch != nil && entry.StartedAt.IsZero() {
			applyIdentityFacts(entry, identity)
		}
		return
	}
	// A newer who observation with no launch declaration does not preserve
	// an older doctor declaration. Distinct observation times are distinct
	// incarnations even when one omits launch facts.
	if !entry.StartedAt.IsZero() && !entry.StartedAt.Equal(start) {
		entry.StartedAt, entry.Model = time.Time{}, ""
		entry.LaunchIdentityConflict = true
		return
	}
	if identity.Launch == nil {
		if entry.Model == "" {
			entry.StartedAt = start
			return
		}
		if !entry.StartedAt.IsZero() || entry.Model != "" {
			entry.LaunchIdentityConflict = true
		}
		entry.StartedAt, entry.Model = time.Time{}, ""
		return
	}
	model := identity.Launch.Model
	if !entry.StartedAt.IsZero() && entry.Model != model {
		entry.StartedAt, entry.Model = time.Time{}, ""
		entry.LaunchIdentityConflict = true
		return
	}
	entry.StartedAt = start
	applyIdentityFacts(entry, identity)
}

func applyIdentityFacts(entry *board.RosterEntry, identity *identity) {
	if identity == nil || identity.Launch == nil {
		return
	}
	entry.Role = identity.Launch.Role
	entry.Cwd = identity.Launch.Cwd
	entry.Model = identity.Launch.Model
}

// startedAt is the identity record's observed time: when the seat was
// started or attached, fixed from then on. A time ahead of the reader's
// clock is no fact. The who path and doctor --ops carry it through the
// same registration JSON.
func startedAt(i *identity, observed time.Time) time.Time {
	if i == nil || i.ObservedAt == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, i.ObservedAt)
	if err != nil || t.After(observed) {
		return time.Time{}
	}
	return t
}

func parseWho(data []byte) (map[[2]string]whoAgent, error) {
	var out []struct {
		Name   string `json:"name"`
		Agents []struct {
			Handle string `json:"handle"`
			whoAgent
		} `json:"agents"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	m := map[[2]string]whoAgent{}
	for _, s := range out {
		for _, a := range s.Agents {
			m[[2]string{s.Name, a.Handle}] = a.whoAgent
		}
	}
	return m, nil
}

// parseDoctorOps maps doctor --ops --json into roster entries. Ages are
// dated from observed, when AMQ was read; without it no time is derived.
func parseDoctorOps(session string, data []byte, observed time.Time) ([]board.RosterEntry, *board.Gate, error) {
	var out struct {
		Error string `json:"error"`
		Ops   *struct {
			Agents []struct {
				Handle                 string  `json:"handle"`
				UnreadCount            int     `json:"unread_count"`
				UnreadCountError       string  `json:"unread_count_error"`
				OldestUnreadAgeSeconds float64 `json:"oldest_unread_age_seconds"`
				EligibleCount          int     `json:"eligible_count"`
				PassiveCount           int     `json:"passive_count"`
				// Pointer: missing key distinguishes "amq without this field, fall back to the union age" from "amq with this field, no eligible mail yet".
				OldestEligibleUnreadAgeSeconds *float64                `json:"oldest_eligible_unread_age_seconds"`
				DLQCount                       int                     `json:"dlq_count"`
				DLQCountError                  string                  `json:"dlq_count_error"`
				PresenceStatus                 string                  `json:"presence_status"`
				HookActivity                   *presence.HookActivity  `json:"hook_activity"`
				PresenceAgeSeconds             float64                 `json:"presence_age_seconds"`
				PresenceSource                 string                  `json:"presence_source"`
				NotifierStatus                 string                  `json:"notifier_status"`
				NotifierMode                   string                  `json:"notifier_mode"`
				NotifierReason                 string                  `json:"notifier_reason"`
				DoorbellParked                 bool                    `json:"doorbell_parked"`
				PiBridge                       string                  `json:"pi_bridge"`
				DoorbellDelivery               *board.DoorbellDelivery `json:"doorbell_delivery"`
				Doorbell                       *board.SeatDoorbell     `json:"doorbell"`
				OldestUnreadAt                 time.Time               `json:"oldest_unread_at"`
				OldestEligibleUnreadAt         time.Time               `json:"oldest_eligible_unread_at"`
				PresenceAt                     time.Time               `json:"presence_at"`
				LastSentAt                     time.Time               `json:"last_sent_at"`
				LastReadAt                     time.Time               `json:"last_read_at"`
				LastSentAgeSeconds             *float64                `json:"last_sent_age_seconds"`
				LastReadAgeSeconds             *float64                `json:"last_read_age_seconds"`
				Identity                       *identity               `json:"identity"`
				Dialog                         *struct {
					State      string  `json:"state"`
					OpenedAt   string  `json:"opened_at"`
					AgeSeconds float64 `json:"age_seconds"`
					Harness    string  `json:"harness"`
					What       string  `json:"what"`
					PromptID   string  `json:"prompt_id"`

					SelfReviewStalled bool `json:"self_review_stalled"`
				} `json:"dialog"`
			} `json:"agents"`
			OperatorGate *struct {
				OpenCount            int       `json:"open_count"`
				OldestGateAgeSeconds float64   `json:"oldest_gate_age_seconds"`
				OldestGateAt         time.Time `json:"oldest_gate_at"`
			} `json:"operator_gate"`
		} `json:"ops"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, nil, err
	}
	if out.Error != "" {
		log.Printf("amq-board: doctor %s: %q", session, out.Error)
		return nil, nil, fmt.Errorf("%w: %s", errDoctorReported, out.Error)
	}
	if out.Ops == nil {
		return nil, nil, fmt.Errorf("no ops section")
	}
	var entries []board.RosterEntry
	for _, a := range out.Ops.Agents {
		var countErrs []string
		if a.UnreadCountError != "" {
			log.Printf("amq-board: unread count %s/%s: %q", session, a.Handle, a.UnreadCountError)
			countErrs = append(countErrs, "unread count unavailable")
		}
		if a.DLQCountError != "" {
			log.Printf("amq-board: dead-letter count %s/%s: %q", session, a.Handle, a.DLQCountError)
			countErrs = append(countErrs, "dead-letter count unavailable")
		}
		countErr := strings.Join(countErrs, "; ")
		// Older amq without an eligible/passive split: behave as the board
		// always has — all unread is eligible at the union age. Mixed amq
		// where eligible exists but the new age field is missing: same
		// fallback so the stall rule has a real age to read. The rule lives
		// here, not in the rules downstream.
		eligible := a.EligibleCount
		oldestEligible := 0.0
		oldestEligibleAt := a.OldestEligibleUnreadAt
		if a.OldestEligibleUnreadAgeSeconds != nil {
			oldestEligible = *a.OldestEligibleUnreadAgeSeconds
		}
		if a.EligibleCount == 0 && a.PassiveCount == 0 && a.UnreadCount > 0 {
			eligible = a.UnreadCount
			oldestEligible = a.OldestUnreadAgeSeconds
			oldestEligibleAt = a.OldestUnreadAt
		} else if eligible > 0 && a.OldestEligibleUnreadAgeSeconds == nil && oldestEligibleAt.IsZero() {
			oldestEligible = a.OldestUnreadAgeSeconds
			oldestEligibleAt = a.OldestUnreadAt
		}
		lastSentAt, lastReadAt := a.LastSentAt, a.LastReadAt
		if lastSentAt.IsZero() {
			lastSentAt = agedFrom(observed, a.LastSentAgeSeconds)
		}
		if lastReadAt.IsZero() {
			lastReadAt = agedFrom(observed, a.LastReadAgeSeconds)
		}
		var activity *presence.HookActivity
		if a.HookActivity != nil {
			copy := *a.HookActivity
			copy.SessionID = ""
			activity = &copy
		}
		entries = append(entries, board.RosterEntry{
			Session:                        session,
			Handle:                         a.Handle,
			Human:                          a.Handle == reservedHuman,
			ValidHandle:                    fsq.ValidateHandle(a.Handle) == nil,
			Counted:                        countErr == "",
			CountError:                     countErr,
			UnreadCount:                    a.UnreadCount,
			OldestUnreadAgeSeconds:         a.OldestUnreadAgeSeconds,
			EligibleCount:                  eligible,
			PassiveCount:                   a.PassiveCount,
			OldestEligibleUnreadAgeSeconds: oldestEligible,
			DLQCount:                       a.DLQCount,
			PresenceStatus:                 a.PresenceStatus,
			HookActivity:                   activity,
			PresenceAgeSeconds:             a.PresenceAgeSeconds,
			PresenceSource:                 a.PresenceSource,
			NotifierStatus:                 a.NotifierStatus,
			NotifierMode:                   a.NotifierMode,
			NotifierReason:                 a.NotifierReason,
			DoorbellParked:                 a.DoorbellParked,
			PiBridge:                       a.PiBridge,
			DoorbellDelivery:               a.DoorbellDelivery,
			Doorbell:                       a.Doorbell,
			OldestUnreadAt:                 a.OldestUnreadAt,
			OldestEligibleUnreadAt:         oldestEligibleAt,
			PresenceAt:                     a.PresenceAt,
			LastSentAt:                     lastSentAt,
			LastReadAt:                     lastReadAt,
		})
		if a.Identity != nil {
			e := &entries[len(entries)-1]
			if e.Harness == "" {
				e.Harness = a.Identity.Harness
			}
			e.StartedAt = startedAt(a.Identity, observed)
			applyIdentityFacts(e, a.Identity)
		}
		if a.Dialog != nil {
			entries[len(entries)-1].Dialog = &board.RosterDialog{
				State:      a.Dialog.State,
				OpenedAt:   a.Dialog.OpenedAt,
				AgeSeconds: a.Dialog.AgeSeconds,
				Harness:    a.Dialog.Harness,
				What:       a.Dialog.What,
				PromptID:   a.Dialog.PromptID,

				SelfReviewStalled: a.Dialog.SelfReviewStalled,
			}
		}
	}
	var gate *board.Gate
	if g := out.Ops.OperatorGate; g != nil {
		gate = &board.Gate{Session: session, OpenCount: g.OpenCount, OldestAgeSeconds: g.OldestGateAgeSeconds, OldestAt: g.OldestGateAt}
	}
	return entries, gate, nil
}

// agedFrom is the time an age reported at observed names; zero when either
// is missing. A negative age (a time ahead of the reader's clock) is no
// evidence: it would keep the seat active and never let it read Stalled.
func agedFrom(observed time.Time, ageSeconds *float64) time.Time {
	if observed.IsZero() || ageSeconds == nil || *ageSeconds < 0 {
		return time.Time{}
	}
	return observed.Add(-time.Duration(*ageSeconds * float64(time.Second)))
}

const reservedHuman = thread.HumanHandle

type participant struct {
	Project string `json:"project"`
	Session string `json:"session"`
	Handle  string `json:"handle"`
}

type recipe struct {
	Kind   string   `json:"kind"`
	Labels []string `json:"labels"`
}

type threadOpenDoc struct {
	threadOpenRows
	Coverage         threadOpenCoverage `json:"coverage"`
	Follows          []thread.Follow    `json:"follows"`
	FollowRead       bool               `json:"follow_read"`
	FollowReadErrors []struct {
		Session string `json:"session"`
		Agent   string `json:"agent"`
		Reason  string `json:"reason"`
	} `json:"follow_read_errors"`
}

type threadOpenFacts struct {
	Items            []board.Item
	Coverage         board.Coverage
	Version          string
	Follows          []board.OwnerFollow
	FollowRead       bool
	FollowReadErrors []board.FollowReadError
}

type threadOpenRows struct {
	Schema      string `json:"schema"`
	Obligations []struct {
		Key    string `json:"key"`
		Thread string `json:"thread"`
		Opener struct {
			ID      string   `json:"id"`
			Kind    string   `json:"kind"`
			Subject string   `json:"subject"`
			Created string   `json:"created"`
			Labels  []string `json:"labels"`
			ReplyBy string   `json:"reply_by"`
		} `json:"opener"`
		OwedBy           participant `json:"owed_by"`
		OwedByKind       string      `json:"owed_by_kind"`
		OwedTo           participant `json:"owed_to"`
		ReplyDestination *struct {
			Handle  string `json:"handle"`
			Session string `json:"session"`
			Project string `json:"project"`
		} `json:"reply_destination"`
		State        string `json:"state"`
		Completion   recipe `json:"completion"`
		Acknowledge  recipe `json:"acknowledge"`
		LastActivity *struct {
			Kind    string `json:"kind"`
			From    string `json:"from"`
			Created string `json:"created"`
		} `json:"last_activity"`
	} `json:"obligations"`
}

type threadOpenCoverage struct {
	AssessedSince     string              `json:"assessed_since"`
	Skipped           []json.RawMessage   `json:"skipped"`
	UnresolvedLineage []thread.Unresolved `json:"unresolved_lineage"`
	Ambiguous         []thread.Ambiguous  `json:"ambiguous"`
	OutboundRouted    []struct {
		Count int `json:"count"`
	} `json:"outbound_routed"`
	TruncatedByLimit struct {
		Omitted int `json:"omitted"`
	} `json:"truncated_by_limit"`
}

func parseThreadOpen(data []byte) (threadOpenFacts, error) {
	var doc threadOpenDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return threadOpenFacts{}, err
	}
	if doc.Schema != ThreadOpenSchema {
		return threadOpenFacts{}, fmt.Errorf("schema %q, want %q", doc.Schema, ThreadOpenSchema)
	}
	var cov board.Coverage
	var gaps []string
	if t, err := time.Parse(time.RFC3339Nano, doc.Coverage.AssessedSince); err == nil {
		cov.Scope = "obligations since " + t.UTC().Format("2006-01-02")
	}
	cov.Skipped = len(doc.Coverage.Skipped)
	cov.Unresolved = len(doc.Coverage.UnresolvedLineage) + len(doc.Coverage.Ambiguous)
	cov.Truncated = doc.Coverage.TruncatedByLimit.Omitted
	if cov.Skipped > 0 {
		gaps = append(gaps, fmt.Sprintf("%d unreadable messages", cov.Skipped))
	}
	if n := len(doc.Coverage.UnresolvedLineage); n > 0 {
		gaps = append(gaps, fmt.Sprintf("%d messages with unresolved lineage", n))
	}
	if n := len(doc.Coverage.Ambiguous); n > 0 {
		gaps = append(gaps, fmt.Sprintf("%d ambiguous replies", n))
	}
	if cov.Truncated > 0 {
		gaps = append(gaps, fmt.Sprintf("%d obligations over the limit", cov.Truncated))
	}
	routed := 0
	for _, r := range doc.Coverage.OutboundRouted {
		routed += r.Count
	}
	if routed > 0 {
		gaps = append(gaps, fmt.Sprintf("%d requests sent to other projects", routed))
	}

	var items []board.Item
	rejected := 0
	for _, o := range doc.Obligations {
		ref, ok := board.Obligation(o.Key)
		if !ok || fsq.ValidateHandle(o.OwedBy.Handle) != nil {
			cov.Skipped++
			rejected++
			continue
		}
		owner := toOwner(o.OwedBy)
		if o.OwedByKind == "human" {
			owner.Kind = board.OwnerHuman
		}
		requester := toOwner(o.OwedTo)
		created, _ := time.Parse(time.RFC3339Nano, o.Opener.Created)
		state := board.StateRequested
		switch {
		case owner.Kind == board.OwnerHuman:
			state = board.StateNeedsHuman
		case o.Opener.Kind == format.KindTodo || o.Opener.Kind == format.KindReviewRequest:
			state = board.StateActive
		}
		title := o.Opener.Subject
		if title == "" {
			title = o.Opener.Kind + " from " + requester.Display
		}
		it := board.Item{
			Ref:        ref,
			Title:      title,
			State:      state,
			Owner:      owner,
			Requester:  &requester,
			WaitsOn:    []board.Owner{owner},
			Reason:     board.Reason{Field: "kind", Text: o.Opener.Kind + " from " + requester.Display, Since: created},
			UpdatedAt:  created,
			Structural: true,
			Evidence: []board.Evidence{
				{Field: "kind", Value: o.Opener.Kind, Text: o.Opener.Subject, At: created},
				{Field: "state", Value: o.State, At: created},
			},
			Obligation: &board.ObligationFacts{
				OpenerID:         o.Opener.ID,
				Thread:           o.Thread,
				OwnerSession:     o.OwedBy.Session,
				CompletionKind:   o.Completion.Kind,
				CompletionLabels: o.Completion.Labels,
				AcknowledgeKind:  o.Acknowledge.Kind,
			},
		}
		if d := o.ReplyDestination; d != nil {
			it.Obligation.Destination = &board.Destination{Handle: d.Handle, Session: d.Session, Project: d.Project}
		}
		if la := o.LastActivity; la != nil {
			if t, err := time.Parse(time.RFC3339Nano, la.Created); err == nil {
				it.UpdatedAt = t
				it.Evidence = append(it.Evidence, board.Evidence{Field: "last_activity", Value: la.Kind, Text: "from " + la.From, At: t})
			}
		}
		if th, ok := board.AMQThread(sessionKey(o.OwedBy.Session), o.Thread); ok {
			it.Thread = &th
		}
		for _, tok := range board.BeadTokens(o.Opener.Subject) {
			it.Mentions = append(it.Mentions, board.Mention{Token: tok, Basis: "subject mention"})
		}
		for _, l := range o.Opener.Labels {
			for _, tok := range board.BeadTokens(l) {
				it.Mentions = append(it.Mentions, board.Mention{Token: tok, Basis: "label"})
			}
		}
		for _, tok := range board.BeadTokens(o.Thread) {
			it.Mentions = append(it.Mentions, board.Mention{Token: tok, Basis: "thread name"})
		}
		for _, fr := range board.ForgeURLRefs(o.Opener.Subject) {
			it.Relations = append(it.Relations, board.Relation{Kind: board.RelationRelated, To: fr, Basis: "subject mention", Inferred: true})
		}
		items = append(items, it)
	}
	if rejected > 0 {
		gaps = append(gaps, fmt.Sprintf("%d obligations with an invalid key or handle", rejected))
	}
	cov.Detail = strings.Join(gaps, "; ")
	facts := threadOpenFacts{Items: items, Coverage: cov, Version: doc.Schema, FollowRead: doc.FollowRead}
	for _, follow := range doc.Follows {
		if follow.State == thread.FollowEnded {
			continue
		}
		kind := "subject"
		if follow.Target != "" {
			kind = "request"
		}
		created, _ := time.Parse(time.RFC3339Nano, follow.Record.Created)
		projected := board.OwnerFollow{
			ID: follow.Record.ID, Writer: follow.Record.From, Session: follow.Session,
			Kind: kind, Subject: follow.Title(), State: string(follow.State),
			Reason: follow.Reason, Since: created, RequestBody: follow.RequestBody, Agent: follow.RequestAgent,
			Target: follow.Target, Thread: follow.Record.Thread,
		}
		if follow.Request != nil {
			if follow.Request.Body != "" {
				projected.RequestBody = follow.Request.Body
			} else if object, _ := follow.Record.Context["follow"].(map[string]any); object["target"] != follow.Target {
				// The snapshot belongs to the original request, not a replacement.
				projected.RequestBody = ""
			}
			if len(follow.Request.To) != 0 {
				projected.Agent = follow.Request.To[0]
			}
		}
		if follow.Result != nil {
			projected.ResultID = follow.Result.ID
			projected.ResultBody = follow.Result.Body
			projected.ResultFrom = follow.Result.From
			projected.ResultAt, _ = time.Parse(time.RFC3339Nano, follow.Result.Created)
		}
		facts.Follows = append(facts.Follows, projected)
	}
	sort.SliceStable(facts.Follows, func(i, j int) bool {
		a, b := facts.Follows[i], facts.Follows[j]
		rank := func(state string) int {
			switch state {
			case "result":
				return 0
			case "cannot_tell":
				return 1
			default:
				return 2
			}
		}
		if rank(a.State) != rank(b.State) {
			return rank(a.State) < rank(b.State)
		}
		if a.State == "result" {
			if !a.ResultAt.Equal(b.ResultAt) {
				return a.ResultAt.After(b.ResultAt)
			}
			return a.ID < b.ID
		}
		if !a.Since.Equal(b.Since) {
			return a.Since.Before(b.Since)
		}
		return a.ID < b.ID
	})
	for _, gap := range doc.FollowReadErrors {
		facts.FollowReadErrors = append(facts.FollowReadErrors, board.FollowReadError{Session: gap.Session, Agent: gap.Agent, Reason: gap.Reason})
	}
	return facts, nil
}

// sessionKey names a base root "." as obligation keys do.
func sessionKey(session string) string {
	if session == "" {
		return "."
	}
	return session
}

func toOwner(p participant) board.Owner {
	o := board.Owner{Kind: board.OwnerAgent, Handle: p.Handle, Session: p.Session, Display: p.Handle}
	if p.Project != "" {
		o.Display = p.Handle + "@" + p.Project
	}
	if p.Handle == reservedHuman && p.Project == "" {
		o.Kind = board.OwnerHuman
	}
	if fsq.ValidateHandle(p.Handle) != nil {
		o = board.Owner{Kind: board.OwnerUnmapped, Display: p.Handle}
	}
	return o
}

// CheckQuestionOpen uses the same reducer as a typed thread-open command.
// Include the base and sibling sessions because a closing reply may live there.
// The plan names the opener kind: a question, or a review request.
func CheckQuestionOpen(ctx context.Context, env board.Env, base string, plan board.QuestionPlan) error {
	kind, noun := plan.OpenerKind(), "question"
	if plan.IsReview() {
		noun = "review"
	}
	unverified := errors.New("the " + noun + "'s current state could not be verified")
	data, err := env.Run.Run(ctx, env.Dir, []string{"amq", "thread", "open", "--all-sessions", "--include-base", "--owed-by", reservedHuman, "--kind", kind, "--max-age", "0", "--json"})
	if err != nil {
		return unverified
	}
	var doc struct {
		threadOpenRows
		BaseRoot string   `json:"base_root"`
		Sessions []string `json:"sessions"`
		Coverage struct {
			threadOpenCoverage
			Outcomes []struct {
				OpenerID string      `json:"opener_id"`
				OwedBy   participant `json:"owed_by"`
				State    string      `json:"state"`
			} `json:"action_outcomes"`
		} `json:"coverage"`
	}
	if json.Unmarshal(data, &doc) != nil || doc.Schema != ThreadOpenSchema || doc.BaseRoot != base || !slices.Contains(doc.Sessions, plan.Obligation.OwnerSession) {
		return unverified
	}
	c := doc.Coverage
	if c.Skipped == nil || c.UnresolvedLineage == nil || c.Ambiguous == nil || len(c.Skipped) != 0 || c.TruncatedByLimit.Omitted != 0 {
		return unverified
	}
	want := plan.Obligation
	openerAt, openerHasTime := format.IDTime(want.OpenerID)
	for _, missing := range c.UnresolvedLineage {
		if missing.ID == want.OpenerID || missing.MissingRef == want.OpenerID {
			return unverified
		}
		if (missing.From == reservedHuman && missing.Session == want.OwnerSession) ||
			(missing.From == want.Destination.Handle && missing.Session == want.Destination.Session) {
			missingAt, missingHasTime := format.IDTime(missing.ID)
			if openerHasTime && missingHasTime && missingAt.Before(openerAt) {
				continue
			}
			return unverified
		}
	}
	count := 0
	for _, o := range doc.Obligations {
		if o.Opener.ID != want.OpenerID {
			continue
		}
		if o.Opener.Kind != kind || o.OwedBy.Handle != reservedHuman || o.OwedBy.Session != want.OwnerSession ||
			o.OwedByKind != "human" || o.OwedBy.Project != "" || o.Thread != want.Thread || o.ReplyDestination == nil || board.Destination(*o.ReplyDestination) != *want.Destination {
			return unverified
		}
		for _, gap := range c.Ambiguous {
			if gap.ID == want.OpenerID || slices.Contains(gap.Candidates, o.Key) {
				return unverified
			}
		}
		count++
	}
	if count == 1 {
		return nil
	}
	for _, outcome := range c.Outcomes {
		if count == 0 && outcome.OpenerID == want.OpenerID && outcome.OwedBy.Handle == reservedHuman && outcome.OwedBy.Session == want.OwnerSession && outcome.State == "closed" {
			return board.QuestionClosed("this " + noun + " was already answered")
		}
	}
	return unverified
}

// CheckStandingOrderActive verifies the live owner thread under the action lock.
func CheckStandingOrderActive(ctx context.Context, env board.Env, base, id string) error {
	unverified := errors.New("the standing order's current state could not be verified")
	data, err := env.Run.Run(ctx, env.Dir, []string{"amq", "thread", "--root", base, "--id", board.OrdersThread, "--agents", reservedHuman, "--json"})
	if err != nil {
		return unverified
	}
	var entries []thread.Entry
	if json.Unmarshal(data, &entries) != nil {
		return unverified
	}
	found := false
	for _, entry := range entries {
		if entry.From != reservedHuman || entry.FromProject != "" || entry.Kind != format.KindDecision {
			continue
		}
		if slices.Contains(entry.Labels, board.WithdrawOrderLabel) && slices.Contains(entry.Refs, id) {
			return errors.New("standing order is no longer active")
		}
		if entry.ID == id && slices.Contains(entry.Labels, board.StandingOrderLabel) {
			found = true
		}
	}
	if !found {
		return unverified
	}
	return nil
}

// CheckDecisionNotAnswered looks for the owner's reply in the decider's
// observed copy of the record. The published record was selected inside the
// action lock, but an overrule does not close a question whose state could
// prove delivery.
func CheckDecisionNotAnswered(ctx context.Context, env board.Env, plan board.QuestionPlan, record board.Message) error {
	want := plan.Obligation
	sender := want.Destination.Handle
	var err error
	root := plan.Root
	if record.ReplyProject != "" || record.ReplyTo != "" {
		// Explicit route wins over a recipient copy. The immutable original
		// ID must still exist at the project, session and handle it names.
		root, sender, err = (route.Walker{}).ResolveReplyRoute(plan.Root, record.ReplyProject, record.ReplyTo)
		if err != nil || sender != want.Destination.Handle {
			return errors.New("the decision's current state could not be verified")
		}
	}
	if root == "" || sender == "" {
		return errors.New("the decision's current state could not be verified")
	}
	data, err := env.Run.Run(ctx, env.Dir, []string{"amq", "thread", "--root", root, "--id", want.Thread, "--agents", sender, "--message-ids", want.OpenerID, "--json"})
	if err != nil {
		return errors.New("the decision's current state could not be verified")
	}
	var entries []thread.Entry
	if json.Unmarshal(data, &entries) != nil || len(entries) != 1 ||
		entries[0].ID != want.OpenerID || entries[0].From != sender || entries[0].Thread != want.Thread {
		return errors.New("the decision's current state could not be verified")
	}
	threadData, err := env.Run.Run(ctx, env.Dir, []string{"amq", "thread", "--root", root, "--id", want.Thread, "--agents", sender, "--json"})
	if err != nil || json.Unmarshal(threadData, &entries) != nil {
		return errors.New("the decision's current state could not be verified")
	}
	found := false
	for _, e := range entries {
		if e.ID == want.OpenerID && e.From == sender && e.Thread == want.Thread {
			found = true
		}
		if n := len(e.Refs); e.From == reservedHuman && n > 0 && e.Refs[n-1] == want.OpenerID {
			return errors.New("this decision was already answered")
		}
	}
	if !found {
		return errors.New("the decision's current state could not be verified")
	}
	return nil
}

// RefreshUnrecordedOwnerMessages reads verified capture times after the
// sync pass invalidates its memo.
func RefreshUnrecordedOwnerMessages(ctx context.Context, env board.Env, baseRoot string, results []board.NamedResult) {
	for i := range results {
		if results[i].Name != "amq" {
			continue
		}
		results[i].Result.Unrecorded = nil
		results[i].Result.UnrecordedRead = false
		if results[i].Result.Status != board.StatusOK {
			return
		}
		out, err := env.Run.Run(ctx, env.Dir, unrecordedInstructionListArgvForRoot(baseRoot))
		if err != nil {
			log.Printf("amq-board: %s", board.PublicCommandDetail("unrecorded instruction read failed", err))
			results[i].Result.Unrecorded = nil
			results[i].Result.UnrecordedRead = false
			return
		}
		rows, err := readUnrecordedInstructionTimes(out, env.Now())
		if err != nil {
			log.Printf("amq-board: %s", board.PublicCommandDetail("unrecorded instruction read failed", err))
		}
		results[i].Result.Unrecorded = rows
		results[i].Result.UnrecordedRead = err == nil
		return
	}
}

// RefreshOwnerInstructions reads orders brought by the current history pass
// after the ordinary AMQ source read already ran without lifecycle evidence.
func RefreshOwnerInstructions(ctx context.Context, env board.Env, baseRoot string, results []board.NamedResult) {
	for i := range results {
		if results[i].Name != "amq" || results[i].Result.Status != board.StatusOK {
			continue
		}
		out, err := env.Run.Run(ctx, env.Dir, instructionListRootArgv(baseRoot))
		tooLarge := instructionHistoryTooLarge(err)
		if tooLarge || instructionDeviationsFlagUnsupported(err) {
			out, err = env.Run.Run(ctx, env.Dir, instructionListOpenRootArgv(baseRoot))
		}
		if err != nil {
			log.Printf("amq-board: %s", board.PublicCommandDetail("instruction list failed", err))
			results[i].Result.InstructionsRead = false
			return
		}
		rows, truncated, err := readInstructionList(out)
		if err != nil {
			log.Printf("amq-board: %s", board.PublicCommandDetail("instruction list failed", err))
		}
		results[i].Result.Instructions, results[i].Result.InstructionsRead = rows, err == nil
		results[i].Result.InstructionsTruncated = truncated
		results[i].Result.InstructionHistoryUnread = tooLarge
		return
	}
}
