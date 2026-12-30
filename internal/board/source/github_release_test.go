package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

type releaseTestExit int

func (e releaseTestExit) Error() string { return fmt.Sprintf("exit %d", e) }
func (e releaseTestExit) ExitCode() int { return int(e) }

type releaseHistoryRunner struct {
	contains     map[string]bool
	err          error
	shallow      bool
	calls        int
	shallowCalls int
}

func (r *releaseHistoryRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	if len(argv) == 3 && argv[0] == "git" && argv[1] == "rev-parse" && argv[2] == "--is-shallow-repository" {
		r.shallowCalls++
		return []byte(fmt.Sprintf("%t\n", r.shallow)), nil
	}
	if len(argv) != 5 || argv[0] != "git" || argv[1] != "merge-base" || argv[2] != "--is-ancestor" {
		return nil, fmt.Errorf("unexpected command %q", argv)
	}
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	if r.contains[argv[3]+"/"+argv[4]] {
		return nil, nil
	}
	return nil, exitcode.WithExitCode(1, errors.New("git: warning"))
}

func (r *releaseHistoryRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

func releaseTestPR(number int, sha string, mergedAt time.Time) ghPR {
	pr := ghPR{Number: number, Title: fmt.Sprintf("change %d", number), URL: fmt.Sprintf("https://github.com/octo-org/demo/pull/%d", number), HeadRefName: "feature", BaseRefName: "main", CreatedAt: mergedAt.Add(-time.Hour).Format(time.RFC3339), UpdatedAt: mergedAt.Format(time.RFC3339), MergedAt: mergedAt.Format(time.RFC3339)}
	pr.MergeCommit.OID = sha
	return pr
}

func releaseTestRelease(tag string, publishedAt time.Time, target string) ghRelease {
	release := ghRelease{TagName: tag, PublishedAt: publishedAt.Format(time.RFC3339)}
	release.TagCommit.OID = target
	return release
}

func releaseTestResponse(prs []ghPR, releases []ghRelease, hasNext bool) []byte {
	repo := ghRepo{DefaultBranchRef: &struct {
		Name string `json:"name"`
	}{Name: "main"}, Releases: &ghReleaseConnection{Nodes: releases}}
	repo.Merged.Nodes = prs
	repo.Releases.PageInfo.HasNextPage = hasNext
	payload, err := json.Marshal(map[string]any{"data": map[string]any{"viewer": ghLogin{Login: "octo-owner"}, "r0": repo}})
	if err != nil {
		panic(err)
	}
	return payload
}

func releaseTestEvidence(t *testing.T, payload []byte, localRepo string, runner *releaseHistoryRunner) map[string]ghReleaseEvidence {
	t.Helper()
	env := board.Env{Dir: "/fixture", Run: runner}
	enriched := githubAttachReleaseEvidence(context.Background(), env, []string{"octo-org/demo"}, localRepo, nil, payload)
	result := (GitHub{}).Build(enriched, []string{"octo-org/demo"}, time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC), nil)
	return releaseEvidenceFromResult(t, result)
}

func releaseEvidenceFromResult(t *testing.T, result board.Result) map[string]ghReleaseEvidence {
	t.Helper()
	if result.Status != board.StatusOK {
		t.Fatalf("build: %s %s", result.Status, result.Detail)
	}
	out := map[string]ghReleaseEvidence{}
	for _, item := range result.Items {
		var evidence ghReleaseEvidence
		for _, fact := range item.Evidence {
			switch fact.Field {
			case "released_at":
				evidence.ReleasedAt = fact.Value
			case "release_reason":
				evidence.Reason = fact.Value
			}
		}
		out[item.Ref.ID] = evidence
	}
	return out
}

func TestGitHubFirstContainingReleaseIsStable(t *testing.T) {
	merge1At := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	merge2At := merge1At.Add(24 * time.Hour)
	merge1, merge2 := strings.Repeat("1", 40), strings.Repeat("2", 40)
	target1, target2 := strings.Repeat("a", 40), strings.Repeat("b", 40)
	targetPre, targetDraft := strings.Repeat("c", 40), strings.Repeat("d", 40)
	prs := []ghPR{releaseTestPR(1, merge1, merge1At), releaseTestPR(2, merge2, merge2At)}
	releases := []ghRelease{
		releaseTestRelease("v3.0.0", merge1At.Add(96*time.Hour), strings.Repeat("e", 40)),
		releaseTestRelease("v2.0.0", merge1At.Add(72*time.Hour), target2),
		releaseTestRelease("v1.1.0-rc.1", merge1At.Add(60*time.Hour), targetPre),
		releaseTestRelease("v1.1.0-draft", merge1At.Add(48*time.Hour), targetDraft),
		releaseTestRelease("v1.0.0", merge1At.Add(24*time.Hour), target1),
		releaseTestRelease("v0.9.0", merge1At.Add(12*time.Hour), strings.Repeat("0", 40)),
	}
	releases[2].IsPrerelease = true
	releases[3].IsDraft = true
	contains := map[string]bool{}
	for _, target := range []string{target2, targetPre, targetDraft, strings.Repeat("e", 40)} {
		contains[merge1+"/"+target], contains[merge2+"/"+target] = true, true
	}
	contains[merge1+"/"+target1] = true
	runner := &releaseHistoryRunner{contains: contains}
	before := releaseTestEvidence(t, releaseTestResponse(prs, releases, false), "octo-org/demo", runner)
	if got := before["github.com/octo-org/demo#1"].ReleasedAt; got != releases[4].PublishedAt {
		t.Fatalf("change 1 released_at = %q, want first containing release %q", got, releases[4].PublishedAt)
	}
	if got := before["github.com/octo-org/demo#2"].ReleasedAt; got != releases[1].PublishedAt {
		t.Fatalf("change 2 released_at = %q, want first stable containing release %q", got, releases[1].PublishedAt)
	}
	for id, evidence := range before {
		if evidence.Reason != "" {
			t.Fatalf("%s unexpected reason %q", id, evidence.Reason)
		}
	}

	newer := releaseTestRelease("v4.0.0", merge1At.Add(120*time.Hour), strings.Repeat("f", 40))
	contains[merge1+"/"+newer.TagCommit.OID], contains[merge2+"/"+newer.TagCommit.OID] = true, true
	after := releaseTestEvidence(t, releaseTestResponse(prs, append([]ghRelease{newer}, releases...), false), "octo-org/demo", runner)
	for id, want := range before {
		if got := after[id]; got != want {
			t.Errorf("%s moved after a newer release: got %+v, want %+v", id, got, want)
		}
	}
}

func TestGitHubReleaseEvidenceUnknownReasons(t *testing.T) {
	mergedAt := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	merge, target := strings.Repeat("1", 40), strings.Repeat("a", 40)
	for _, test := range []struct {
		name        string
		localRepo   string
		base        string
		target      string
		hasNext     bool
		publishedAt time.Time
		shallow     bool
		err         error
		want        string
	}{
		{name: "non-default branch", localRepo: "octo-org/demo", base: "release-v1", target: target, want: releaseReasonNonDefaultBranch},
		{name: "no local repository", target: target, want: releaseReasonLocalHistoryUnavailable},
		{name: "unreadable local history", localRepo: "octo-org/demo", target: target, err: releaseTestExit(128), want: releaseReasonLocalHistoryUnavailable},
		{name: "shallow local history", localRepo: "octo-org/demo", target: target, shallow: true, want: releaseReasonLocalHistoryUnavailable},
		{name: "no containing release", localRepo: "octo-org/demo", target: target, want: releaseReasonNoContainingRelease},
		{name: "missing release target", localRepo: "octo-org/demo", want: releaseReasonReleaseHistoryUnreadable},
		{name: "older release page missing at exact boundary", localRepo: "octo-org/demo", target: target, hasNext: true, publishedAt: mergedAt, want: releaseReasonPageIncomplete},
		{name: "newer merge with another page", localRepo: "octo-org/demo", target: target, hasNext: true, publishedAt: mergedAt.Add(-time.Hour), want: releaseReasonNoContainingRelease},
	} {
		t.Run(test.name, func(t *testing.T) {
			pr := releaseTestPR(1, merge, mergedAt)
			if test.base != "" {
				pr.BaseRefName = test.base
			}
			publishedAt := test.publishedAt
			if publishedAt.IsZero() {
				publishedAt = mergedAt.Add(time.Hour)
			}
			release := releaseTestRelease("v1.0.0", publishedAt, test.target)
			runner := &releaseHistoryRunner{err: test.err, shallow: test.shallow}
			evidence := releaseTestEvidence(t, releaseTestResponse([]ghPR{pr}, []ghRelease{release}, test.hasNext), test.localRepo, runner)
			got := evidence["github.com/octo-org/demo#1"]
			if got.ReleasedAt != "" || got.Reason != test.want {
				t.Fatalf("evidence = %+v, want null released_at with reason %q", got, test.want)
			}
			if test.shallow && (runner.calls != 0 || runner.shallowCalls != 1) {
				t.Fatalf("shallow history ran %d ancestry and %d shallow commands", runner.calls, runner.shallowCalls)
			}
		})
	}
}

func TestGitHubReleaseEvidenceReusePolicy(t *testing.T) {
	mergedAt := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	merge, target := strings.Repeat("1", 40), strings.Repeat("a", 40)
	pr := releaseTestPR(1, merge, mergedAt)
	release := releaseTestRelease("v1.0.0", mergedAt.Add(time.Hour), target)
	env := func(runner *releaseHistoryRunner) board.Env { return board.Env{Dir: "/fixture", Run: runner} }

	t.Run("proven answer avoids git", func(t *testing.T) {
		payload := releaseTestResponse([]ghPR{pr}, []ghRelease{release}, false)
		coldRunner := &releaseHistoryRunner{contains: map[string]bool{merge + "/" + target: true}}
		cold := githubAttachReleaseEvidence(context.Background(), env(coldRunner), []string{"octo-org/demo"}, "octo-org/demo", nil, payload)
		want := releaseEvidenceFromResult(t, (GitHub{}).Build(cold, []string{"octo-org/demo"}, time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC), nil))
		newer := releaseTestRelease("v2.0.0", mergedAt.Add(2*time.Hour), strings.Repeat("b", 40))
		current := releaseTestResponse([]ghPR{pr}, []ghRelease{newer, release}, false)
		warmRunner := &releaseHistoryRunner{shallow: true, err: releaseTestExit(128)}
		warm := githubAttachReleaseEvidence(context.Background(), env(warmRunner), []string{"octo-org/demo"}, "octo-org/demo", cold, current)
		got := releaseEvidenceFromResult(t, (GitHub{}).Build(warm, []string{"octo-org/demo"}, time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC), nil))
		if got["github.com/octo-org/demo#1"] != want["github.com/octo-org/demo#1"] {
			t.Fatalf("warm evidence = %+v, cold = %+v", got, want)
		}
		if warmRunner.calls != 0 || warmRunner.shallowCalls != 0 {
			t.Fatalf("proven cache reuse ran %d ancestry and %d shallow commands", warmRunner.calls, warmRunner.shallowCalls)
		}
	})

	t.Run("open answer is recomputed", func(t *testing.T) {
		payload := releaseTestResponse([]ghPR{pr}, []ghRelease{release}, false)
		openRunner := &releaseHistoryRunner{}
		open := githubAttachReleaseEvidence(context.Background(), env(openRunner), []string{"octo-org/demo"}, "octo-org/demo", nil, payload)
		retryRunner := &releaseHistoryRunner{contains: map[string]bool{merge + "/" + target: true}}
		retry := githubAttachReleaseEvidence(context.Background(), env(retryRunner), []string{"octo-org/demo"}, "octo-org/demo", open, payload)
		got := releaseEvidenceFromResult(t, (GitHub{}).Build(retry, []string{"octo-org/demo"}, time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC), nil))
		if evidence := got["github.com/octo-org/demo#1"]; evidence.ReleasedAt != release.PublishedAt || evidence.Reason != "" {
			t.Fatalf("recomputed evidence = %+v, want %s", evidence, release.PublishedAt)
		}
		if retryRunner.calls != 1 || retryRunner.shallowCalls != 1 {
			t.Fatalf("open cache reuse ran %d ancestry and %d shallow commands", retryRunner.calls, retryRunner.shallowCalls)
		}
	})
}

func TestGitHubReleaseGitBudgetDefersRemainingRows(t *testing.T) {
	mergedAt := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	merge1, merge2 := strings.Repeat("1", 40), strings.Repeat("2", 40)
	prs := []ghPR{releaseTestPR(1, merge1, mergedAt), releaseTestPR(2, merge2, mergedAt)}
	releases := make([]ghRelease, githubReleaseGitCallBudget-1)
	for i := range releases {
		releases[i] = releaseTestRelease(fmt.Sprintf("v1.0.%d", i), mergedAt.Add(time.Duration(i+1)*time.Minute), fmt.Sprintf("%040x", i+1))
	}
	runner := &releaseHistoryRunner{}
	evidence := releaseTestEvidence(t, releaseTestResponse(prs, releases, false), "octo-org/demo", runner)
	if got := evidence["github.com/octo-org/demo#1"].Reason; got != releaseReasonNoContainingRelease {
		t.Fatalf("first row reason = %q, want %q", got, releaseReasonNoContainingRelease)
	}
	if got := evidence["github.com/octo-org/demo#2"].Reason; got != releaseReasonGitBudgetExhausted {
		t.Fatalf("second row reason = %q, want %q", got, releaseReasonGitBudgetExhausted)
	}
	if runner.calls != githubReleaseGitCallBudget-1 || runner.shallowCalls != 1 {
		t.Fatalf("ran %d ancestry and %d shallow commands", runner.calls, runner.shallowCalls)
	}
}

type releaseResponseCache struct{ payload []byte }

func (c releaseResponseCache) Get(key CacheKey, now time.Time, _ time.Duration) ([]byte, time.Time, bool) {
	if key.Schema != GitHubQuerySchema {
		return nil, time.Time{}, false
	}
	return c.payload, now, true
}

func (c releaseResponseCache) Last(key CacheKey) ([]byte, time.Time, bool) {
	if key.Schema == githubViewerSchema {
		return []byte(`{"viewer":"octo-owner"}`), time.Now(), true
	}
	return c.Get(key, time.Now(), 0)
}

func (releaseResponseCache) Put(CacheKey, time.Time, []byte) error { return nil }
func (releaseResponseCache) Locked(_ CacheKey, _ func() bool, fn func() error) error {
	return fn()
}

func TestGitHubReleaseEvidenceSurvivesCacheRead(t *testing.T) {
	mergedAt := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	merge, target := strings.Repeat("1", 40), strings.Repeat("a", 40)
	payload := releaseTestResponse([]ghPR{releaseTestPR(1, merge, mergedAt)}, []ghRelease{releaseTestRelease("v1.0.0", mergedAt.Add(time.Hour), target)}, false)
	runner := &releaseHistoryRunner{contains: map[string]bool{merge + "/" + target: true}}
	enriched := githubAttachReleaseEvidence(context.Background(), board.Env{Dir: "/fixture", Run: runner}, []string{"octo-org/demo"}, "octo-org/demo", nil, payload)
	fresh := releaseEvidenceFromResult(t, (GitHub{}).Build(enriched, []string{"octo-org/demo"}, time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC), nil))

	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	callsBeforeCache, shallowBeforeCache := runner.calls, runner.shallowCalls
	cachedResult := (GitHub{Repos: []string{"octo-org/demo"}, Account: "octo-owner", Cache: releaseResponseCache{payload: enriched}}).Read(context.Background(), board.Env{
		Dir: "/fixture", Run: runner, Now: func() time.Time { return now },
	})
	cached := releaseEvidenceFromResult(t, cachedResult)
	if cached["github.com/octo-org/demo#1"] != fresh["github.com/octo-org/demo#1"] {
		t.Fatalf("cached evidence = %+v, fresh = %+v", cached, fresh)
	}
	if runner.calls != callsBeforeCache || runner.shallowCalls != shallowBeforeCache {
		t.Fatalf("cache hit ran %d ancestry and %d shallow commands", runner.calls-callsBeforeCache, runner.shallowCalls-shallowBeforeCache)
	}
}

func TestGitHubQueryBoundsReleaseHistory(t *testing.T) {
	argv := GitHubQueryArgv([]string{"octo-org/demo"})
	query := argv[len(argv)-1]
	if strings.Count(query, "releases(first: 100") != 1 {
		t.Fatalf("query does not contain exactly one bounded release page:\n%s", query)
	}
	for _, field := range []string{"tagName", "publishedAt", "isDraft", "isPrerelease", "tagCommit { oid }"} {
		if !strings.Contains(query, field) {
			t.Errorf("release query has no %s", field)
		}
	}
}
