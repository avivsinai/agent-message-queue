package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// A completed quiet watch confirms an older publication without changing
// any fact's measurement time. Every face accepts its current confirmation.
func TestCurrentPublicationStampMakesEveryFaceFreshForAnswer(t *testing.T) {
	testCurrentPublicationStampMakesEveryFaceFresh(t)
}

func TestCurrentPublicationStampMakesEveryFaceFreshForOverrule(t *testing.T) {
	testCurrentPublicationStampMakesEveryFaceFresh(t)
}

func testCurrentPublicationStampMakesEveryFaceFresh(t *testing.T) {
	cli := buildAnswerCLI(t)
	for _, action := range []string{map[string]string{"TestCurrentPublicationStampMakesEveryFaceFreshForAnswer": "answer", "TestCurrentPublicationStampMakesEveryFaceFreshForOverrule": "overrule"}[t.Name()]} {
		t.Run(action, func(t *testing.T) {
			decision := action == "overrule"
			f := newAnswerFixtureMode(t, cli, "", decision, false, "")
			state, err := f.store.ReadContext(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			now := state.PublishedAt.Add(31 * time.Minute).UTC()
			if err := f.store.WriteFreshness(state, now); err != nil {
				t.Fatal(err)
			}
			model := state.ProjectFresh(board.DefaultConfig(), now, "test", f.store.Freshness())
			for _, row := range []struct {
				name string
				read func(*bytes.Buffer) error
			}{
				{"page", func(w *bytes.Buffer) error { return board.WriteHTML(w, model, "test") }},
				{"text default view", func(w *bytes.Buffer) error { return board.WriteText(w, model) }},
				{"--view inbox", func(w *bytes.Buffer) error {
					return writeSelection(t.Context(), w, board.Snapshot{}, model, "inbox", "", false)
				}},
				{"--view flow", func(w *bytes.Buffer) error {
					return writeSelection(t.Context(), w, board.Snapshot{}, model, "flow", "", false)
				}},
				{"--view floor", func(w *bytes.Buffer) error {
					return writeSelection(t.Context(), w, board.Snapshot{}, model, "floor", "", false)
				}},
				{"--view cost", func(w *bytes.Buffer) error {
					return writeSelection(t.Context(), w, board.Snapshot{}, model, "cost", "", false)
				}},
				{"--view requests", func(w *bytes.Buffer) error {
					return writeSelection(t.Context(), w, board.Snapshot{}, model, "requests", "", false)
				}},
				{"--view sources", func(w *bytes.Buffer) error {
					return writeSelection(t.Context(), w, board.Snapshot{}, model, "sources", "", false)
				}},
				{"--view next", func(w *bytes.Buffer) error {
					return writeSelection(t.Context(), w, board.Snapshot{}, model, "next", "", false)
				}},
				{"--view each JSON", func(w *bytes.Buffer) error {
					for _, view := range viewNames {
						if err := writeSelection(t.Context(), w, board.Snapshot{}, model, view, "", true); err != nil {
							return err
						}
					}
					return nil
				}},
				{"--task", func(w *bytes.Buffer) error {
					return writeSelection(t.Context(), w, board.Snapshot{}, model, "", "fresh-123", false)
				}},
				{"--task JSON", func(w *bytes.Buffer) error {
					return writeSelection(t.Context(), w, board.Snapshot{}, model, "", "fresh-123", true)
				}},
				{"--json view check", func(w *bytes.Buffer) error {
					if model.Stale {
						t.Fatal("model JSON faces stale")
					}
					return nil
				}},
				{"--json", func(w *bytes.Buffer) error { return json.NewEncoder(w).Encode(model) }},
				{"--pane-json", func(w *bytes.Buffer) error {
					if board.ProjectPane(model).Stale {
						t.Fatal("pane stale")
					}
					_, err := board.PaneJSON(model)
					return err
				}},
			} {
				t.Run(row.name, func(t *testing.T) {
					var out bytes.Buffer
					if err := row.read(&out); err != nil {
						t.Fatal(err)
					}
				})
			}
			if model.Stale || !model.PublishedAt.Equal(state.PublishedAt) || !model.GeneratedAt.Equal(now) || !model.ConfirmedAt.Equal(now) {
				t.Fatalf("distinct read/fact clocks: stale=%v published=%s generated=%s confirmed=%s", model.Stale, model.PublishedAt, model.GeneratedAt, model.ConfirmedAt)
			}
			for _, source := range model.Sources {
				if source.ObservedAt.After(state.PublishedAt) {
					t.Fatalf("confirming %s changed its measured age", source.Name)
				}
			}
			plain := state.Project(board.DefaultConfig(), now, "test")
			model.Stale, model.ConfirmedAt, model.PublishedAgeSeconds = plain.Stale, plain.ConfirmedAt, plain.PublishedAgeSeconds
			before, _ := json.Marshal(plain)
			after, _ := json.Marshal(model)
			if !bytes.Equal(before, after) {
				t.Fatal("a confirmation changed measured facts or request ages")
			}
			f.model = model
			problems, err := board.Check(model, board.DefaultConfig(), now)
			if code := writeCheck(false, now, model, problems, err); code != 0 {
				t.Fatalf("check refused or found a quiet fixture floor problem: %d, %v, %+v", code, err, problems)
			}
			if code := retroPublishedAt(state, board.DefaultFileConfig(), "14d", false, false, f.store.Freshness(), now); code != 0 {
				t.Fatalf("retro refused fresh publication: exit %d", code)
			}
			body := `{"action":"answer","item":"$ITEM","option":"Later"}`
			if decision {
				body = `{"action":"overrule","item":"$ITEM","option":"Today"}`
			}
			if got := f.serve(f.request(body)).Code; got != http.StatusOK {
				t.Fatalf("action refused fresh publication: HTTP %d: %s", got, f.log.String())
			}
		})
	}
}
