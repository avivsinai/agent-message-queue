package board

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// Every face must consume the same completed-pass confirmation instead of
// comparing the unchanged publication clock again downstream.
func TestCurrentStampReachesEveryFreshnessCheck(t *testing.T) {
	published := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	state := requestSnapshot(requestMessage("question", "question", "normal", "reviewer", []string{"user"}, "owner", published.Add(-time.Minute)))
	state.Generation = 7
	state.PublishedAt = published
	state.Input.Now = published
	now := published.Add(DefaultConfig().LivenessWindow + time.Minute)
	stamp := Freshness{Generation: state.Generation, At: now.Add(-time.Second)}
	model := state.ProjectFresh(DefaultConfig(), now, "test", stamp)
	if model.Stale {
		t.Fatal("current confirmation did not reach the projected model")
	}
	if problems, err := Check(model, DefaultConfig(), now); err != nil || len(problems) != 0 {
		t.Fatalf("check bypassed the current confirmation: %v, %+v", err, problems)
	}
	if health := HealthLine(model, now); health != "Fleet: no problems" {
		t.Fatalf("health bypassed the current confirmation: %q", health)
	}
	var page bytes.Buffer
	if err := WriteHTML(&page, model, "sync"); err != nil {
		t.Fatal(err)
	}
	built, err := buildPage(model, "sync")
	if err != nil {
		t.Fatal(err)
	}
	if built.Stale || !strings.Contains(page.String(), `class="snapshot-stale is-stale" role="alert" hidden`) {
		t.Fatal("the page compared the publication again after confirmation")
	}
	oldNow := now
	oldStamp := Freshness{Generation: state.Generation, At: oldNow.Add(-2 * time.Minute)}
	stale := state.ProjectFresh(DefaultConfig(), oldNow, "test", oldStamp)
	stale.Config.LivenessWindow = time.Minute
	MarkStale(&stale)
	if !stale.Stale {
		t.Fatal("an elapsed current confirmation must be checked again")
	}
}
