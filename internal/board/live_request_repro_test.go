package board

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// W8-c: a reader at an old confirmed publication needs a source pass.
// The JS's automatic GET /model.json enters the same beforeRead path.
func TestAutomaticReaderOldConfirmedDoesNotRequestSource(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	old := now.Add(-2 * time.Minute)
	asked := false
	live := Live{
		Load: func() (FileConfig, []string) { return DefaultFileConfig(), nil },
		Now:  func() time.Time { return now }, Ctx: context.Background(), Logf: func(string, ...any) {},
		Build: func(context.Context, FileConfig, bool) Model {
			return Model{Generation: 1, PublishedAt: old, ConfirmedAt: old, GeneratedAt: now}
		},
		RequestAcquire: func(Model) error { asked = true; return nil },
	}
	live.ReadRequests()
	live.Refresh(context.Background(), false)
	h := live.Handler("secret", "localhost:3333")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "http://localhost:3333/secret/model.json", nil))
	if w.Code != 200 || !json.Valid(w.Body.Bytes()) || !strings.Contains(w.Body.String(), "generation") {
		t.Fatalf("bad model path %d %s", w.Code, w.Body.String())
	}
	if asked {
		t.Fatal("an automatic reader requested a source pass")
	}
}
