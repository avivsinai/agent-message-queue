package main

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

// The board guards the root it writes to, not the base it serves. A base-root
// pin covers its direct child session; a sibling pin may not.
func TestOwnerAnswerGuardsTheFinalRoutedRoot(t *testing.T) {
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	t.Setenv("AM_ME", "user")
	t.Setenv("AM_ROOT", filepath.Join(f.store.BaseRoot, "sibling"))
	if w := f.serve(f.request(`{"action":"answer","item":"$ITEM","option":"Later"}`)); w.Code != http.StatusForbidden || len(f.answers(t)) != 0 {
		t.Fatalf("sibling pin: HTTP %d, %d answers: %s", w.Code, len(f.answers(t)), w.Body.String())
	}
	// The parent pin passes main's base-root preflight. Only the final routed
	// root guard can refuse this write to the child session.
	t.Setenv("AM_ROOT", filepath.Dir(f.store.BaseRoot))
	if w := f.serve(f.request(`{"action":"answer","item":"$ITEM","option":"Later"}`)); w.Code != http.StatusConflict || len(f.answers(t)) != 0 || !strings.Contains(w.Body.String(), "Restart the board from the service or an owner terminal") {
		t.Fatalf("parent pin: HTTP %d, %d answers: %s", w.Code, len(f.answers(t)), w.Body.String())
	}
	t.Setenv("AM_ROOT", f.store.BaseRoot)
	if w := f.serve(f.request(`{"action":"answer","item":"$ITEM","option":"Later"}`)); w.Code != http.StatusOK || len(f.answers(t)) != 1 {
		t.Fatalf("own session pin: HTTP %d, %d answers: %s", w.Code, len(f.answers(t)), w.Body.String())
	}
}
