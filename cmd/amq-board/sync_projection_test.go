package main

import (
	"testing"
	"time"
)

func TestWatchPassStoresColdStartProjection(t *testing.T) {
	run, _ := watchFixture(t)
	run.projection = &serveSnapshot{store: &run.store, now: time.Now, skipRetro: true, storedCopy: true}
	state, err := run.pass(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cfg := run.loader.ReloadConfig()
	stored, found, err := run.store.ReadStoredProjection(t.Context(), cfg)
	if err != nil || !found || stored.Generation != state.Generation {
		t.Fatalf("stored generation=%d, publication=%d, found=%v, err=%v", stored.Generation, state.Generation, found, err)
	}
}
