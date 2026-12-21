package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/route"
)

// exitActionRequired is the exit code for a floor that needs action.
const exitActionRequired = 6

type checkDocument struct {
	Schema      string          `json:"schema"`
	GeneratedAt time.Time       `json:"generated_at"`
	PublishedAt time.Time       `json:"published_at"`
	Problems    []board.Problem `json:"problems"`
}

// runCheck reads the same projected board as the default view, never a source.
func runCheck(args []string) int {
	return runCheckContext(context.Background(), args)
}

func runCheckContext(ctx context.Context, args []string) int {
	flags := flag.NewFlagSet("amq-board check", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	asJSON := flags.Bool("json", false, "the floor problems as JSON")
	notify := flags.String("notify", "", "send new floor problems to these comma-separated handles")
	as := flags.String("as", "", "dedicated observer handle for floor notices")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "amq-board check: unexpected arguments: %s\n", strings.Join(flags.Args(), " "))
		return exitUsage
	}
	if (*notify == "") != (*as == "") {
		fmt.Fprintln(os.Stderr, "amq-board check: --notify and --as are required together")
		return exitUsage
	}
	var recipients []string
	if *notify == "" {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		state, store, cfg, fresh, err := readPublishedSnapshot(ctx)
		if err != nil {
			fmt.Fprintln(os.Stderr, "amq-board check:", err)
			return exitcode.GetExitCode(err)
		}
		now := time.Now()
		model := state.ProjectCheck(cfg.Board, now, fresh)
		if err := state.EvidenceError(); err != nil {
			fmt.Fprintln(os.Stderr, "amq-board check:", err)
			return exitGeneral
		}
		dispatchNext, err := floorDispatchNext(store)
		if err != nil {
			fmt.Fprintln(os.Stderr, "amq-board check:", err)
			return exitGeneral
		}
		problems, err := board.CheckDispatchWithDisk(model, cfg.Board, now, dispatchNext, board.DiskFreeQueueRoot(store.BaseRoot))
		return writeCheck(*asJSON, now, model, problems, err)
	}
	for handle := range strings.SplitSeq(*notify, ",") {
		handle = strings.TrimSpace(handle)
		if fsq.ValidateHandle(handle) != nil {
			fmt.Fprintf(os.Stderr, "amq-board check: invalid recipient %q\n", handle)
			return exitUsage
		}
		recipients = append(recipients, handle)
	}
	report, err := notifyFloor(ctx, *as, recipients)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board check:", err)
		return exitcode.GetExitCode(err)
	}
	if !report.Evaluated {
		for _, err := range []error{report.Err, report.NoticeErr} {
			if err != nil {
				fmt.Fprintln(os.Stderr, "amq-board check:", err)
			}
		}
		return exitGeneral
	}
	code := writeCheck(*asJSON, time.Now(), report.Model, report.Problems, report.Err)
	if report.NoticeErr != nil {
		fmt.Fprintln(os.Stderr, "amq-board check: floor notification:", report.NoticeErr)
		return exitGeneral
	}
	return code
}

// notifyFloor runs the floor check on the published board and sends each new
// problem once, as observer to recipients. The returned error is the context
// or roster error that runCheck prints today.
func notifyFloor(ctx context.Context, observer string, recipients []string) (board.NotifyReport, error) {
	store, env, cfg, session, err := checkNotifyContext(ctx)
	if err != nil {
		return board.NotifyReport{}, err
	}
	return floorNotice(ctx, store, env, session, cfg.Board, observer, recipients, nil), nil
}

// floorNotice evaluates and delivers after its caller resolves the command
// context. A watch reuses its own store and configuration instead of reading
// the project and user files a second time on every pass.
func floorNotice(ctx context.Context, store board.Store, env board.Env, session string, cfg board.Config, observer string, recipients []string, published *board.Snapshot) board.NotifyReport {
	roster, err := notifyRoster(ctx, env)
	if err != nil {
		return board.NotifyReport{Err: fmt.Errorf("resolve floor handles: %w", err)}
	}
	dispatchNext, err := floorDispatchNext(store)
	if err != nil {
		return board.NotifyReport{Err: fmt.Errorf("resolve project dispatch lead: %w", err)}
	}
	return board.Notify(ctx, board.NotifyPlan{Sender: observer, Recipients: recipients, Roster: roster, Env: env, Session: session, Store: store, Config: cfg, Published: published, DispatchNext: dispatchNext, PullWork: floorPullWork(store, env, session, roster), PRHeadOpen: currentPRHeadOpen(env), RemoteOpenDialogs: floorRemoteOpenDialogs(env)})
}

// floorStep builds the watch loop's floor step. An observer without
// recipients evaluates for the daily digest without delivering floor notices.
func floorStep(run *syncRun, observer string, recipients []string, log io.Writer) *floorNotifier {
	if observer == "" {
		return nil
	}
	obligations := board.NewObligationState()
	memo := board.NewRequestMemo()
	var memoConfig board.Config
	daily := &dailyDigestNotifier{store: run.store, env: run.env, session: run.session, observer: observer, recipients: recipients, log: log}
	return &floorNotifier{report: func(ctx context.Context, state board.Snapshot, passErr error, afterGap, includeReadiness bool) (board.NotifyReport, error) {
		var published *board.Snapshot
		if passErr == nil {
			published = &state
		}
		cfg := run.loader.ReloadConfig().Board
		if len(recipients) == 0 && !daily.needsEvaluation(cfg) {
			return board.NotifyReport{}, nil
		}
		session, roster, err := heldFloorRoster(state, run.session, run.root)
		if err != nil {
			return board.NotifyReport{}, fmt.Errorf("resolve floor handles: %w", err)
		}
		dispatchNext, err := floorDispatchNext(run.store)
		if err != nil {
			return board.NotifyReport{}, fmt.Errorf("resolve project dispatch lead: %w", err)
		}
		if !reflect.DeepEqual(memoConfig, cfg) {
			memo = board.NewRequestMemo()
			memoConfig = cfg
		}
		report := board.Notify(ctx, board.NotifyPlan{Sender: observer, Recipients: recipients, Roster: roster, Env: run.env, Session: session, Store: run.store, Config: cfg, Published: published, Obligations: obligations, Memo: memo, AfterServiceGap: afterGap, SuppressPRReadiness: !includeReadiness, DispatchNext: dispatchNext, PullWork: floorPullWork(run.store, run.env, session, roster), PRHeadOpen: currentPRHeadOpen(run.env), RemoteOpenDialogs: floorRemoteOpenDialogs(run.env), EvaluateOnly: len(recipients) == 0})
		daily.after(ctx, cfg, report)
		return report, nil
	}, log: log}
}

// floorDispatchNext reads the local project file afresh on every pass. Route
// configuration is reason wording, not a new durable board authority.
func floorDispatchNext(store board.Store) (bool, error) {
	if store.BaseRoot == "" {
		return false, nil
	}
	cfg, err := (route.Walker{}).FindAmqrcForRoot(store.BaseRoot)
	if errors.Is(err, route.ErrAmqrcNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Unset dispatch retains the timeless fallback; do not let a missing
	// optional command make an otherwise healthy board check fail.
	lead, err := cfg.DispatchLead()
	return err == nil && lead != "", nil
}

// floorPullWork leaves the ordinary published floor check offline. Before a
// seat is told to pull, use the same live candidate query as dispatch next.
func floorPullWork(store board.Store, env board.Env, session string, roster []board.RosterEntry) func(context.Context) (string, string, error) {
	return func(ctx context.Context) (string, string, error) {
		cfg, err := (route.Walker{}).FindAmqrcForRoot(filepath.Join(store.BaseRoot, session))
		if errors.Is(err, route.ErrAmqrcNotFound) {
			return "", "", nil
		}
		if err != nil {
			return "", "", err
		}
		lead, err := cfg.DispatchLead()
		if err != nil || !slices.ContainsFunc(roster, func(r board.RosterEntry) bool {
			return r.ValidHandle && r.Session == session && r.Handle == lead
		}) {
			return "", "", nil
		}
		ctx, cancel := context.WithTimeout(ctx, board.SourceTimeout)
		defer cancel()
		beads := dispatch.Beads{Run: func(argv []string) ([]byte, error) { return env.Run.Run(ctx, env.Dir, argv) }}
		cards, err := beads.ReadyFleet()
		if err != nil || len(cards) == 0 {
			return "", "", err
		}
		return lead, cards[0].ID, nil
	}
}

// floorRemoteOpenDialogs queries amq-remote's bounded, read-only open-dialog
// projection at notice time for owner-only dialog alerts. Any absence, error,
// or non-running machine fails closed to the existing locate-seat fallback.
func floorRemoteOpenDialogs(env board.Env) func(context.Context) ([]board.RemoteOpenDialog, error) {
	return func(ctx context.Context) ([]board.RemoteOpenDialog, error) {
		if env.Run == nil {
			return nil, nil
		}
		callCtx, cancel := context.WithTimeout(ctx, board.SourceTimeout)
		defer cancel()
		const maxOpenDialogJSON = 256 << 10
		raw, err := env.Run.RunLimited(callCtx, env.Dir, []string{"amq-remote", "dialogs", "--open", "--json"}, maxOpenDialogJSON)
		if err != nil || len(raw) == 0 || len(raw) > maxOpenDialogJSON {
			return nil, nil
		}
		var doc struct {
			Schema    string `json:"schema"`
			Machine   string `json:"machine"`
			Truncated bool   `json:"truncated"`
			Dialogs   []struct {
				ID          string `json:"id"`
				PromptID    string `json:"prompt_id"`
				Root        string `json:"root"`
				Handle      string `json:"handle"`
				Tool        string `json:"tool"`
				ChannelName string `json:"channel_name"`
				AnswerHint  string `json:"answer_hint"`
			} `json:"dialogs"`
		}
		if json.Unmarshal(raw, &doc) != nil || doc.Schema != "amq/remote-open-dialogs/v1" || doc.Machine != "running" || doc.Truncated {
			return nil, nil
		}
		out := make([]board.RemoteOpenDialog, 0, len(doc.Dialogs))
		for _, d := range doc.Dialogs {
			out = append(out, board.RemoteOpenDialog{
				ID:          d.ID,
				PromptID:    d.PromptID,
				Root:        d.Root,
				Handle:      d.Handle,
				Tool:        d.Tool,
				ChannelName: d.ChannelName,
				AnswerHint:  d.AnswerHint,
			})
		}
		return out, nil
	}
}

// heldFloorRoster derives the completed read's notice identities without
// another command. A quiet floor starts no subprocess.
func heldFloorRoster(state board.Snapshot, session, root string) (string, []board.RosterEntry, error) {
	found := false
	validSessions := map[string]bool{}
	for _, result := range state.Input.Results {
		if result.Name != "amq" || result.Result.AMQ == nil {
			continue
		}
		for _, info := range result.Result.AMQ.Sessions {
			validSessions[info.Name] = true
			if info.Name == session && info.Path == root {
				found = true
			}
		}
	}
	if !found {
		return "", nil, fmt.Errorf("no published floor session for the pinned queue")
	}
	var roster []board.RosterEntry
	for _, result := range state.Input.Results {
		if result.Name != "amq" {
			continue
		}
		for _, seat := range result.Result.Roster {
			if validSessions[seat.Session] {
				roster = append(roster, seat)
			}
		}
	}
	return session, roster, nil
}

// floorNotifier runs the floor check after each watch pass and reports one
// line only when its outcome starts or changes. A notify error never ends
// the watch loop; its state is separate from the pass error. Its log is the
// watch loop's writer.
type floorNotifier struct {
	report func(context.Context, board.Snapshot, error, bool, bool) (board.NotifyReport, error)
	log    io.Writer
	last   string
}

func (f *floorNotifier) pass(ctx context.Context, state board.Snapshot, passErr error, afterGap bool) {
	f.passWithReadiness(ctx, state, passErr, afterGap, true)
}

func (f *floorNotifier) passWithReadiness(ctx context.Context, state board.Snapshot, passErr error, afterGap, includeReadiness bool) {
	report, err := f.report(ctx, state, passErr, afterGap, includeReadiness)
	if err == nil && !report.Evaluated && report.Err == nil && report.NoticeErr == nil {
		return
	}
	var text string
	prefix := "amq-board: floor notification: "
	switch {
	case err != nil:
		text = prefix + err.Error()
	case !report.Evaluated:
		parts := make([]string, 0, 2)
		if report.Err != nil {
			parts = append(parts, report.Err.Error())
		}
		if report.NoticeErr != nil {
			parts = append(parts, report.NoticeErr.Error())
		}
		text = prefix + strings.Join(parts, "; ")
	case report.NoticeErr != nil:
		text = prefix + report.NoticeErr.Error()
	}
	if text == "" {
		if f.last != "" {
			_, _ = fmt.Fprintln(f.log, "amq-board: floor notification works again")
		}
		f.last = ""
		return
	}
	if text != f.last {
		_, _ = fmt.Fprintln(f.log, text)
	}
	f.last = text
}

func writeCheck(asJSON bool, now time.Time, model board.Model, problems []board.Problem, err error) int {
	if asJSON && err == nil {
		publicProblems := board.PublicProblems(problems, model)
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		err = enc.Encode(checkDocument{Schema: "amq/board-check/v1", GeneratedAt: now, PublishedAt: model.PublishedAt, Problems: publicProblems})
	} else if err == nil {
		for _, p := range board.ActiveProblems(model, problems, now) {
			_, err = fmt.Fprintf(os.Stdout, "%s: %s\n", p.Kind, p.Text)
			if err != nil {
				break
			}
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board check:", err)
		return exitGeneral
	}
	if len(problems) > 0 {
		return exitActionRequired
	}
	return 0
}

func currentPRHeadOpen(env board.Env) func(context.Context, string, int, string) bool {
	return func(ctx context.Context, repo string, number int, head string) bool {
		return board.ConfirmPRHeadOpen(ctx, env, repo, number, head)
	}
}
