package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestBoardQuerySubcommandsEmitVersionedJSON(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	base := filepath.Join(t.TempDir(), "queue")
	if err := fsq.EnsureRootDirs(base); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "meta", "config.json"), []byte(`{"agents":["lead"],"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	amqDir, err := amqhome.EnsureDir()
	if err != nil {
		t.Fatal(err)
	}
	const hostID = "0123456789abcdef0123456789abcdef"
	if err := os.WriteFile(filepath.Join(amqDir, "board-host-id"), []byte(hostID), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, hostID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	initial, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CommitState(t.Context(), board.Acquisition{
		ProjectID: initial.ProjectID,
		Input: board.Input{
			Now: now,
			Results: []board.NamedResult{
				{
					Name: "amq",
					Result: board.Result{Status: board.StatusOK, ObservedAt: now, AMQ: &board.AMQContext{
						BaseRoot: base,
						Sessions: []board.SessionInfo{{Name: "hub", Path: filepath.Join(base, "hub")}},
					}, Roster: []board.RosterEntry{{Session: "hub", Handle: "coordinator", Role: "coordinator", ValidHandle: true}}},
				},
				{Name: "amq-history", Result: board.Result{Status: board.StatusOK, ObservedAt: now}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	var coordinatorOut bytes.Buffer
	if code := runWithIO(boardcontract.CoordinatorArgv(base, identity), nil, &coordinatorOut); code != 0 {
		t.Fatalf("query coordinator exit = %d", code)
	}
	var coordinatorResp boardcontract.CoordinatorResponse
	if err := json.Unmarshal(coordinatorOut.Bytes(), &coordinatorResp); err != nil {
		t.Fatalf("decode coordinator: %v (%s)", err, coordinatorOut.String())
	}
	wantCoordinator := boardcontract.TeamCoordinator{Session: "hub", Handle: "coordinator"}
	if coordinatorResp.Schema != boardcontract.QuerySchemaV1 || coordinatorResp.Coordinator != wantCoordinator {
		t.Fatalf("coordinator = %+v, want schema %q and route %+v", coordinatorResp, boardcontract.QuerySchemaV1, wantCoordinator)
	}

	var capOut bytes.Buffer
	if code := runWithIO(boardcontract.ReviewerCapacityArgv(base, identity), nil, &capOut); code != 0 {
		t.Fatalf("query reviewer-capacity exit = %d", code)
	}
	var capResp boardcontract.ReviewerCapacityResponse
	if err := json.Unmarshal(capOut.Bytes(), &capResp); err != nil {
		t.Fatalf("decode reviewer-capacity: %v (%s)", err, capOut.String())
	}
	if capResp.Schema != boardcontract.QuerySchemaV1 || capResp.Stale || !capResp.AMQReady {
		t.Fatalf("reviewer-capacity = %+v, want schema %q fresh AMQReady", capResp, boardcontract.QuerySchemaV1)
	}

	var settledOut bytes.Buffer
	if code := runWithIO(boardcontract.StaleSettledArgv(base, identity, "lead", "", base, nil, true), nil, &settledOut); code != 0 {
		t.Fatalf("query stale-settled exit = %d", code)
	}
	var settledResp boardcontract.StaleSettledResponse
	if err := json.Unmarshal(settledOut.Bytes(), &settledResp); err != nil {
		t.Fatalf("decode stale-settled: %v (%s)", err, settledOut.String())
	}
	if settledResp.Schema != boardcontract.QuerySchemaV1 {
		t.Fatalf("stale-settled schema = %q, want %q", settledResp.Schema, boardcontract.QuerySchemaV1)
	}

	var modelsOut bytes.Buffer
	if code := runWithIO(boardcontract.ReviewModelsArgv(base, identity), bytes.NewBufferString("[]"), &modelsOut); code != 0 {
		t.Fatalf("query review-models exit = %d", code)
	}
	var modelsResp boardcontract.ReviewModelsResponse
	if err := json.Unmarshal(modelsOut.Bytes(), &modelsResp); err != nil {
		t.Fatalf("decode review-models: %v (%s)", err, modelsOut.String())
	}
	if modelsResp.Schema != boardcontract.QuerySchemaV1 || !modelsResp.AMQComplete {
		t.Fatalf("review-models = %+v, want schema %q AMQComplete", modelsResp, boardcontract.QuerySchemaV1)
	}

	// Root identity mismatch must fail closed without leaking the local path.
	var mismatchOut, mismatchErr bytes.Buffer
	if code := runBoardQueryIO(boardcontract.ReviewerCapacityArgv(base, "wrong-identity")[1:], nil, &mismatchOut, &mismatchErr); code == 0 {
		t.Fatalf("query reviewer-capacity accepted wrong identity: %s", mismatchOut.String())
	} else if bytes.Contains(mismatchErr.Bytes(), []byte(base)) {
		t.Fatalf("identity mismatch leaked root path %q in stderr %q", base, mismatchErr.String())
	}

	// Oversized or malformed stdin returns exitGeneral (1), not exitUsage (2).
	for _, tc := range []struct {
		name    string
		input   []byte
		wantErr string
	}{
		{name: "oversized", input: append(append([]byte("["), bytes.Repeat([]byte(" "), maxBoardQueryStdin)...), ']'), wantErr: "exceeds"},
		{name: "malformed", input: []byte("{not-json"), wantErr: "invalid JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var outBuf, errBuf bytes.Buffer
			code := runBoardQueryIO(boardcontract.ReviewModelsArgv(base, identity)[1:], bytes.NewReader(tc.input), &outBuf, &errBuf)
			if code != exitGeneral || !bytes.Contains(errBuf.Bytes(), []byte(tc.wantErr)) {
				t.Fatalf("query review-models (%s) exit = %d, stderr = %q, want exit %d containing %q", tc.name, code, errBuf.String(), exitGeneral, tc.wantErr)
			}
		})
	}

	// Uninitialized board must preserve the exact "sync --init" remedy without leaking paths.
	t.Run("uninitialized_board_remedy", func(t *testing.T) {
		uninitBase := filepath.Join(t.TempDir(), "uninit-queue")
		if err := fsq.EnsureRootDirs(uninitBase); err != nil {
			t.Fatal(err)
		}
		uninitID, err := fsq.StableTreeIdentity(uninitBase)
		if err != nil {
			t.Fatal(err)
		}
		var outBuf, errBuf bytes.Buffer
		code := runBoardQueryIO(boardcontract.StaleSettledArgv(uninitBase, uninitID, "lead", "", uninitBase, nil, false)[1:], nil, &outBuf, &errBuf)
		if code != exitGeneral || !strings.Contains(errBuf.String(), "sync --init") {
			t.Fatalf("uninitialized stale-settled exit=%d stderr=%q, want exit %d containing sync --init", code, errBuf.String(), exitGeneral)
		}
		for _, leaked := range []string{uninitBase, home} {
			if strings.Contains(errBuf.String(), leaked) {
				t.Fatalf("uninitialized error leaked path %q in %q", leaked, errBuf.String())
			}
		}
	})

	// Expired deadline preserves the store's "run the command again" text and maps to exit 4 across all four query subcommands.
	t.Run("deadline_exits_timeout", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			args  []string
			stdin string
		}{
			{name: "coordinator", args: boardcontract.CoordinatorArgv(base, identity)[1:]},
			{name: "review-models", args: boardcontract.ReviewModelsArgv(base, identity)[1:], stdin: "[]"},
			{name: "reviewer-capacity", args: boardcontract.ReviewerCapacityArgv(base, identity)[1:]},
			{name: "stale-settled", args: boardcontract.StaleSettledArgv(base, identity, "lead", "", base, nil, false)[1:]},
		} {
			t.Run(tc.name, func(t *testing.T) {
				expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
				defer cancel()
				var outBuf, errBuf bytes.Buffer
				code := runBoardQueryContext(expired, tc.args, strings.NewReader(tc.stdin), &outBuf, &errBuf)
				if code != exitcode.ExitTimeout || !strings.Contains(errBuf.String(), "run the command again") {
					t.Fatalf("query %s expired exit=%d stderr=%q, want exit %d with 'run the command again'", tc.name, code, errBuf.String(), exitcode.ExitTimeout)
				}
			})
		}
	})

	// Invalid board config reports scrubbed file/key warnings without leaking the home directory.
	t.Run("invalid_config_preserves_warnings_without_dir", func(t *testing.T) {
		cfgPath := filepath.Join(amqDir, board.ConfigFile)
		if err := os.WriteFile(cfgPath, []byte(`{"stale_after":"not-a-duration"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(cfgPath) })
		for _, tc := range []struct {
			name string
			args []string
		}{
			{name: "reviewer-capacity", args: boardcontract.ReviewerCapacityArgv(base, identity)[1:]},
			{name: "stale-settled", args: boardcontract.StaleSettledArgv(base, identity, "lead", "", base, nil, false)[1:]},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var outBuf, errBuf bytes.Buffer
				code := runBoardQueryIO(tc.args, nil, &outBuf, &errBuf)
				if code != exitGeneral || !strings.Contains(errBuf.String(), board.ConfigFile+":") || !strings.Contains(errBuf.String(), "stale_after") {
					t.Fatalf("invalid config (%s) exit=%d stderr=%q, want %s warning naming stale_after", tc.name, code, errBuf.String(), board.ConfigFile)
				}
				if strings.Contains(errBuf.String(), home) {
					t.Fatalf("invalid config (%s) warning leaked home dir %q in %q", tc.name, home, errBuf.String())
				}
			})
		}
	})
}
