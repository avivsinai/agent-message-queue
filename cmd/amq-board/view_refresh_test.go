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
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

const viewRefreshHost = "0123456789abcdef0123456789abcdef"

type viewRefreshFixture struct {
	projectID string
	store     board.Store
	cfg       board.Config
	state     board.Snapshot
	model     board.Model
}

func newViewRefreshFixture(t *testing.T, stale, failed bool) viewRefreshFixture {
	t.Helper()
	testenv.ClearSessionRouting()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMQ_NO_UPDATE_CHECK", "1")
	project := t.TempDir()
	base := filepath.Join(project, ".agent-mail")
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
	if err := os.WriteFile(filepath.Join(amqDir, "board-host-id"), []byte(viewRefreshHost), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, viewRefreshHost)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cfg := board.DefaultConfig()
	if stale {
		cfg.LivenessWindow = time.Nanosecond
	}
	now := time.Now().UTC()
	history := board.Result{Status: board.StatusOK, ObservedAt: now}
	if failed {
		history.Status = board.StatusDegraded
		history.ReadFailed = true
		history.Detail = "usage collector failed"
	}
	state, err := store.PublishPass(t.Context(), board.Acquisition{ProjectID: initial.ProjectID, Input: board.Input{
		Now: now, Config: cfg,
		Results: []board.NamedResult{
			{Name: "amq", Result: board.Result{Status: board.StatusOK, ObservedAt: now, AMQ: &board.AMQContext{BaseRoot: base}}},
			{Name: "amq-history", Result: history},
		},
	}}, board.Snapshot{}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	model := state.ProjectSummary(cfg, time.Now().UTC(), "test", store.Freshness())
	return viewRefreshFixture{projectID: initial.ProjectID, store: store, cfg: cfg, state: state, model: model}
}

// The happy path uses a publication that the watch completed between the
// view's first read and its refresh read-back.
func TestRequestedViewRefreshReadsNewPublication(t *testing.T) {
	f := newViewRefreshFixture(t, false, false)
	now := time.Now().UTC().Add(time.Second)
	updated, err := f.store.PublishPass(t.Context(), board.Acquisition{ProjectID: f.projectID, Input: board.Input{
		Now: now, Config: f.cfg,
		Results: []board.NamedResult{
			{Name: "amq", Result: board.Result{Status: board.StatusOK, ObservedAt: now, AMQ: &board.AMQContext{BaseRoot: f.store.BaseRoot}, Roster: []board.RosterEntry{{Session: "s1", Handle: "worker", ValidHandle: true, Counted: true}}}},
			{Name: "amq-history", Result: board.Result{Status: board.StatusOK, ObservedAt: now}},
		},
	}}, f.state, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if updated.Generation == f.state.Generation {
		t.Fatal("the fixture did not publish a new generation")
	}
	f.model.Stale = true
	_, got := refreshRequestedView(t.Context(), f.store, f.cfg, f.state, f.model, serviceState{State: "current", Running: true}, nil, nil)
	if got.Stale || got.Generation != updated.Generation || got.Refresh != nil {
		t.Fatalf("refreshed model: generation=%d stale=%v refresh=%+v, want generation %d", got.Generation, got.Stale, got.Refresh, updated.Generation)
	}
}

// Regression for agent-message-queue-amhhc: cost and models displayed old
// figures without a useful cause even when no publisher could answer them.
func TestStaleViewRefreshNamesCauseAndRepair(t *testing.T) {
	t.Run("not installed text and JSON", func(t *testing.T) {
		f := newViewRefreshFixture(t, true, false)
		_, got := refreshRequestedView(t.Context(), f.store, f.cfg, f.state, f.model, serviceState{State: "missing"}, nil, nil)
		text := board.StalenessText(got)
		if !strings.Contains(text, "Refresh: the board service is not installed. Run amq-board service install.") {
			t.Fatalf("stale text=%q", text)
		}
		for _, view := range []string{"cost", "models"} {
			var output bytes.Buffer
			if err := writeSelection(t.Context(), &output, f.state, got, view, "", true); err != nil {
				t.Fatal(err)
			}
			var fields struct {
				Refresh *board.PublicationRefresh `json:"refresh"`
			}
			if err := json.Unmarshal(output.Bytes(), &fields); err != nil || fields.Refresh == nil || fields.Refresh.State != "service_not_installed" || fields.Refresh.Repair != "amq-board service install" {
				t.Fatalf("--view %s --json refresh=%+v error=%v output:\n%s", view, fields.Refresh, err, output.String())
			}
		}
	})

	t.Run("stopped", func(t *testing.T) {
		f := newViewRefreshFixture(t, true, false)
		_, got := refreshRequestedView(t.Context(), f.store, f.cfg, f.state, f.model, serviceState{State: "current", Running: false}, nil, nil)
		if got.Refresh == nil || got.Refresh.State != "service_stopped" || !strings.Contains(board.StalenessText(got), "Run amq-board service restart.") {
			t.Fatalf("stopped refresh=%+v text=%q", got.Refresh, board.StalenessText(got))
		}
	})

	t.Run("last pass failed", func(t *testing.T) {
		f := newViewRefreshFixture(t, true, true)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, got := refreshRequestedView(ctx, f.store, f.cfg, f.state, f.model, serviceState{State: "current", Running: true}, nil, nil)
		if got.Refresh == nil || got.Refresh.State != "last_pass_failed" || !strings.Contains(got.Refresh.Reason, "amq-history: usage collector failed") {
			t.Fatalf("failed-pass refresh=%+v", got.Refresh)
		}
		text := board.StalenessText(got)
		if !strings.Contains(text, "the last board pass failed: amq-history: usage collector failed. Run amq-board sync.") {
			t.Fatalf("failed-pass text=%q", text)
		}
	})
}
