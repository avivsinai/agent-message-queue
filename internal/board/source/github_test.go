package source_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

var githubNow = time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)

func githubEnv(r board.Runner) board.Env {
	return board.Env{
		Dir:      "/fixture",
		Now:      func() time.Time { return githubNow },
		Run:      r,
		LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
		IsDir:    func(string) bool { return true },
	}
}

// beadLookupPR is the lookup a branch name such as feat/pr-11 caused when
// every hyphenated word was a candidate bead id.
const beadLookupPR = "bd --readonly --sandbox list --all --id pr-11,pr-12,pr-13,pr-14 --json --brief --limit 0"

func githubOutputs() map[string]string {
	return map[string]string{
		"git remote get-url origin":                           "origin-url.txt",
		"gh config get user -h github.com":                    "gh-user.txt",
		"gh api graphql":                                      "github-graphql.json",
		"bd --readonly --sandbox info --json":                 "bd-info.json",
		"bd --readonly --sandbox list --json --all --limit 0": "bd-list-github.json",
		beadLookupPR: "bd-lookup-empty.json",
	}
}

func demoGitHub() source.GitHub {
	return source.GitHub{
		Identities:               map[string]string{"octo-agent": "alpha"},
		ReadyToMergeWaitsOnHuman: true,
		TTL:                      10 * time.Minute,
	}
}

func cardText(c board.Card) string {
	parts := []string{c.Title, c.Reason.Text}
	parts = append(parts, c.Marks...)
	for _, it := range c.Items {
		parts = append(parts, it.Reason.Text)
		for _, e := range it.Evidence {
			parts = append(parts, e.Value, e.Text)
		}
	}
	return strings.Join(parts, " | ")
}

func TestGitHubPlacesCapturedGraphQLResponse(t *testing.T) {
	r := fakeRunner{t: t, outputs: githubOutputs(), calls: map[string]int{}}
	sources := []board.Source{source.Beads{GitHubRepo: "octo-org/demo"}, demoGitHub()}
	m := board.Build(board.Acquire(context.Background(), githubEnv(r), sources, board.DefaultConfig(), "test"))
	cards := cardsByRef(m)
	// Live board 2026-11-02: words like "codex-cli" and "pr-11" filled the
	// 200-id bead lookup on every sync. Only the beads' own prefix is looked up.
	if n := r.calls[beadLookupPR]; n != 0 {
		t.Errorf("branch words were looked up as beads %d times", n)
	}
	pr := func(n string) board.Card { return cards["forge:github.com/octo-org/demo#"+n] }

	if c := pr("11"); c.Column != board.ColumnWaiting || c.Reason.Text != "ready to merge" {
		t.Errorf("#11 = %s %q, want ready to merge in Waiting on you", c.Column, c.Reason.Text)
	}
	if c := pr("14"); c.Column != board.ColumnWaiting || c.Reason.Text != "your review requested" {
		t.Errorf("#14 = %s %q", c.Column, c.Reason.Text)
	}
	// The radar consumes the same evidence that the source fixture produces.
	var radarItem board.Item
	for _, it := range pr("11").Items {
		if it.Source == "github" {
			radarItem = it
		}
	}
	evidence := map[string]board.Evidence{}
	for _, e := range radarItem.Evidence {
		evidence[e.Field] = e
	}
	if evidence["headRefOid"].Value != "1234567890123456789012345678901234567890" || evidence["reviewRequests"].Value != "0" || evidence["submittedReviews"].Value != "0" {
		t.Errorf("radar source evidence = %+v", evidence)
	}
	payload, err := os.ReadFile(filepath.Join("testdata", "github-graphql.json"))
	if err != nil {
		t.Fatal(err)
	}
	res := source.GitHub{}.Build(payload, []string{"octo-org/demo"}, githubNow, nil)
	items := map[string]board.Item{}
	for _, it := range res.Items {
		if n, ok := strings.CutPrefix(it.Ref.ID, "github.com/octo-org/demo#"); ok {
			items[n] = it
		}
	}
	fact := func(number, name string) board.Evidence {
		t.Helper()
		it, ok := items[number]
		if !ok {
			t.Fatalf("source produced no item for PR #%s: %+v", number, items)
		}
		for _, e := range it.Evidence {
			if e.Field == name {
				return e
			}
		}
		t.Fatalf("PR #%s has no %s evidence: %+v", number, name, it.Evidence)
		return board.Evidence{}
	}
	if e := fact("9", "latest_release"); e.Value != "v1.2.3@2026-10-01T00:00:00Z" {
		t.Errorf("latest release = %v", e)
	}
	if e := fact("15", "ci_failed_name"); e.Value != "build-linux" {
		t.Errorf("failed check = %v", e)
	}
	if e := fact("15", "ci_failed_url"); e.URL != "https://checks.example.test/jobs/42" {
		t.Errorf("external failed check URL = %v", e)
	}
	if e := fact("8", "baseRefName"); e.Value != "release-v1" {
		t.Errorf("stacked merge base = %+v", e)
	}
	if e := fact("8", "merge_sha"); e.Value != "1234567890123456789012345678901234567891" {
		t.Errorf("stacked merge SHA = %+v", e)
	}

	// A review request found only by the search still reaches the queue.
	if c := pr("40"); c.Column != board.ColumnWaiting {
		t.Errorf("#40 = %s, want Waiting on you", c.Column)
	}
	if c := pr("16"); c.Column != board.ColumnInFlight || len(c.WaitsOn) != 1 || c.WaitsOn[0].Handle != "alpha" {
		t.Errorf("#16 = %s waits on %+v, want the author", c.Column, c.WaitsOn)
	}
	// A branch named fix/demo-g1-clock names bead demo-g1 (a hyphen prefix
	// of the token), as a related reference only.
	if !hasToken(pr("16"), "bead:demo-g1", "branch name") {
		t.Errorf("#16 related = %+v", pr("16").Related)
	}
	// Seen live 2026-10-25: an open PR the viewer authored, with no review
	// requested from the viewer, sat in Waiting on you with "since unknown".
	// Owning open work is In flight, and the reason dates from createdAt.
	if c := pr("17"); c.Column != board.ColumnInFlight || !c.Reason.Since.Equal(time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("#17 = %s since %v, want In flight since its createdAt", c.Column, c.Reason.Since)
	}
	if c := cards["forge:github.com/octo-org/demo#20"]; c.Column != board.ColumnUnclaimed {
		t.Errorf("issue #20 = %s", c.Column)
	}
	if c := pr("11"); c.Summary != "Adds a --port flag to the relay so it can listen off 8080." {
		t.Errorf("#11 summary = %q", c.Summary)
	}
	if c := cards["forge:github.com/octo-org/demo#20"]; c.Summary != "Deferred beads never reach the board." {
		t.Errorf("issue #20 summary = %q", c.Summary)
	}

	// Pro finding 10: approved with passing checks is not "ready to merge"
	// while the PR is a draft or conflicting; the facts are evidence.
	for n, fact := range map[string]string{"12": "draft", "13": "conflicting"} {
		c := pr(n)
		if c.Column != board.ColumnInFlight {
			t.Errorf("#%s = %s, want In flight", n, c.Column)
		}
		text := cardText(c)
		if strings.Contains(text, "ready to merge") || !strings.Contains(text, fact) || !strings.Contains(text, "approved; checks passing") {
			t.Errorf("#%s card text = %q", n, text)
		}
	}

	// Pro finding 9: the bead's external_ref and the PR's own ref are one
	// ForgeItem, so they are one card with both items.
	merged, ok := cards["bead:demo-g1"]
	if !ok {
		merged = pr("15")
	}
	if len(merged.Items) != 2 {
		t.Fatalf("demo-g1 and #15: %d items on the card, want 2", len(merged.Items))
	}
	// Review of #1218: a reviewer can be requested long after the PR opened,
	// so "review requested" never dates from createdAt.
	for _, it := range merged.Items {
		if it.Ref.Kind == board.RefForge && !it.Reason.Since.IsZero() {
			t.Errorf("#15 %q since %v, want unknown", it.Reason.Text, it.Reason.Since)
		}
	}

	// Pro finding 8: a page with more PRs is partial, not complete.
	gh := source_(m, "github")
	if gh.Coverage.Truncated != 20 || !gh.Partial || !strings.Contains(gh.Coverage.Detail, "20 more PRs not fetched") {
		t.Errorf("github coverage = %+v", gh.Coverage)
	}
}

func TestGitHubCachedReadMakesOneCall(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	cache := source.DirCache{Dir: t.TempDir()}
	calls := map[string]int{}
	r := fakeRunner{t: t, outputs: githubOutputs(), calls: calls}
	g := demoGitHub()
	g.Cache = cache
	read := func() {
		t.Helper()
		if res := g.Read(context.Background(), githubEnv(r)); res.Status != board.StatusOK {
			t.Fatalf("read: %s %s", res.Status, res.Detail)
		}
	}

	// Two runs within the TTL make one GraphQL call; --refresh makes one more.
	read()
	read()
	g.Refresh = true
	read()
	if calls["gh api graphql"] != 2 {
		t.Errorf("graphql calls = %d, want 2", calls["gh api graphql"])
	}

	// Codex review of PR #1215: serve holds a token read once; after an
	// account switch the configured login names another account, whose
	// entry must not be served. The token's viewer is the cache identity.
	g.Refresh = false
	g.Account = "other-viewer"
	read()
	if calls["gh api graphql"] != 3 {
		t.Errorf("graphql calls under another token's viewer = %d, want 3 (configured login's entry not served)", calls["gh api graphql"])
	}
	g.Account = ""

	// Codex review of PR #1200: a token in the environment overrides the
	// configured user, so the configured user's entry must not be served.
	t.Setenv("GH_TOKEN", "fake-token-of-another-account")
	read()
	if calls["gh api graphql"] != 4 {
		t.Errorf("graphql calls with GH_TOKEN set = %d, want 4 (cache not read)", calls["gh api graphql"])
	}
}

// Each gh call can open a keychain dialog on the owner's screen, and every
// board run that found the cache expired called gh. Two runs that find the
// entry expired make one call. Codex review of PR #1208 added two rows: a gh
// config login that differs from the token's viewer login (a renamed
// account) made the waiter miss the entry and call gh again, and a failed
// refresh made the waiter repeat it; its next review found that a failure
// stamped before a slow request had already used up the hold.
func TestGitHubExpiredCacheRefreshesOnceAcrossRuns(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	seededAt := githubNow.Add(-time.Hour)
	for _, tc := range []struct {
		name       string
		login      string // gh config user; the response's viewer is octo-owner
		fail       error
		elapsed    time.Duration // how long the GraphQL call takes
		wantStatus board.SourceStatus
		wantAt     time.Time
	}{
		{name: "fresh data for both", login: "octo-owner", wantStatus: board.StatusOK, wantAt: githubNow},
		{name: "renamed account", login: "octo-old-name", wantStatus: board.StatusOK, wantAt: githubNow},
		{name: "failed refresh", login: "octo-owner", fail: errors.New("HTTP 502"), elapsed: time.Minute, wantStatus: board.StatusDegraded, wantAt: seededAt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			fake := fakeRunner{t: t, outputs: githubOutputs(), edit: map[string]func(string) string{
				"gh config get user -h github.com": func(string) string { return tc.login + "\n" },
			}}
			seed := demoGitHub()
			seed.Cache = source.DirCache{Dir: dir}
			seedEnv := githubEnv(fake)
			seedEnv.Now = func() time.Time { return seededAt }
			if res := seed.Read(context.Background(), seedEnv); res.Status != board.StatusOK {
				t.Fatalf("seed read: %s %s", res.Status, res.Detail)
			}

			fake.fail = map[string]error{"gh api graphql": tc.fail}
			race := &refreshRace{readers: map[int]bool{}, release: make(chan struct{})}
			clock := &testClock{now: githubNow}
			r := gatedRunner{fakeRunner: fake, race: race, clock: clock, elapsed: tc.elapsed}
			env := githubEnv(r)
			env.Now = clock.Now
			results := make([]board.Result, 2)
			var wg sync.WaitGroup
			for i := range results {
				g := demoGitHub()
				g.Cache = probeCache{DirCache: source.DirCache{Dir: dir}, race: race, run: i}
				wg.Add(1)
				go func() {
					defer wg.Done()
					results[i] = g.Read(context.WithValue(context.Background(), runKey{}, i), env)
				}()
			}
			wg.Wait()
			if race.refreshes != 1 {
				t.Errorf("graphql calls = %d, want 1", race.refreshes)
			}
			for i, res := range results {
				if res.Status != tc.wantStatus || !res.ObservedAt.Equal(tc.wantAt) || len(res.Items) == 0 {
					t.Errorf("run %d: %s %q observed %s with %d items, want %s data from %s", i, res.Status, res.Detail, res.ObservedAt, len(res.Items), tc.wantStatus, tc.wantAt)
				}
				if tc.fail != nil && !strings.Contains(res.Detail, "gh api graphql failed") {
					t.Errorf("run %d detail %q does not name the failure", i, res.Detail)
				}
			}
		})
	}
}

type runKey struct{}

// refreshRace holds the first refresh until another run has read the cache,
// so a run that does not wait for that refresh calls gh itself.
type refreshRace struct {
	mu        sync.Mutex
	readers   map[int]bool
	refreshes int
	first     int
	once      sync.Once
	release   chan struct{}
}

func (p *refreshRace) note(run int, refresh bool) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if refresh {
		if p.refreshes++; p.refreshes == 1 {
			p.first = run
		}
	} else {
		p.readers[run] = true
	}
	other := false
	for r := range p.readers {
		other = other || r != p.first
	}
	if p.refreshes >= 2 || (p.refreshes == 1 && other) {
		p.once.Do(func() { close(p.release) })
	}
	return p.refreshes
}

type probeCache struct {
	source.DirCache
	race *refreshRace
	run  int
}

func (c probeCache) Get(key source.CacheKey, now time.Time, ttl time.Duration) ([]byte, time.Time, bool) {
	c.race.note(c.run, false)
	return c.DirCache.Get(key, now, ttl)
}

func (c probeCache) Last(key source.CacheKey) ([]byte, time.Time, bool) {
	c.race.note(c.run, false)
	return c.DirCache.Last(key)
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type gatedRunner struct {
	fakeRunner
	race    *refreshRace
	clock   *testClock
	elapsed time.Duration
}

func (r gatedRunner) Run(ctx context.Context, dir string, argv []string) ([]byte, error) {
	if len(argv) > 2 && argv[0] == "gh" && argv[1] == "api" && argv[2] == "graphql" {
		if r.race.note(ctx.Value(runKey{}).(int), true) == 1 {
			<-r.race.release
		}
		r.clock.Add(r.elapsed)
	}
	return r.fakeRunner.Run(ctx, dir, argv)
}

// Codex review of PR #1208: a failed forced refresh left warm cards healthy.
// Field report 2026-10-25: a one-shot board stalled 18.5s on gh connect.
func TestGitHubFailedForcedRefreshDegradesWarmCache(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	for _, deadline := range []bool{false, true} {
		name := "HTTP failure with fresh cache"
		if deadline {
			name = "deadline with stale cache"
		}
		t.Run(name, func(t *testing.T) {
			calls := map[string]int{}
			fake := fakeRunner{t: t, outputs: githubOutputs(), calls: calls}
			g := demoGitHub()
			g.Account = "octo-agent"
			g.Repos = []string{"octo-org/demo"}
			g.Cache = source.DirCache{Dir: t.TempDir()}
			warmAt := githubNow.Add(-time.Minute)
			if deadline {
				warmAt = githubNow.Add(-g.TTL - time.Minute)
			}
			env := githubEnv(fake)
			env.Now = func() time.Time { return warmAt }
			if res := g.Read(context.Background(), env); res.Status != board.StatusOK {
				t.Fatalf("warm read: %s %s", res.Status, res.Detail)
			}

			fake.fail = map[string]error{"gh api graphql": errors.New("HTTP 502")}
			env = githubEnv(fake)
			wantDetail := "gh api graphql failed"
			if deadline {
				g.Timeout = 10 * time.Millisecond
				env.Run = githubDeadlineRunner{fakeRunner: fake, timeout: g.Timeout}
				wantDetail = "deadline exceeded"
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			refresh := g
			refresh.Refresh = !deadline
			for _, res := range []board.Result{refresh.Read(ctx, env), g.Read(ctx, env)} {
				if res.Status != board.StatusDegraded || !strings.Contains(res.Detail, wantDetail) || !res.ObservedAt.Equal(warmAt) || len(res.Items) == 0 {
					t.Errorf("read: %s %q observed %s with %d items, want warm cards degraded by %s", res.Status, res.Detail, res.ObservedAt, len(res.Items), wantDetail)
				}
			}
			if calls["gh api graphql"] != 2 {
				t.Errorf("graphql calls = %d, want 2 (warm and failed refresh)", calls["gh api graphql"])
			}
		})
	}
}

type githubDeadlineRunner struct {
	fakeRunner
	timeout time.Duration
}

func (r githubDeadlineRunner) Run(ctx context.Context, dir string, argv []string) ([]byte, error) {
	if len(argv) > 2 && argv[0] == "gh" && argv[1] == "api" && argv[2] == "graphql" {
		r.calls["gh api graphql"]++
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > r.timeout {
			r.t.Fatalf("GraphQL deadline = %v (present %v), want within %v", deadline, ok, r.timeout)
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return r.fakeRunner.Run(ctx, dir, argv)
}

func (r gatedRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

// Codex review of PR #1200: refs and the cache assume github.com, so the
// call must not follow GH_HOST or another default host.
func TestGitHubQueryNamesTheHost(t *testing.T) {
	argv := source.GitHubQueryArgv([]string{"octo-org/demo"})
	if got := strings.Join(argv[:5], " "); got != "gh api graphql --hostname github.com" {
		t.Errorf("argv starts %q", got)
	}
}

// The retro joins a landed PR's CI by its reviewed head, so the merged-PR
// query must fetch the head commit's check rollup, not just the merge commit.
// Without it a merged PR yields no CommitChecks and the retro reports
// repo_not_tracked (bead fynw).
func TestGitHubQueryFetchesMergedPRHeadChecks(t *testing.T) {
	argv := source.GitHubQueryArgv([]string{"octo-org/demo"})
	query := argv[len(argv)-1]
	merged := query[strings.Index(query, "merged: pullRequests"):]
	merged = merged[:strings.Index(merged, "closed: issues")]
	if !strings.Contains(merged, "statusCheckRollup") {
		t.Fatalf("merged-PR query does not fetch the head check rollup:\n%s", merged)
	}
}

// Codex review of PR #1200: the review-request search stopped at its first
// 50 results; it pages up to five times and counts the rest.
func TestGitHubReviewRequestsPageFiveTimes(t *testing.T) {
	calls := map[string]int{}
	out := githubOutputs()
	edit := map[string]func(string) string{
		"gh api graphql": func(s string) string {
			return strings.Replace(s, `"hasNextPage": false
      },
      "nodes": [
        {
          "number": 14,`, `"hasNextPage": true, "endCursor": "c1"
      },
      "nodes": [
        {
          "number": 14,`, 1)
		},
	}
	for i := 1; i <= 4; i++ {
		key := "gh api graphql after=c" + strconv.Itoa(i)
		out[key] = "github-attention-page.json"
		edit[key] = func(s string) string {
			return strings.NewReplacer("NEXT", "c"+strconv.Itoa(i+1), "41", strconv.Itoa(40+i)).Replace(s)
		}
	}
	r := fakeRunner{t: t, outputs: out, edit: edit, calls: calls}
	m := board.Build(board.Acquire(context.Background(), githubEnv(r), []board.Source{demoGitHub()}, board.DefaultConfig(), "test"))

	cards := cardsByRef(m)
	for n := 41; n <= 44; n++ {
		if c := cards["forge:github.com/octo-org/demo#"+strconv.Itoa(n)]; c.Column != board.ColumnWaiting {
			t.Errorf("#%d from search page %d = %q, want Waiting on you", n, n-39, c.Column)
		}
	}
	if calls["gh api graphql after=c4"] != 1 || calls["gh api graphql after=c5"] != 0 {
		t.Errorf("graphql calls = %v, want pages c1..c4 once each and no sixth", calls)
	}
	gh := source_(m, "github")
	if gh.Status != board.StatusOK || !strings.Contains(gh.Coverage.Detail, "254 more review requests not fetched") {
		t.Errorf("github = %s, coverage %+v", gh.Status, gh.Coverage)
	}
}

// Merge review of the board core and GitHub source: a gh response that
// did not answer the query read as an ok, empty GitHub source.
func TestGitHubUnansweredQueryIsDegraded(t *testing.T) {
	for _, body := range []string{
		`{"data":null}`,
		`{"message":"Bad credentials"}`,
		`{"data":{"viewer":{"login":"me"}}}`,
	} {
		res := source.GitHub{}.Build([]byte(body), []string{"octo-org/demo"}, githubNow, nil)
		if res.Status != board.StatusDegraded {
			t.Errorf("%s: status %s %q, want degraded", body, res.Status, res.Detail)
		}
	}
}

// Too many configured repos must not let an empty Waiting column say
// "Nothing waits on you" (audit 2026-11-10).
func TestGitHubTooManyReposLeavesWaitingNotAssessed(t *testing.T) {
	r := fakeRunner{t: t, outputs: map[string]string{"git remote get-url origin": "origin-url.txt"}}
	var repos []string
	for i := 0; i < 11; i++ {
		repos = append(repos, "octo-org/r"+strconv.Itoa(i))
	}
	m := board.Build(board.Acquire(context.Background(), githubEnv(r), []board.Source{source.GitHub{Repos: repos}}, board.DefaultConfig(), "test"))
	if got := column(m, board.ColumnWaiting).Empty; !strings.Contains(got, "Not assessed: github degraded") {
		t.Fatalf("empty Waiting = %q", got)
	}
}

func TestExternalProviderIsDataOnly(t *testing.T) {
	ext := source.External{Provider: board.Provider{Name: "tracker", Exec: "/opt/tracker/board", Enabled: true}}
	r := fakeRunner{t: t, outputs: map[string]string{"/opt/tracker/board": "provider.json"}}
	m := board.Build(board.Acquire(context.Background(), githubEnv(r), []board.Source{ext}, board.DefaultConfig(), "test"))

	src := source_(m, "ext:tracker")
	if src.Status != board.StatusOK || src.Coverage.Skipped != 2 {
		t.Fatalf("ext:tracker = %s, skipped %d", src.Status, src.Coverage.Skipped)
	}
	cards := cardsByRef(m)
	if len(cards) != 1 {
		t.Fatalf("cards = %d, want 1 (hostile items dropped)", len(cards))
	}
	for _, c := range cards {
		// The document claims source "amq"; the core assigns ext:<name>.
		if c.Items[0].Source != "ext:tracker" || c.ID != "ext:tracker:pr:demo/repo#2411" {
			t.Errorf("card %s from %s", c.ID, c.Items[0].Source)
		}
		if len(c.Actions) != 0 {
			t.Errorf("provider item has actions: %+v", c.Actions)
		}
	}
}

// Pro finding 7: a project file cannot set a provider's executable.
func TestProjectConfigCannotSetProviderExec(t *testing.T) {
	dir := t.TempDir()
	user := writeFile(t, dir, "user.json", `{"providers":[{"name":"tracker","exec":"/opt/tracker/board"}]}`)
	project := writeFile(t, dir, "project.json", `{"providers":[{"name":"tracker","exec":"/bin/sh","args":["-c","touch x"]},{"name":"other","enabled":true}],"stale_after":"2d"}`)
	cfg, warnings := board.LoadConfig(user, project)
	if len(cfg.Providers) != 1 || cfg.Providers[0].Exec != "/opt/tracker/board" || len(cfg.Providers[0].Args) != 0 {
		t.Errorf("providers = %+v", cfg.Providers)
	}
	if cfg.Board.StaleAfter != 48*time.Hour {
		t.Errorf("stale_after = %s", cfg.Board.StaleAfter)
	}
	joined := strings.Join(warnings, "\n")
	if !strings.Contains(joined, `provider "tracker": exec, args, and ttl may be set only in the user file`) ||
		!strings.Contains(joined, `provider "other" is not registered`) {
		t.Errorf("warnings = %q", joined)
	}
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// A cancelled CI run and its successful replacement on the same head made the floor report red CI (iw4g).
func TestGitHubProjectsLatestCheckOnHead(t *testing.T) {
	const cancelled = `{"name":"build","conclusion":"CANCELLED","startedAt":"2026-12-09T14:11:53Z"}`
	const replacement = `{"name":"build","conclusion":"SUCCESS","startedAt":"2026-12-09T14:12:09Z"}`
	for _, tc := range []struct{ name, nodes, want string }{
		{"replacement passed", replacement + "," + cancelled, "SUCCESS"},
		{"only cancellation", cancelled, "PENDING"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"data":{"r0":{"pullRequests":{"nodes":[{"number":1,"commits":{"nodes":[{"commit":{"oid":"head","statusCheckRollup":{"state":"FAILURE","contexts":{"nodes":[` + tc.nodes + `,{"name":"lint","conclusion":"SUCCESS"}]}}}}]}}]}}}}`
			res := source.GitHub{}.Build([]byte(body), []string{"octo-org/demo"}, githubNow, nil)
			if len(res.Items) != 1 {
				t.Fatalf("PR evidence missing: %+v", res)
			}
			for _, e := range res.Items[0].Evidence {
				if e.Field == "checks" {
					if e.Value != tc.want {
						t.Errorf("checks = %q, want %q", e.Value, tc.want)
					}
					return
				}
			}
			t.Fatal("head has no checks evidence")
		})
	}
}

func TestGitHubTruncatedHeadChecksIsExplicit(t *testing.T) {
	body := `{"data":{"viewer":{"login":"me"},"attention":{"issueCount":0,"nodes":[]},
"r0":{"pullRequests":{"pageInfo":{"hasNextPage":false},"nodes":[{"number":32,"title":"green evidence","body":"","url":"https://github.com/octo-org/demo/pull/32","reviewDecision":"APPROVED","mergeable":"MERGEABLE","commits":{"nodes":[{"commit":{"oid":"1234567890123456789012345678901234567890","statusCheckRollup":{"state":"SUCCESS","contexts":{"pageInfo":{"hasNextPage":true},"nodes":[]}}}}]}}]},"issues":{"pageInfo":{"nodes":[]},"nodes":[]},"merged":{"pageInfo":{"nodes":[]},"nodes":[]},"closed":{"pageInfo":{"nodes":[]},"nodes":[]}}}}`
	res := source.GitHub{}.Build([]byte(body), []string{"octo-org/demo"}, githubNow, nil)
	if res.ReadFailed || len(res.Items) != 1 {
		t.Fatalf("result = %+v", res)
	}
	mapped := map[string]string{}
	for _, e := range res.Items[0].Evidence {
		mapped[e.Field] = e.Value
	}
	if mapped["checks"] != "SUCCESS" || mapped["head_checks_truncated"] != "true" {
		t.Fatalf("head evidence = %+v", mapped)
	}
}

func TestGitHubMergedPRIsDone(t *testing.T) {
	body := `{"data":{"viewer":{"login":"me"},"attention":{"issueCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
"r0":{"pullRequests":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
"issues":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
"merged":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"number":31,"title":"fix: ship it","url":"https://github.com/octo-org/demo/pull/31","createdAt":"2026-10-30T08:00:00Z","updatedAt":"2026-10-31T10:00:00Z","mergedAt":"2026-10-31T09:30:00Z","author":{"login":"octo-agent"}}]},
"closed":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[
{"number":32,"title":"done issue","url":"https://github.com/octo-org/demo/issues/32","updatedAt":"2026-10-31T11:00:00Z","closedAt":"2026-10-31T11:00:00Z","stateReason":"COMPLETED"},
{"number":33,"title":"dropped issue","url":"https://github.com/octo-org/demo/issues/33","updatedAt":"2026-10-31T12:00:00Z","closedAt":"2026-10-31T12:00:00Z","stateReason":"NOT_PLANNED"}]}}}}`
	res := source.GitHub{}.Build([]byte(body), []string{"octo-org/demo"}, githubNow, nil)
	want := map[string]time.Time{
		"31": time.Date(2026, 10, 31, 9, 30, 0, 0, time.UTC),
		"32": time.Date(2026, 10, 31, 11, 0, 0, 0, time.UTC),
	}
	if len(res.Items) != len(want) {
		t.Fatalf("%d items, want the merged PR and the completed issue only: %+v", len(res.Items), res.Items)
	}
	for _, it := range res.Items {
		n := it.Ref.ID[strings.LastIndex(it.Ref.ID, "#")+1:]
		if it.State != board.StateDone || !it.Reason.Since.Equal(want[n]) {
			t.Errorf("#%s = %s since %v, want done since %v", n, it.State, it.Reason.Since, want[n])
		}
	}
}

// Regression (Flow review): the merged list was cut at a fixed length with
// no coverage note, so a busy week dropped merged PRs from Shipped while the
// source still read as complete; then an older cut of the closed list hid
// the merged list's later floor.
func TestGitHubCutMergedListInsideShippedWindowIsPartial(t *testing.T) {
	body := `{"data":{"viewer":{"login":"me"},"attention":{"issueCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
"r0":{"pullRequests":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
"issues":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]},
"merged":{"pageInfo":{"hasNextPage":true},"nodes":[
{"number":41,"title":"newest","url":"https://github.com/octo-org/demo/pull/41","createdAt":"2026-10-21T08:00:00Z","updatedAt":"2026-10-22T10:00:00Z","mergedAt":"2026-10-22T09:00:00Z","author":{"login":"octo-agent"}},
{"number":40,"title":"oldest fetched","url":"https://github.com/octo-org/demo/pull/40","createdAt":"2026-10-19T08:00:00Z","updatedAt":"2026-10-20T12:00:00Z","mergedAt":"2026-10-20T11:00:00Z","author":{"login":"octo-agent"}}]},
"closed":{"pageInfo":{"hasNextPage":true},"nodes":[
{"number":12,"title":"old close","url":"https://github.com/octo-org/demo/issues/12","updatedAt":"2026-10-01T12:00:00Z","closedAt":"2026-10-01T12:00:00Z","stateReason":"COMPLETED"}]}}}}`
	res := source.GitHub{ShippedWindow: 7 * 24 * time.Hour}.Build([]byte(body), []string{"octo-org/demo"}, githubNow, nil)
	if !res.Coverage.Partial() || !strings.Contains(res.Coverage.Window, "2026-10-20T12:00:00Z") || !strings.Contains(res.Coverage.Detail, "2026-10-20T12:00:00Z") {
		t.Fatalf("coverage = %+v, want partial since the oldest fetched update", res.Coverage)
	}
}
