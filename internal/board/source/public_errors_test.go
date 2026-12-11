package source_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

type publicErrorRunner func([]string) ([]byte, error)

func (f publicErrorRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	return f(argv)
}

func (f publicErrorRunner) RunLimited(_ context.Context, _ string, argv []string, _ int) ([]byte, error) {
	return f(argv)
}

func requirePublicSourceDetail(t *testing.T, name string, result board.Result, want, private string) {
	t.Helper()
	if result.Detail != want {
		t.Fatalf("public detail = %q, want %q", result.Detail, want)
	}
	now := time.Now()
	result.ObservedAt = now
	model := board.Snapshot{Input: board.Input{Results: []board.NamedResult{{Name: name, Result: result}}}}.Project(board.DefaultConfig(), now, "test")
	model.PublishedAt = now
	modelJSON, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	paneJSON, err := board.PaneJSON(model)
	if err != nil {
		t.Fatal(err)
	}
	problems, _ := board.Check(model, board.DefaultConfig(), now)
	checkJSON, err := json.Marshal(problems)
	if err != nil {
		t.Fatal(err)
	}
	for face, data := range map[string][]byte{"model.json": modelJSON, "pane.json": paneJSON, "check": checkJSON} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("%s does not carry the fixed reason %q", face, want)
		}
		if bytes.Contains(data, []byte(private)) {
			t.Errorf("%s exposes private path %q", face, private)
		}
	}
}

func TestBeadsErrorsUseFixedPublicReasons(t *testing.T) {
	const private = "/private/project"
	t.Run("identity command", func(t *testing.T) {
		result := (source.Beads{}).Read(context.Background(), board.Env{Now: time.Now, Run: publicErrorRunner(func([]string) ([]byte, error) {
			return nil, errors.New("no beads database found in " + private + "/.beads/beads.db")
		})})
		requirePublicSourceDetail(t, "beads", result, "beads backend identity unavailable", private)
	})
	t.Run("identity filesystem", func(t *testing.T) {
		result := (source.Beads{}).Read(context.Background(), board.Env{Now: time.Now, Run: publicErrorRunner(func(argv []string) ([]byte, error) {
			return fmt.Appendf(nil, `{"database_path":%q}`, private+"/.beads/beads.db"), nil
		})})
		requirePublicSourceDetail(t, "beads", result, "beads backend identity unavailable", private)
	})
	t.Run("list command", func(t *testing.T) {
		db := filepath.Join(t.TempDir(), "beads.db")
		if err := os.WriteFile(db, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		result := (source.Beads{}).Read(context.Background(), board.Env{Now: time.Now, Run: publicErrorRunner(func(argv []string) ([]byte, error) {
			switch strings.Join(argv, " ") {
			case "bd --readonly --sandbox info --json":
				return fmt.Appendf(nil, `{"database_path":%q}`, db), nil
			case "bd --readonly --sandbox list --json --all --limit 0":
				return nil, errors.New("lstat " + private + ": permission denied")
			default:
				return nil, errors.New("unexpected command")
			}
		})})
		requirePublicSourceDetail(t, "beads", result, "bd list failed", private)
	})
}

func TestAMQErrorsUseFixedPublicReasons(t *testing.T) {
	const private = "/private/project/.agent-mail"
	t.Run("environment", func(t *testing.T) {
		result := (source.AMQ{}).Read(context.Background(), board.Env{Now: time.Now, Run: publicErrorRunner(func([]string) ([]byte, error) {
			return nil, errors.New("base root not found at " + private)
		})})
		requirePublicSourceDetail(t, "amq", result, "env failed; session list failed", private)
	})
	t.Run("open requests", func(t *testing.T) {
		capture := source.AMQCapture{Env: []byte("{}"), SessionList: []byte(`{"sessions":[]}`), Who: []byte("[]"), ThreadOpen: []byte(`{"schema":"amq/thread-open/v1"}`), ThreadErr: errors.New("base root not found at " + private)}
		requirePublicSourceDetail(t, "amq", source.BuildAMQ(capture), "thread open failed", private)
	})
}
