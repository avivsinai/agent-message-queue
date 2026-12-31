package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// teamNewBoardInit makes the board as amq-board sync --init does: the host
// identity, the board, then one sync pass that publishes the coordinator. It
// counts its calls.
func teamNewBoardInit(t *testing.T, hub board.Store, inits *int) func(context.Context) int {
	return func(ctx context.Context) int {
		*inits++
		host, err := boardHostID(ctx)
		if err != nil {
			t.Fatal(err)
		}
		store, err := board.NewStore(hub.BaseRoot, hub.BaseRootID, host)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Init(ctx); err != nil {
			t.Fatal(err)
		}
		publishHubCoordinatorSeat(t, store, "office", "coordinator")
		return 0
	}
}

// runTeamNewWithoutBoard runs the owner's team new on a hub queue whose whole
// extensions folder is gone, as on a new queue, with input on stdin. tty marks
// stdin and stdout as terminals. It returns the output, the board creations,
// the question that the run prints, and the error.
func runTeamNewWithoutBoard(t *testing.T, input string, noHost, yes, tty bool) (stdout string, inits int, question string, err error) {
	t.Helper()
	newTeamNewCommandFixture(t, "claude", "claude")
	hub := enterHubQueueForTest(t)
	if err := os.RemoveAll(filepath.Dir(hub.Dir)); err != nil {
		t.Fatal(err)
	}
	if noHost {
		if err := os.Remove(filepath.Join(os.Getenv("HOME"), ".amq", "board-host-id")); err != nil {
			t.Fatal(err)
		}
	}
	hooks := quietTeamNewHooks(t)
	hooks.init = teamNewBoardInit(t, hub, &inits)
	hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { return false, nil }
	if tty {
		hooks.tty = func(*teamNewInput, io.Writer) bool { return true }
	}
	options := teamNewOptions{repo: "alpha", coders: -1, mission: teamNewDefaultMission}
	if yes {
		options.yes, options.trust = true, "sha256:"+strings.Repeat("0", 64)
	}
	var out bytes.Buffer
	err = runTeamNewWithHooks(options, strings.NewReader(input), &out, resolveTeamNewPreviewContext(false), hooks)
	question = "No board in " + hub.BaseRoot + ". If this queue had a board, stop and restore " + hub.Dir + ". Press Enter to make a new board. "
	if _, statErr := os.Lstat(hub.Dir); inits == 0 && !os.IsNotExist(statErr) {
		t.Fatalf("a run that made no board left a board folder: %v", statErr)
	}
	return out.String(), inits, question, err
}

// Review finding on #3096: when the whole extensions folder, or the board of
// an older release, was gone, team new made an empty board and said "Board:
// created". No record shows that a queue never had a board, so the owner's
// run asks once before the preview. Enter makes the board, also on a computer
// with no board host identity.
func TestTeamNewOwnerRunAsksBeforeItMakesABoard(t *testing.T) {
	for name, noHost := range map[string]bool{"Enter": false, "Enter on a new computer": true} {
		t.Run(name, func(t *testing.T) {
			stdout, inits, question, err := runTeamNewWithoutBoard(t, "\n", noHost, false, true)
			if err != nil || inits != 1 || !strings.HasPrefix(stdout, question+"Board: created for ") ||
				!strings.Contains(stdout, "\nCoordinator: coordinator in session office;") || !strings.Contains(stdout, "\nDeclined:") {
				t.Fatalf("team new = %v, inits = %d, output:\n%s", err, inits, stdout)
			}
		})
	}
}

// Review finding on #3096: end of input or other text on the question makes
// no board, and --yes never asks. Each returns the missing-board error with
// its sync --init hint.
func TestTeamNewOwnerRunMakesNoBoardWithoutEnter(t *testing.T) {
	for _, test := range []struct {
		name, input string
		yes         bool
	}{
		{name: "end of input", input: ""},
		{name: "other text", input: "no\n"},
		{name: "--yes", input: "\n", yes: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			stdout, inits, question, err := runTeamNewWithoutBoard(t, test.input, false, test.yes, true)
			if test.yes {
				question = ""
			}
			if !errors.Is(err, board.ErrBoardDirectoryMissing) || err.Error() != board.ErrBoardDirectoryMissing.Error() || inits != 0 || stdout != question {
				t.Fatalf("team new = %v; inits = %d, stdout %q", err, inits, stdout)
			}
		})
	}
}

// The board question needs a terminal on stdin and stdout, as the Enter of
// the preview does. Enter from a pipe gets no question, makes no board, and
// returns the missing-board error.
func TestTeamNewOwnerRunAsksOnlyOnATerminal(t *testing.T) {
	stdout, inits, _, err := runTeamNewWithoutBoard(t, "\n", false, false, false)
	if !errors.Is(err, board.ErrBoardDirectoryMissing) || err.Error() != board.ErrBoardDirectoryMissing.Error() || inits != 0 || stdout != "" {
		t.Fatalf("team new = %v; inits = %d, stdout %q", err, inits, stdout)
	}
}

// Review finding on #3096: a queue with a board on a computer with no board
// host identity got the sync --init hint, and sync --init refuses that queue.
// The error of the owner's run and of each preview says where the board can be
// used.
func TestTeamNewBoardFromAnotherComputer(t *testing.T) {
	for _, test := range []struct {
		name    string
		options teamNewOptions
	}{
		{"owner run", teamNewOptions{}},
		{"dry run", teamNewOptions{dryRun: true}},
		{"plan", teamNewOptions{plan: true}},
		{"agent preview", teamNewOptions{dryRun: true, agentNotice: "Agent preview: no trust token."}},
	} {
		t.Run(test.name, func(t *testing.T) {
			newTeamNewCommandFixture(t, "claude", "claude")
			enterHubQueueForTest(t)
			hostID := filepath.Join(os.Getenv("HOME"), ".amq", "board-host-id")
			if err := os.Remove(hostID); err != nil {
				t.Fatal(err)
			}
			agent := test.options.agentNotice != ""
			if agent {
				t.Setenv("AM_ME", "coder")
			}
			options := test.options
			options.repo, options.coders, options.mission = "alpha", -1, teamNewDefaultMission
			var stdout bytes.Buffer
			err := runTeamNewWithHooks(options, strings.NewReader("\n"), &stdout, resolveTeamNewPreviewContext(agent), quietTeamNewHooks(t))
			want := "board host identity is unavailable; this board was made on another computer or with another AMQ home: use it there, or restore " + hostID
			if err == nil || err.Error() != want || stdout.Len() != 0 {
				t.Fatalf("team new = %v, want %q; stdout %q", err, want, stdout.String())
			}
		})
	}
}

// The owner's run brings the board up to date before the preview, so the
// preview sees a coordinator that started after the last sync. The owner runs
// no amq-board sync first.
func TestTeamNewOwnerRunRefreshesTheBoardBeforeThePreview(t *testing.T) {
	newTeamNewCommandFixture(t, "claude", "claude")
	hub := enterHubQueueForTest(t)
	hooks := quietTeamNewHooks(t)
	refreshes := 0
	hooks.refresh = func(context.Context) int {
		refreshes++
		publishHubCoordinatorSeat(t, hub, "office", "coordinator")
		return 0
	}
	hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { return false, nil }
	var stdout bytes.Buffer
	options := teamNewOptions{repo: "alpha", coders: -1, mission: teamNewDefaultMission}
	if err := runTeamNewWithHooks(options, strings.NewReader(""), &stdout, resolveTeamNewPreviewContext(false), hooks); err != nil {
		t.Fatalf("team new: %v\nstdout:\n%s", err, stdout.String())
	}
	if refreshes != 1 || !strings.Contains(stdout.String(), "\nCoordinator: coordinator in session office;") || !strings.Contains(stdout.String(), "\nDeclined:") {
		t.Fatalf("refreshes=%d output:\n%s", refreshes, stdout.String())
	}
}

// Issue #3200: a request right after the coordinator's start saved a plan
// with no coordinator route, or stopped on a stale board. The approval then
// refused the changed route. The request now brings the board up to date.
func TestTeamNewAgentRequestRefreshesTheBoardBeforeThePlan(t *testing.T) {
	newTeamNewCommandFixture(t, "claude", "claude")
	hub := enterHubQueueForTest(t)
	office := filepath.Join(hub.BaseRoot, "office")
	if err := fsq.EnsureRootDirs(office); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(office)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"AM_ROOT": office, "AM_ROOT_ID": identity, "AM_BASE_ROOT": hub.BaseRoot,
		"AM_BASE_ROOT_ID": hub.BaseRootID, "AM_SESSION": "office", "AM_ME": "coordinator"} {
		t.Setenv(name, value)
	}
	hooks := quietTeamNewHooks(t)
	hooks.now = time.Now
	hooks.refresh = func(context.Context) int {
		publishHubCoordinatorSeat(t, hub, "office", "coordinator")
		return 0
	}
	var stdout bytes.Buffer
	options := teamNewOptions{repo: "alpha", coders: -1, mission: teamNewDefaultMission, request: true, agentNotice: "Agent request: no trust token."}
	if err := runTeamNewWithHooks(options, strings.NewReader(""), &stdout, resolveTeamNewPreviewContext(true), hooks); err != nil {
		t.Fatalf("team request: %v\n%s", err, stdout.String())
	}
	if !strings.Contains(stdout.String(), "\nCoordinator: coordinator in session office;") || !strings.Contains(stdout.String(), " saved; expires ") {
		t.Fatalf("team request output:\n%s", stdout.String())
	}
}

// A preview writes no board: --dry-run, --plan and an agent preview on a
// queue with no board, on a computer with no board host identity, ask
// nothing, run no board creation and no board sync, and leave no board
// folder and no host identity, also on a terminal. The agent notice keeps the
// board as it is also without --dry-run, and so does an agent request. The
// error names the folder and the command for the owner.
func TestTeamNewPreviewsWriteNoBoard(t *testing.T) {
	notice := "Agent preview: no trust token."
	for _, test := range []struct {
		name    string
		options teamNewOptions
	}{
		{"dry run", teamNewOptions{dryRun: true}},
		{"plan", teamNewOptions{plan: true}},
		{"agent preview", teamNewOptions{dryRun: true, agentNotice: notice}},
		{"agent notice alone", teamNewOptions{agentNotice: notice}},
		{"agent request", teamNewOptions{request: true, agentNotice: notice}},
	} {
		t.Run(test.name, func(t *testing.T) {
			newTeamNewCommandFixture(t, "claude", "claude")
			hub := enterHubQueueForTest(t)
			hostID := filepath.Join(os.Getenv("HOME"), ".amq", "board-host-id")
			for _, path := range []string{hub.Dir, hostID} {
				if err := os.RemoveAll(path); err != nil {
					t.Fatal(err)
				}
			}
			agent := test.options.agentNotice != ""
			if agent {
				t.Setenv("AM_ME", "coder")
			}
			hooks := quietTeamNewHooks(t)
			hooks.tty = func(*teamNewInput, io.Writer) bool { return true }
			inits, refreshes := 0, 0
			hooks.init = func(context.Context) int { inits++; return 0 }
			hooks.refresh = func(context.Context) int { refreshes++; return 0 }
			options := test.options
			options.repo, options.coders, options.mission = "alpha", -1, teamNewDefaultMission
			var stdout bytes.Buffer
			err := runTeamNewWithHooks(options, strings.NewReader(""), &stdout, resolveTeamNewPreviewContext(agent), hooks)
			want := "this computer has no board; the owner runs amq-board sync --init in '" + filepath.Dir(hub.BaseRoot) + "', in a terminal that runs no agent; then run team new again"
			if err == nil || err.Error() != want || inits != 0 || refreshes != 0 || strings.Contains(stdout.String(), "No board in") {
				t.Fatalf("preview on a queue with no board = %v; board creations %d, syncs %d\nstdout:\n%s", err, inits, refreshes, stdout.String())
			}
			for _, path := range []string{hub.Dir, hostID} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("the preview wrote %s (%v)", path, err)
				}
			}
		})
	}
}

// answerReader gives one Enter and keeps the time when it was read.
type answerReader struct {
	at time.Time
}

func (r *answerReader) Read(p []byte) (int, error) {
	if !r.at.IsZero() {
		return 0, io.EOF
	}
	r.at = time.Now()
	return copy(p, "\n"), nil
}

// Review finding on #3096: the time limit of the board creation started
// before the question, so a long look for a backup before Enter left the
// creation too little time. The limit now starts after the answer.
func TestTeamNewBoardCreationTimeStartsAfterTheAnswer(t *testing.T) {
	newTeamNewCommandFixture(t, "claude", "claude")
	hub := enterHubQueueForTest(t)
	if err := os.RemoveAll(filepath.Dir(hub.Dir)); err != nil {
		t.Fatal(err)
	}
	hooks := quietTeamNewHooks(t)
	hooks.tty = func(*teamNewInput, io.Writer) bool { return true }
	hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { return false, nil }
	inits := 0
	create := teamNewBoardInit(t, hub, &inits)
	var deadline time.Time
	hooks.init = func(ctx context.Context) int {
		deadline, _ = ctx.Deadline()
		return create(ctx)
	}
	answer := &answerReader{}
	options := teamNewOptions{repo: "alpha", coders: -1, mission: teamNewDefaultMission}
	if err := runTeamNewWithHooks(options, answer, io.Discard, resolveTeamNewPreviewContext(false), hooks); err != nil {
		t.Fatal(err)
	}
	if inits != 1 || answer.at.IsZero() || deadline.Before(answer.at.Add(teamNewCreationTimeout)) {
		t.Fatalf("board creations %d; answer at %v, creation deadline %v, want at least %v after the answer", inits, answer.at, deadline, teamNewCreationTimeout)
	}
}
