package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestBoardQuerySubcommandsEmitJSON(t *testing.T) {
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
			Results: []board.NamedResult{{
				Name:   "amq",
				Result: board.Result{Status: board.StatusOK, ObservedAt: now, AMQ: &board.AMQContext{}},
			}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	var capOut bytes.Buffer
	if code := runWithIO([]string{"query", "reviewer-capacity", "--root", base}, nil, &capOut); code != 0 {
		t.Fatalf("query reviewer-capacity exit = %d", code)
	}
	var capResp boardcontract.ReviewerCapacityResponse
	if err := json.Unmarshal(capOut.Bytes(), &capResp); err != nil {
		t.Fatalf("decode reviewer-capacity: %v (%s)", err, capOut.String())
	}
	if capResp.Stale || !capResp.AMQReady {
		t.Fatalf("reviewer-capacity = %+v, want fresh and AMQReady", capResp)
	}

	var settledOut bytes.Buffer
	if code := runWithIO([]string{"query", "stale-settled", "--root", base, "--me", "lead", "--target-root", base, "--dry-run"}, nil, &settledOut); code != 0 {
		t.Fatalf("query stale-settled exit = %d", code)
	}
	var settledResp boardcontract.StaleSettledResponse
	if err := json.Unmarshal(settledOut.Bytes(), &settledResp); err != nil {
		t.Fatalf("decode stale-settled: %v (%s)", err, settledOut.String())
	}

	var modelsOut bytes.Buffer
	if code := runWithIO([]string{"query", "review-models", "--root", base}, bytes.NewBufferString("[]"), &modelsOut); code != 0 {
		t.Fatalf("query review-models exit = %d", code)
	}
	var modelsResp boardcontract.ReviewModelsResponse
	if err := json.Unmarshal(modelsOut.Bytes(), &modelsResp); err != nil {
		t.Fatalf("decode review-models: %v (%s)", err, modelsOut.String())
	}
	if !modelsResp.AMQComplete {
		t.Fatalf("review-models = %+v, want AMQComplete", modelsResp)
	}
}
