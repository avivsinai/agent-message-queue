package source_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

type publicErrorCache struct{ err error }

func (publicErrorCache) Get(source.CacheKey, time.Time, time.Duration) ([]byte, time.Time, bool) {
	return nil, time.Time{}, false
}
func (publicErrorCache) Last(source.CacheKey) ([]byte, time.Time, bool) {
	return nil, time.Time{}, false
}
func (c publicErrorCache) Put(source.CacheKey, time.Time, []byte) error { return c.err }
func (publicErrorCache) Locked(_ source.CacheKey, _ func() bool, fn func() error) error {
	return fn()
}

type publicErrorRunner func([]string) ([]byte, error)

func (f publicErrorRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	return f(argv)
}

func (f publicErrorRunner) RunLimited(_ context.Context, _ string, argv []string, _ int) ([]byte, error) {
	return f(argv)
}

func requirePublicSourceDetail(t *testing.T, name string, result board.Result, want, private string) {
	t.Helper()
	checkPublicSourceDetail(t, name, result, want, private, true)
}

func requirePublicSourcePrivacy(t *testing.T, name string, result board.Result, want, private string) {
	t.Helper()
	checkPublicSourceDetail(t, name, result, want, private, false)
}

func checkPublicSourceDetail(t *testing.T, name string, result board.Result, want, private string, everywhere bool) {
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
		if everywhere && !bytes.Contains(data, []byte(want)) {
			t.Errorf("%s does not carry the fixed reason %q", face, want)
		}
		if bytes.Contains(data, []byte(private)) {
			t.Errorf("%s exposes private path %q", face, private)
		}
	}
}

func TestHistoryErrorsUseFixedPublicReasons(t *testing.T) {
	const private = "/private/project/.agent-mail"
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	result, _, _, _ := source.ReadHistory(context.Background(), board.Env{Now: time.Now, Run: publicErrorRunner(func([]string) ([]byte, error) {
		return nil, errors.New("root not found at " + private)
	})}, "/base", nil, nil)
	if result.Coverage.Detail != "history enumeration failed (exit 1)" {
		t.Fatalf("history coverage changed: %q", result.Coverage.Detail)
	}
	if strings.Contains(logs.String(), private) || !strings.Contains(logs.String(), "history enumeration failed") {
		t.Fatalf("history log exposes a raw error: %q", logs.String())
	}
}

func TestExternalErrorsUseFixedPublicReasons(t *testing.T) {
	const private = "/private/project/provider.json"
	result := (source.External{}).Build(nil, errors.New("open "+private+": permission denied"), time.Now())
	requirePublicSourceDetail(t, "ext:demo", result, "provider failed", private)
}

func TestGitHubErrorsUseFixedPublicReasons(t *testing.T) {
	const private = "/private/project/cache.json"
	t.Run("query", func(t *testing.T) {
		result := (source.GitHub{}).Build(nil, []string{"octo-org/demo"}, time.Now(), errors.New("open "+private+": permission denied"))
		requirePublicSourceDetail(t, "github", result, "gh api graphql failed", private)
	})
	t.Run("cache write", func(t *testing.T) {
		g := source.GitHub{Repos: []string{"octo-org/demo"}, Account: "octo-owner", Cache: publicErrorCache{err: errors.New("open " + private + ": permission denied")}}
		result := g.Read(context.Background(), board.Env{Now: time.Now, Run: publicErrorRunner(func(argv []string) ([]byte, error) {
			if argv[0] == "gh" {
				return []byte(`{"data":{"viewer":{"login":"octo-owner"},"r0":{}}}`), nil
			}
			return nil, errors.New("no origin")
		})})
		requirePublicSourcePrivacy(t, "github", result, "cache not written", private)
	})
}

func TestBeadsErrorsUseFixedPublicReasons(t *testing.T) {
	const private = "/private/project"
	t.Run("identity command", func(t *testing.T) {
		result := (source.Beads{}).Read(context.Background(), board.Env{Now: time.Now, Run: publicErrorRunner(func([]string) ([]byte, error) {
			return nil, errors.New("no beads database found in " + private + "/.beads/beads.db")
		})})
		requirePublicSourceDetail(t, "beads", result, "beads backend command failed", private)
	})
	t.Run("identity payload", func(t *testing.T) {
		result := (source.Beads{}).Read(context.Background(), board.Env{Now: time.Now, Run: publicErrorRunner(func([]string) ([]byte, error) {
			return []byte(`{}`), nil
		})})
		requirePublicSourceDetail(t, "beads", result, "beads backend identity unreadable", private)
	})
	t.Run("identity filesystem", func(t *testing.T) {
		result := (source.Beads{}).Read(context.Background(), board.Env{Now: time.Now, Run: publicErrorRunner(func(argv []string) ([]byte, error) {
			return fmt.Appendf(nil, `{"database_path":%q}`, private+"/.beads/beads.db"), nil
		})})
		requirePublicSourceDetail(t, "beads", result, "beads backend path unavailable: not found", private)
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
		requirePublicSourceDetail(t, "beads", result, "bd list failed; if the tracker schema differs, one designated seat must migrate and push the shared tracker; every other seat keeps its current bd and pulls (COOP.md#tracker-schema-upgrade)", private)
	})
}

func validAMQCapture() source.AMQCapture {
	return source.AMQCapture{Env: []byte("{}"), SessionList: []byte(`{"sessions":[]}`), Who: []byte("[]"), ThreadOpen: []byte(`{"schema":"amq/thread-open/v1"}`)}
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
		capture := validAMQCapture()
		capture.ThreadErr = errors.New("base root not found at " + private)
		requirePublicSourceDetail(t, "amq", source.BuildAMQ(capture), "thread open failed", private)
	})
	t.Run("roster command", func(t *testing.T) {
		capture := validAMQCapture()
		capture.WhoErr = errors.New("root=/private/project/.agent-mail")
		requirePublicSourcePrivacy(t, "amq", source.BuildAMQ(capture), "who failed", private)
	})
	t.Run("doctor command", func(t *testing.T) {
		capture := validAMQCapture()
		capture.SessionList = []byte(`{"sessions":[{"name":"s1","kind":"canonical","path":"/private/project","agents":["worker"]}]}`)
		capture.DoctorErr = map[string]error{"s1": errors.New("open /private/project/agents: permission denied")}
		requirePublicSourcePrivacy(t, "amq", source.BuildAMQ(capture), "doctor failed for session s1", private)
	})
	t.Run("doctor reported error", func(t *testing.T) {
		capture := validAMQCapture()
		capture.SessionList = []byte(`{"sessions":[{"name":"s1","kind":"canonical","path":"/private/project","agents":["worker"]}]}`)
		capture.Doctor = map[string][]byte{"s1": []byte(`{"error":"open /private/project/agents: permission denied"}`)}
		requirePublicSourcePrivacy(t, "amq", source.BuildAMQ(capture), "doctor reported an error for session s1", private)
	})
	t.Run("count errors", func(t *testing.T) {
		capture := validAMQCapture()
		capture.SessionList = []byte(`{"sessions":[{"name":"s1","kind":"canonical","path":"/private/project","agents":["worker"]}]}`)
		capture.Doctor = map[string][]byte{"s1": []byte(`{"ops":{"agents":[{"handle":"worker","unread_count_error":"open /private/project/inbox/new: permission denied","dlq_count_error":"open /private/project/dlq: permission denied"}]}}`)}
		result := source.BuildAMQ(capture)
		const want = "unread count unavailable; dead-letter count unavailable"
		if len(result.Roster) != 1 || result.Roster[0].CountError != want {
			t.Fatalf("roster count error = %+v", result.Roster)
		}
		model := board.Snapshot{Input: board.Input{Results: []board.NamedResult{{Name: "amq", Result: result}}}}.Project(board.DefaultConfig(), time.Now(), "test")
		model.PublishedAt = time.Now()
		modelJSON, err := json.Marshal(model)
		if err != nil {
			t.Fatal(err)
		}
		paneJSON, err := board.PaneJSON(model)
		if err != nil {
			t.Fatal(err)
		}
		var text, html bytes.Buffer
		if err := board.WriteText(&text, model); err != nil {
			t.Fatal(err)
		}
		if err := board.WriteHTML(&html, model, ""); err != nil {
			t.Fatal(err)
		}
		for face, data := range map[string][]byte{"model.json": modelJSON, "pane.json": paneJSON, "text": text.Bytes(), "html": html.Bytes()} {
			if bytes.Contains(data, []byte(private)) {
				t.Errorf("%s exposes private path", face)
			}
		}
	})
}
