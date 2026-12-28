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

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// On a queue that never had a board, the owner's run makes the board before
// the preview and says so: amq-board sync --init is not a separate step. A
// computer with no board host identity gets one in the same step. A queue
// with a sign of an earlier board stops, and the error names the sign, also
// on a computer with no board host identity. Only a board folder that still
// exists keeps the host identity error, because sync --init refuses it.
func TestTeamNewOwnerRunMakesTheBoardOfANewQueue(t *testing.T) {
	for _, test := range []struct {
		name                      string
		noHost, marker, keepBoard bool
	}{
		{"new queue", false, false, false},
		{"new computer", true, false, false},
		{"lost board", false, true, false},
		{"lost board on a new computer", true, true, false},
		{"board on a new computer", true, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			newTeamNewCommandFixture(t, "claude", "claude")
			hub := enterHubQueueForTest(t)
			marker := filepath.Join(hub.BaseRoot, "extensions", board.BoardMarkerFile)
			if !test.keepBoard {
				if err := os.RemoveAll(hub.Dir); err != nil {
					t.Fatal(err)
				}
			}
			if !test.marker {
				if err := os.RemoveAll(marker); err != nil {
					t.Fatal(err)
				}
			}
			if test.noHost {
				if err := os.Remove(filepath.Join(os.Getenv("HOME"), ".amq", "board-host-id")); err != nil {
					t.Fatal(err)
				}
			}
			hooks := quietTeamNewHooks(t)
			inits := 0
			// As amq-board sync --init does: the host identity, the board,
			// then one sync pass that publishes the coordinator.
			hooks.init = func(ctx context.Context) int {
				inits++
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
			hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { return false, nil }
			var stdout bytes.Buffer
			options := teamNewOptions{repo: "alpha", coders: -1, mission: teamNewDefaultMission}
			err := runTeamNewWithHooks(options, strings.NewReader(""), &stdout, resolveTeamNewPreviewContext(false), hooks)
			if test.keepBoard {
				if want := errBoardHostIDMissing.Error() + "; this queue had a board: " + hub.Dir; err == nil || err.Error() != want || inits != 0 || stdout.Len() != 0 {
					t.Fatalf("team new = %v, want %q; inits = %d, stdout %q", err, want, inits, stdout.String())
				}
				return
			}
			if test.marker {
				// The error names the sign, and has no sync --init hint: --init
				// would make an empty board in place of the lost one.
				if want := "board directory missing; recovery required; this queue had a board: " + marker; err == nil || err.Error() != want ||
					!errors.Is(err, board.ErrBoardDirectoryMissing) || inits != 0 || stdout.Len() != 0 {
					t.Fatalf("team new = %v, want %q; inits = %d, stdout %q", err, want, inits, stdout.String())
				}
				return
			}
			if err != nil || inits != 1 || !strings.HasPrefix(stdout.String(), "Board: created for "+hub.BaseRoot+"\nAction: ") ||
				!strings.Contains(stdout.String(), "\nCoordinator: coordinator in session office;") || !strings.Contains(stdout.String(), "\nDeclined:") {
				t.Fatalf("team new = %v, inits = %d, output:\n%s", err, inits, stdout.String())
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

// A queue with a sign of an earlier board keeps a lost board lost: the
// owner's run stops with the recovery error and makes no board.
func TestTeamNewOwnerRunStopsOnALostBoard(t *testing.T) {
	for _, test := range []struct {
		name, sign string // sign is a folder below the hub queue
		want       string
	}{
		{"board marker", "extensions/board.created", "board directory missing; recovery required"},
		{"Team records", "extensions/amq-team", "board directory missing; recovery required"},
		{"team session", "alpha/extensions/teams", "board directory missing; recovery required"},
		{"unsafe board folder", "extensions/board", "board directory missing or unsafe; recovery required"},
	} {
		t.Run(test.name, func(t *testing.T) {
			newTeamNewCommandFixture(t, "claude", "claude")
			hub := enterHubQueueForTest(t)
			if err := os.RemoveAll(hub.Dir); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(hub.BaseRoot, "extensions", "board.created")); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			sign := filepath.Join(hub.BaseRoot, filepath.FromSlash(test.sign))
			if test.sign == "extensions/board" {
				if err := os.Symlink(t.TempDir(), sign); err != nil {
					t.Fatal(err)
				}
			} else if err := os.MkdirAll(sign, 0o700); err != nil {
				t.Fatal(err)
			}
			var stdout bytes.Buffer
			options := teamNewOptions{repo: "alpha", coders: -1, mission: teamNewDefaultMission}
			err := runTeamNewWithHooks(options, strings.NewReader("\n"), &stdout, resolveTeamNewPreviewContext(false), quietTeamNewHooks(t))
			if err == nil || !strings.HasPrefix(err.Error(), test.want) || stdout.Len() != 0 {
				t.Fatalf("team new = %v, want the prefix %q; stdout %q", err, test.want, stdout.String())
			}
			if info, err := os.Lstat(hub.Dir); test.sign != "extensions/board" && !os.IsNotExist(err) || test.sign == "extensions/board" && (err != nil || info.Mode()&os.ModeSymlink == 0) {
				t.Fatalf("board folder after the run: %v, %v", info, err)
			}
		})
	}
}

// A preview writes no board: --dry-run, --plan and an agent preview on a
// queue that never had a board, on a computer with no board host identity,
// run no board creation and no board sync, and leave no board folder, no
// board marker and no host identity.
func TestTeamNewPreviewsWriteNoBoard(t *testing.T) {
	notice := "Agent preview: no trust token."
	for _, test := range []struct {
		name    string
		options teamNewOptions
	}{
		{"dry run", teamNewOptions{dryRun: true}},
		{"plan", teamNewOptions{plan: true}},
		{"agent preview", teamNewOptions{dryRun: true, agentNotice: notice}},
	} {
		t.Run(test.name, func(t *testing.T) {
			newTeamNewCommandFixture(t, "claude", "claude")
			hub := enterHubQueueForTest(t)
			hostID := filepath.Join(os.Getenv("HOME"), ".amq", "board-host-id")
			marker := filepath.Join(hub.BaseRoot, "extensions", "board.created")
			for _, path := range []string{hub.Dir, marker, hostID} {
				if err := os.RemoveAll(path); err != nil {
					t.Fatal(err)
				}
			}
			agent := test.options.agentNotice != ""
			if agent {
				t.Setenv("AM_ME", "coder")
			}
			hooks := quietTeamNewHooks(t)
			inits, refreshes := 0, 0
			hooks.init = func(context.Context) int { inits++; return 0 }
			hooks.refresh = func(context.Context) int { refreshes++; return 0 }
			options := test.options
			options.repo, options.coders, options.mission = "alpha", -1, teamNewDefaultMission
			var stdout bytes.Buffer
			err := runTeamNewWithHooks(options, strings.NewReader(""), &stdout, resolveTeamNewPreviewContext(agent), hooks)
			if err == nil || inits != 0 || refreshes != 0 {
				t.Fatalf("preview on a queue with no board = %v; board creations %d, syncs %d\nstdout:\n%s", err, inits, refreshes, stdout.String())
			}
			for _, path := range []string{hub.Dir, marker, hostID} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("the preview wrote %s (%v)", path, err)
				}
			}
		})
	}
}
