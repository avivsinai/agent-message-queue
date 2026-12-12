package main

import (
	"net/http"
	"path/filepath"
	"testing"
)

// The board guards the root it writes to, not the base it serves. A serving
// shell pinned to the answer's own session may answer; a sibling pin may not.
func TestOwnerAnswerGuardsTheFinalRoutedRoot(t *testing.T) {
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	t.Setenv("AM_ROOT", filepath.Join(f.store.BaseRoot, "sibling"))
	if w := f.serve(f.request(`{"action":"answer","item":"$ITEM","option":"Later"}`)); w.Code != http.StatusConflict || len(f.answers(t)) != 0 {
		t.Fatalf("sibling pin: HTTP %d, %d answers: %s", w.Code, len(f.answers(t)), w.Body.String())
	}
	t.Setenv("AM_ROOT", filepath.Join(f.store.BaseRoot, "owner"))
	if w := f.serve(f.request(`{"action":"answer","item":"$ITEM","option":"Later"}`)); w.Code != http.StatusOK || len(f.answers(t)) != 1 {
		t.Fatalf("own session pin: HTTP %d, %d answers: %s", w.Code, len(f.answers(t)), w.Body.String())
	}
}
