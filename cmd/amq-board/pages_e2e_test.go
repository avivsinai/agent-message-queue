package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

var (
	pageHiddenParts = regexp.MustCompile(`(?s)<script\b.*?</script>|<style\b.*?</style>|<[^>]*>`)
	// Command text: a CLI name with a verb, a flag, a home path, a config
	// key, JSON or an environment variable.
	pageCommandText = regexp.MustCompile(`\bamq(-board)?\s+[a-z]|\s--[a-z]|~/|usage\.(accounts|homes)|\{"|\bAM_[A-Z]+|\$HOME`)
)

// pageView returns one view of the live page, from its id to the next view.
func pageView(t *testing.T, page, route string) string {
	t.Helper()
	start := strings.Index(page, `id="`+route+`"`)
	if start < 0 {
		t.Fatalf("page has no %s view", route)
	}
	if end := strings.Index(page[start:], `<section class="view`); end >= 0 {
		return page[start : start+end]
	}
	return page[start:]
}

// visibleCommandText returns command text a reader would see in a view:
// scripts, styles, tags and attribute values (where Copy command keeps its
// command) are not seen.
func visibleCommandText(view string) []string {
	return pageCommandText.FindAllString(pageHiddenParts.ReplaceAllString(view, " "), -1)
}

func TestUsagePageServesWithoutCommandTextAndNewTeamIsGone(t *testing.T) {
	fixture := newAnswerFixture(t, buildAnswerCLI(t), "")
	t.Setenv("AM_ROOT", fixture.store.BaseRoot)
	live := board.Live{Ctx: t.Context(), WriteToken: "fixture-write-authority", Submit: ownerAnswer(t.Context(), fixture.store, fixture.env), Now: time.Now,
		Load: func() (board.FileConfig, []string) { return loadConfig(fixture.env.Dir) },
		Build: func(_ context.Context, cfg board.FileConfig) board.Model {
			m := fixture.model
			m.Config = cfg.Board
			return m
		},
		Logf: t.Logf}
	live.ReadRequests()
	live.Refresh(t.Context())
	fixture.handler = live.Handler("read", actionHost)
	response := fixture.serve(httptest.NewRequest("GET", "http://"+actionHost+"/read/", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("page HTTP=%d", response.Code)
	}
	page := response.Body.String()
	usage := pageView(t, page, "usage")
	for _, want := range []string{">Usage</h1>", `class="card usage-total"`, `class="subline"`} {
		if !strings.Contains(usage, want) {
			t.Errorf("Usage lacks %q", want)
		}
	}
	if found := visibleCommandText(usage); len(found) != 0 {
		t.Errorf("usage shows command text %q", found)
	}

	// The New team page left the board: no view, no sidebar link, and the
	// served routes only it used refuse. Teams are set up from the terminal.
	for _, gone := range []string{`id="new-team"`, `href="#new-team"`, ">New team<"} {
		if strings.Contains(page, gone) {
			t.Errorf("page still has %q", gone)
		}
	}
	schemaTwo := `{"schema_version":2,"name":"demo","repository":"example","mission":"Read and report.","seats":[{"type":"lead","harness":"claude","model":"claude-opus-5-5"}],"launcher":"tmux"}`
	for _, fields := range []map[string]string{
		{"action": "team.create.preview", "payload": schemaTwo},
		{"action": board.ActionTeamCreate, "action_id": "A-12345678-abcdefabcdef", "payload": schemaTwo},
	} {
		body, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if response := fixture.serve(fixture.request(string(body))); response.Code != http.StatusBadRequest {
			t.Errorf("%s HTTP=%d, want %d: %s", fields["action"], response.Code, http.StatusBadRequest, response.Body.String())
		}
	}
	request := httptest.NewRequest("GET", "http://"+actionHost+"/read/folders", nil)
	request.Header.Set("X-AMQ-Write-Token", "fixture-write-authority")
	if response := fixture.serve(request); response.Code != http.StatusNotFound {
		t.Errorf("GET folders HTTP=%d, want %d", response.Code, http.StatusNotFound)
	}
}
