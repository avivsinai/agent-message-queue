package board

import (
	"fmt"
	"testing"
	"time"
)

func TestPlanWorldKeepsChangesMergedDuringPublication(t *testing.T) {
	const repo, branch = "acme/app", "release-please--branches--trunk"
	at := func(minute int) time.Time { return time.Date(2026, 12, 31, 12, minute, 0, 0, time.UTC) }
	root := t.TempDir()
	// Each PR merges at the minute of its number. Zero means no release contains it.
	merge := func(number int, head string, published int) Item {
		it := mergedReviewFixturePR(repo, number, fmt.Sprintf("%040x", number+10), fmt.Sprintf("%040x", number),
			"trunk", "trunk", true, at(number), true)
		it.Source = "" // Acquisition stores the source name on NamedResult.
		it.Evidence = append(it.Evidence, Evidence{Field: "headRefName", Value: head}, Evidence{Field: "fork_head", Value: "false"})
		if published == 0 {
			it.Evidence = append(it.Evidence, Evidence{Field: "release_reason", Value: "no_containing_release"})
		} else {
			it.Evidence = append(it.Evidence, Evidence{Field: "released_at", Value: at(published).Format(time.RFC3339)})
		}
		return it
	}
	check := func(name string, latest, pending int, running bool, items ...Item) {
		t.Helper()
		now := at(8)
		for i := range items {
			if items[i].State == StateDone {
				items[i].Evidence = append(items[i].Evidence, Evidence{Field: "latest_release", Value: "v1@" + at(latest).Format(time.RFC3339)})
			}
		}
		src := Result{Status: StatusOK, ObservedAt: now, Items: items, Coverage: Coverage{Window: forgeShippedWindow + at(0).Format(time.RFC3339)}}
		s := Snapshot{BaseRoot: root, PublishedAt: now, Generation: 1, Input: Input{Results: []NamedResult{{Name: "github", Result: src}}}}
		world, err := s.PlanWorld(DefaultConfig(), Freshness{Generation: 1, At: now})
		if err != nil {
			t.Fatal(err)
		}
		if pending == 0 {
			if len(world.Releases) != 0 {
				t.Fatalf("%s: unexpected releases %+v", name, world.Releases)
			}
			return
		}
		if len(world.Releases) != 1 {
			t.Fatalf("%s: releases = %+v", name, world.Releases)
		}
		r := world.Releases[0]
		if r.Repo != repo || r.Running == nil || *r.Running != running || r.Count != 1 || !r.Oldest.Equal(at(pending)) || !r.ReleasedAt.Equal(at(latest)) {
			t.Fatalf("%s: release = %+v", name, r)
		}
	}
	ref, _ := GitHubRepoRef(repo, 3)
	open := Item{Ref: ref, State: StateActive, Source: "github", Evidence: []Evidence{
		{Field: "type", Value: ForgePullRequest}, {Field: "baseRefName", Value: "trunk"},
		{Field: "headRefName", Value: branch}, {Field: "defaultBranch", Value: "trunk"}, {Field: "fork_head", Value: "false"},
	}}
	check("open release PR", 1, 2, false, merge(2, "fix/one", 0), open)
	check("publishing", 1, 2, true, merge(2, "fix/one", 0), merge(3, branch, 0))
	check("next batch", 5, 4, false, merge(2, "fix/one", 5), merge(3, branch, 5), merge(4, "fix/two", 0))
	// On the real board, two documentation changes alone kept a release due.
	guide, fix := merge(6, "docs/guide", 0), merge(7, "fix/three", 0)
	guide.Title, fix.Title = "docs(guide): explain delivery", "fix(queue): deliver replies"
	check("documentation only", 5, 0, false, guide, merge(3, branch, 5))
	check("only the fix needs release", 5, 7, false, fix, guide, merge(3, branch, 5))
	check("published", 7, 0, false, merge(2, "fix/one", 5), merge(3, branch, 5), merge(4, "fix/two", 7), merge(6, branch, 7))
}
