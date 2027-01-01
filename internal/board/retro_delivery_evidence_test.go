package board

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/plan"
)

func TestRetroDeliveryRequiresExactFullSHA(t *testing.T) {
	for _, test := range []struct {
		name, delivered, observed string
	}{
		{name: "shared prefix", delivered: strings.Repeat("a", 39) + "1", observed: strings.Repeat("a", 39) + "2"},
		{name: "replaced head", delivered: strings.Repeat("a", 40), observed: strings.Repeat("b", 40)},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			modelHistoryEvent(t, &state, created, "d-exact-sha", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-exact-sha", test.delivered, "S"), "task:t-exact-sha")
			retroDeliveryAddGitHub(t, &state, created, []CommitChecks{{Repository: "octo-org/demo", SHA: test.observed, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS"}}}})
			until := created.Add(90 * time.Minute)
			row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-exact-sha")
			if row.CI != nil || !slices.Contains(row.Reasons, "sha_not_observed") {
				t.Fatalf("different full SHA inherited CI: %+v", row)
			}
		})
	}
}

func TestRetroDeliveryRetriesAreOrderIndependent(t *testing.T) {
	sha := strings.Repeat("c", 40)
	base := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	runs := []CheckRun{
		{ID: 101, Name: "test", Conclusion: "FAILURE", StartedAt: base, Workflow: "ci.yml", App: "github-actions"},
		{ID: 102, Name: "test", Conclusion: "FAILURE", StartedAt: base.Add(time.Minute), Workflow: "ci.yml", App: "github-actions"},
		{ID: 103, Name: "test", Conclusion: "SUCCESS", StartedAt: base.Add(2 * time.Minute), Workflow: "ci.yml", App: "github-actions"},
		{ID: 201, Name: "lint", Conclusion: "SUCCESS", StartedAt: base, Workflow: "ci.yml", App: "github-actions"},
		{ID: 301, Name: "test", Conclusion: "SUCCESS", StartedAt: base, Workflow: "other.yml", App: "github-actions"},
	}
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 40; i++ {
		first, second := slices.Clone(runs), slices.Clone(runs)
		rng.Shuffle(len(first), func(i, j int) { first[i], first[j] = first[j], first[i] })
		rng.Shuffle(len(second), func(i, j int) { second[i], second[j] = second[j], second[i] })
		index := newRetroDeliveryCIIndex([]NamedResult{{Name: "github", Result: Result{
			RepositoryRoots: map[string]string{"/fixture/repository": "octo-org/demo"},
			CommitChecks: []CommitChecks{
				{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS", Runs: first},
				{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS", Runs: second},
			},
		}}})
		result := index.lookup("octo-org/demo", sha)
		if result.ci == nil || result.ci.Verdict != "SUCCESS" || result.ci.Retries == nil || *result.ci.Retries != 2 {
			t.Fatalf("shuffle %d changed CI or retry identity: %+v", i, result)
		}
	}
}

func TestRetroDeliveryCIConflictsAndCoverage(t *testing.T) {
	sha, started := strings.Repeat("d", 40), time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name        string
		commits     []CommitChecks
		wantVerdict string
		wantRetries int
		wantReason  string
	}{
		{
			name: "expected is pending", wantVerdict: "PENDING", wantRetries: 0,
			commits: []CommitChecks{{Repository: "octo-org/demo", SHA: sha, Verdict: "EXPECTED", Runs: []CheckRun{{ID: 1, Name: "test"}}}},
		},
		{
			name: "unknown aggregate verdict", wantReason: "ci_unavailable",
			commits: []CommitChecks{{Repository: "octo-org/demo", SHA: sha, Verdict: "MYSTERY", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS"}}}},
		},
		{
			name: "same run has conflicting conclusions", wantRetries: -1, wantReason: "ambiguous_checks",
			commits: []CommitChecks{
				{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "FAILURE", StartedAt: started}}},
				{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS", StartedAt: started}}},
			},
		},
		{
			name: "commit verdicts conflict", wantRetries: -1, wantReason: "ambiguous_checks",
			commits: []CommitChecks{
				{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS"},
				{Repository: "octo-org/demo", SHA: sha, Verdict: "PENDING"},
			},
		},
		{
			name: "truncation makes retries unknown", wantVerdict: "SUCCESS", wantRetries: -1, wantReason: "checks_truncated",
			commits: []CommitChecks{{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS", Truncated: true, Runs: []CheckRun{
				{ID: 1, Name: "test", Conclusion: "FAILURE", StartedAt: started},
				{ID: 2, Name: "test", Conclusion: "SUCCESS", StartedAt: started.Add(time.Minute)},
			}}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			index := newRetroDeliveryCIIndex([]NamedResult{{Name: "github", Result: Result{
				RepositoryRoots: map[string]string{"/fixture/repository": "octo-org/demo"}, CommitChecks: test.commits,
			}}})
			result := index.lookup("octo-org/demo", sha)
			if test.wantVerdict == "" {
				if result.ci != nil || !slices.Contains(result.reasons, test.wantReason) {
					t.Fatalf("conflicting evidence produced CI: %+v", result)
				}
				return
			}
			if result.ci == nil || result.ci.Verdict != test.wantVerdict {
				t.Fatalf("CI verdict = %+v, want %s", result, test.wantVerdict)
			}
			if test.wantRetries < 0 {
				if result.ci.Retries != nil || !slices.Contains(result.reasons, test.wantReason) {
					t.Fatalf("unknown retries/reasons = %+v/%v", result.ci.Retries, result.reasons)
				}
			} else if result.ci.Retries == nil || *result.ci.Retries != test.wantRetries {
				t.Fatalf("retries = %v, want %d", result.ci.Retries, test.wantRetries)
			}
		})
	}
}

func TestRetroDeliveryRetryOrderCannotCycle(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-cycle", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-cycle", sha, "S"), "task:t-cycle")
	retroDeliveryAddGitHub(t, &state, created, []CommitChecks{{Repository: "octo-org/demo", SHA: sha, Verdict: "PENDING", Runs: []CheckRun{
		{ID: 10, Name: "test", Conclusion: "SUCCESS", StartedAt: created.Add(32 * time.Minute)},
		{ID: 11, Name: "test"},
		{ID: 12, Name: "test", Conclusion: "FAILURE", StartedAt: created.Add(31 * time.Minute)},
	}}})
	view := state.Retro(created.Add(10*time.Minute), created.Add(90*time.Minute), DefaultConfig())
	if view.Delivery == nil || len(view.Delivery.Rows) != 1 {
		t.Fatalf("cycle delivery rows = %+v", view.Delivery)
	}
	row := view.Delivery.Rows[0]
	if row.CI == nil || row.CI.Verdict != "PENDING" || row.CI.Retries == nil || *row.CI.Retries != 2 {
		t.Fatalf("cycle CI = %+v reasons=%v", row.CI, row.Reasons)
	}
}

func TestRetroDeliveryRetryCountDoesNotDependOnRunOrder(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	base := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	for trial := 0; trial < 200; trial++ {
		instances := map[retroDeliveryCheckInstance]CheckRun{}
		for i, count := 0, 1+rng.Intn(8); i < count; i++ {
			started := []time.Time{{}, base, base.Add(time.Minute)}[rng.Intn(3)]
			created := []time.Time{{}, base, base.Add(2 * time.Minute)}[rng.Intn(3)]
			run := CheckRun{ID: int64(rng.Intn(5)), Name: "test", StartedAt: started, CreatedAt: created,
				Conclusion: []string{"", "SUCCESS", "FAILURE"}[rng.Intn(3)]}
			instances[retroDeliveryCheckInstance{id: run.ID, startedAt: started, createdAt: created}] = run
		}
		retries, _, ambiguous := retroDeliveryRetries(map[retroDeliveryCheckGroup]map[retroDeliveryCheckInstance]CheckRun{{Name: "test"}: instances})
		if ambiguous || retries != len(instances)-1 {
			t.Fatalf("trial %d retries = %d, ambiguous = %t for %d runs", trial, retries, ambiguous, len(instances))
		}
	}
	if _, _, ambiguous := retroDeliveryRetries(map[retroDeliveryCheckGroup]map[retroDeliveryCheckInstance]CheckRun{{Name: "test"}: {}}); !ambiguous {
		t.Fatal("empty check group did not degrade to ambiguous")
	}
}

func retroDeliveryScaleSnapshot(t *testing.T, n int) (Snapshot, time.Time) {
	t.Helper()
	state, created := modelHistoryFixture(t)
	for i := 0; i < n; i++ {
		session, coder, lead := "alpha", "alpha-1", "alpha-lead"
		if i%2 == 1 {
			session, coder, lead = "beta", "beta-1", "beta-lead"
		}
		task := fmt.Sprintf("t-%d", i)
		sha := fmt.Sprintf("%040x", i+1)
		modelHistoryEvent(t, &state, created, "d-"+task, session, coder, "handoff", 2*i+1, modelHistoryDelivery(task, sha, "S"), "task:"+task)
		modelHistoryEvent(t, &state, created, "r-"+task, session, lead, "review_response", 2*i+2, modelHistoryReview(task, "pass", 1, false), "task:"+task)
	}
	return state, created
}

// retroDeliveryScaleSnapshot builds n delivered+reviewed tasks split across two
// sessions; retroDeliveryScaleUses gives the first seat n model uses.
func retroDeliveryScaleUses(state *Snapshot, created time.Time, n int) {
	use := state.ModelUses["alpha/alpha-1"][0]
	uses := make([]usage.ModelUse, n)
	for i := range uses {
		use.From = created.Add(time.Duration(20*i) * time.Minute)
		use.To = use.From.Add(10 * time.Minute)
		uses[i] = use
	}
	state.ModelUses["alpha/alpha-1"] = uses
}

func TestRetroDelivery10kWithModelUsesStaysBounded(t *testing.T) {
	small, smallCreated := retroDeliveryScaleSnapshot(t, 1000)
	retroDeliveryScaleUses(&small, smallCreated, 100)
	smallNow := smallCreated.Add(2010 * time.Minute)
	state, created := retroDeliveryScaleSnapshot(t, 10000)
	retroDeliveryScaleUses(&state, created, 1000)
	period := time.Duration(20010) * time.Minute
	now := created.Add(period)
	if view := state.retroRange(created, now, time.Time{}, DefaultConfig()); view.Delivery != nil {
		t.Fatal("fix-check retro range built unused delivery evidence")
	}
	// Deterministic linearity bound: allocations scale with input, not wall
	// time. The wall-time ratio this replaced flaked on loaded CI runners
	// (bead kmvs): best-of-3 of a ~15ms 1k read landed a lucky sample while the
	// ~600ms 10k read was preempted, inflating the ratio past 30 even though
	// the code is linear (5-run ratios 11-12 both at #2280 b8575f54 and at
	// main). TotalAlloc is stable to <0.1% across runs and immune to CPU
	// preemption, so the ratio cannot flake.
	smallAlloc := measureAllocBytes(func() { small.Retro(smallCreated, smallNow, DefaultConfig()) })
	alloc := measureAllocBytes(func() { state.Retro(created, now, DefaultConfig()) })
	if smallAlloc == 0 {
		smallAlloc = 1
	}
	// 10x input must stay near-linear. Observed ratio ~10.5 (1k~12.4MB,
	// 10k~129MB); 20 leaves 2x headroom while still catching a superlinear
	// regression (a quadratic path would allocate ~100x).
	if ratio := float64(alloc) / float64(smallAlloc); ratio >= 20 {
		t.Fatalf("retro allocation is not near-linear: 1k=%d 10k=%d ratio=%.1f", smallAlloc, alloc, ratio)
	}
	t.Logf("retro scale: 1k=%d bytes 10k=%d bytes ratio=%.1f", smallAlloc, alloc, float64(alloc)/float64(smallAlloc))
	view := state.Retro(created, now, DefaultConfig())
	if view.Delivery == nil {
		t.Fatal("public retro lost delivery evidence")
	}
	reviewed := 0
	for _, row := range view.Delivery.Rows {
		if row.Review != nil {
			reviewed++
		}
	}
	if len(view.Delivery.Rows) != 10000 || reviewed != 10000 {
		t.Fatalf("scale regression dropped evidence: rows=%d reviewed=%d", len(view.Delivery.Rows), reviewed)
	}
	smallFix := RetroFixBaseline{Event: RetroFixEvent, Metric: RetroMetricClosed, Seat: "alpha-1", BaselineWindow: BaselineWindow{Started: smallCreated, Period: 2010 * time.Minute}}
	fix := RetroFixBaseline{Event: RetroFixEvent, Metric: RetroMetricClosed, Seat: "alpha-1", BaselineWindow: BaselineWindow{Started: created, Period: period}}
	smallFixAlloc := measureAllocBytes(func() {
		if _, err := small.VerifyRetroFix(smallFix, DefaultConfig(), smallNow.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	})
	fixAlloc := measureAllocBytes(func() {
		if _, err := state.VerifyRetroFix(fix, DefaultConfig(), now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	})
	if smallFixAlloc == 0 {
		smallFixAlloc = 1
	}
	if ratio := float64(fixAlloc) / float64(smallFixAlloc); ratio >= 20 {
		t.Fatalf("fix-check allocation is not near-linear: 1k=%d 10k=%d ratio=%.1f", smallFixAlloc, fixAlloc, ratio)
	}
	t.Logf("fix-check scale: 1k=%d bytes 10k=%d bytes ratio=%.1f", smallFixAlloc, fixAlloc, float64(fixAlloc)/float64(smallFixAlloc))
}

func TestRetroDeliveryFailedCachedCIWithoutRoots(t *testing.T) {
	cachedSHA, newSHA := strings.Repeat("e", 40), strings.Repeat("a", 40)
	index := newRetroDeliveryCIIndex([]NamedResult{{Name: "github", Result: Result{
		ReadFailed:   true,
		CommitChecks: []CommitChecks{{Repository: "octo-org/demo", SHA: cachedSHA, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS"}}}},
	}}})
	cached := index.lookup("octo-org/demo", cachedSHA)
	if cached.ci == nil || !slices.Contains(cached.reasons, "ci_stale") {
		t.Fatalf("cached commit without roots lost its failed-read state: %+v", cached)
	}
	missing := index.lookup("octo-org/demo", newSHA)
	if missing.ci != nil || !slices.Contains(missing.reasons, "ci_unavailable") {
		t.Fatalf("new SHA without roots was not unavailable: %+v", missing)
	}
}

// A landed delivery records the reviewed head and land target; CI runs on the
// head, not the squash-merge commit, so the retro must join checks by head.
func TestRetroDeliveryJoinsCIByReviewedHead(t *testing.T) {
	state, created := modelHistoryFixture(t)
	mergeSHA, headSHA := strings.Repeat("a", 40), strings.Repeat("f", 40)
	context := modelHistoryDelivery("t-head-ci", mergeSHA, "S")
	context["head"] = headSHA
	context["repository"] = "octo-org/demo"
	modelHistoryEvent(t, &state, created, "d-head-ci", "alpha", "codex-lead", "status", 30, context, "task:t-head-ci")
	// CI is observed only on the reviewed head, never on the merge commit.
	retroDeliveryAddGitHub(t, &state, created, []CommitChecks{
		{Repository: "octo-org/demo", SHA: headSHA, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS"}}},
	})
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-head-ci")
	if row.CI == nil || row.CI.Verdict != "SUCCESS" {
		t.Fatalf("delivery did not join CI by reviewed head: %+v", row)
	}
	if row.Repository == nil || *row.Repository != "octo-org/demo" {
		t.Fatalf("delivery did not use the land target repository: %+v", row)
	}
}

// A reviewed event emitted by the landing actor still attributes the review to
// the seat whose GO the land verified.
func TestRetroDeliveryReviewUsesRecordedReviewer(t *testing.T) {
	state, created := modelHistoryFixture(t)
	mergeSHA := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-rev", "alpha", "codex-lead", "status", 30, modelHistoryDelivery("t-rev", mergeSHA, "S"), "task:t-rev")
	review := modelHistoryReview("t-rev", "pass", 1, false)
	review["reviewer"] = "alpha-lead"
	modelHistoryEvent(t, &state, created, "r-rev", "alpha", "codex-lead", "status", 31, review, "task:t-rev")
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-rev")
	if row.Review == nil || row.Review.Reviewer != "alpha-lead" {
		t.Fatalf("review not attributed to the recorded reviewer: %+v", row)
	}
}

// #2328: the final GO preceded the merge and the land-time review record.
// The retro must surface that actual approval time separately from the record.
func TestRetroDeliveryShowsFinalGOTimeSeparateFromRecord(t *testing.T) {
	state, created := modelHistoryFixture(t)
	mergeSHA := strings.Repeat("b", 40)
	head := strings.Repeat("a", 40)
	delivery := modelHistoryDelivery("t-go", mergeSHA, "S")
	delivery["head"] = head // exact pre-merge head
	modelHistoryEvent(t, &state, created, "d-go", "alpha", "alpha-1", "status", 30, delivery, "task:t-go")
	state.Tasks = map[string]Task{"t-go": {ID: "t-go", Title: "GO task", Fact: Item{State: StateDone, UpdatedAt: created}}}
	// Land-time review record at minute 31 (no self-reported approval field).
	review := modelHistoryReview("t-go", "pass", 1, false)
	review["reviewer"] = "codex-lead"
	review["sha"] = mergeSHA
	modelHistoryEvent(t, &state, created, "r-go", "alpha", "codex-lead", "status", 31, review, "task:t-go")
	// The actual typed handoff naming the exact pre-merge head, and the typed
	// GO review_response created 391 s before the land record.
	goAt := created.Add(31*time.Minute - 391*time.Second)
	state.Messages["models#req-go"] = Message{
		Namespace: "models", Key: "models#req-go", Root: state.BaseRoot, ID: "req-go",
		Session: "alpha", From: "alpha-1", To: []string{"codex-lead"}, Kind: "review_request",
		Thread: "p2p/alpha-1__codex-lead", Created: created.Add(20 * time.Minute).Format(time.RFC3339Nano),
		Copies: []MessageCopy{{Session: "alpha", Agents: []string{"alpha-1", "codex-lead"}}},
		Context: map[string]any{
			"handoff":  map[string]any{"commit": head, "reviewer": "codex-lead"},
			"task_ref": "t-go",
		},
	}
	state.Messages["models#resp-go"] = Message{
		Namespace: "models", Key: "models#resp-go", Root: state.BaseRoot, ID: "resp-go",
		Session: "alpha", From: "codex-lead", To: []string{"alpha-1"}, Kind: "review_response",
		Thread: "p2p/alpha-1__codex-lead", Refs: []string{"req-go"},
		Created: goAt.Format(time.RFC3339Nano),
		Copies:  []MessageCopy{{Session: "alpha", Agents: []string{"alpha-1", "codex-lead"}}},
		Context: map[string]any{
			"review_verdict": map[string]any{"verdict": "go", "commit": head},
		},
	}
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-go")
	if row.Review == nil {
		t.Fatalf("missing review: %+v", row)
	}
	if row.Review.ApprovedAt == nil {
		t.Fatalf("approved_at not surfaced: %+v", row.Review)
	}
	if got, want := row.Review.ApprovedAt.UTC(), goAt.UTC(); !got.Equal(want) {
		t.Fatalf("approved_at = %v, want %v", got, want)
	}
	// The approval precedes the land-time record; the duration is never negative.
	if row.Review.ApprovedAt.After(row.Review.ReviewedAt) {
		t.Fatalf("approved_at %v after reviewed_at %v", row.Review.ApprovedAt, row.Review.ReviewedAt)
	}
	if row.Review.ReviewedAt.Sub(*row.Review.ApprovedAt) != 391*time.Second {
		t.Fatalf("approval-to-record gap = %v, want 391s", row.Review.ReviewedAt.Sub(*row.Review.ApprovedAt))
	}
	var passes int
	for _, history := range planDeliveryHistory(row, "host", newPlanSeatIdentity("host", nil), nil, nil) {
		if history.Kind == plan.Inspect && history.Pass != nil && *history.Pass {
			passes++
			if !history.StartedAt.Equal(goAt) {
				t.Errorf("final GO outcome time = %v, want typed response %v", history.StartedAt, goAt)
			}
		}
	}
	if passes != 1 {
		t.Fatalf("final GO outcomes = %d, want one direct verdict plus a public land record", passes)
	}
}

// A later reviewer without typed GO proof displaces an earlier approval on the
// same round and merge; the earlier approval time must not leak to the new
// reviewer.
func TestRetroDeliveryApprovalBindsToSelectedReviewer(t *testing.T) {
	state, created := modelHistoryFixture(t)
	mergeSHA := strings.Repeat("d", 40)
	delivery := modelHistoryDelivery("t-bind", mergeSHA, "S")
	delivery["head"] = strings.Repeat("e", 40)
	modelHistoryEvent(t, &state, created, "d-bind", "alpha", "alpha-1", "status", 30, delivery, "task:t-bind")
	head := strings.Repeat("e", 40)
	state.Tasks = map[string]Task{"t-bind": {ID: "t-bind", Title: "bind", Fact: Item{State: StateDone, UpdatedAt: created}}}
	// alpha-2 supplies a real typed GO at minute 24 on the exact head.
	state.Messages["models#req-bind"] = Message{
		Namespace: "models", Key: "models#req-bind", Root: state.BaseRoot, ID: "req-bind",
		Session: "alpha", From: "alpha-1", To: []string{"alpha-2"}, Kind: "review_request",
		Thread: "p2p/alpha-1__alpha-2", Created: created.Add(23 * time.Minute).Format(time.RFC3339Nano),
		Copies:  []MessageCopy{{Session: "alpha", Agents: []string{"alpha-1", "alpha-2"}}},
		Context: map[string]any{"handoff": map[string]any{"commit": head, "reviewer": "alpha-2"}, "task_ref": "t-bind"},
	}
	state.Messages["models#resp-bind"] = Message{
		Namespace: "models", Key: "models#resp-bind", Root: state.BaseRoot, ID: "resp-bind",
		Session: "alpha", From: "alpha-2", To: []string{"alpha-1"}, Kind: "review_response",
		Thread: "p2p/alpha-1__alpha-2", Refs: []string{"req-bind"},
		Created: created.Add(24 * time.Minute).Format(time.RFC3339Nano),
		Copies:  []MessageCopy{{Session: "alpha", Agents: []string{"alpha-1", "alpha-2"}}},
		Context: map[string]any{"review_verdict": map[string]any{"verdict": "go", "commit": head}},
	}
	r1 := modelHistoryReview("t-bind", "pass", 1, false)
	r1["reviewer"] = "alpha-2"
	r1["sha"] = mergeSHA
	modelHistoryEvent(t, &state, created, "r-bind-1", "alpha", "alpha-2", "status", 31, r1, "task:t-bind")
	// alpha-3 records the same round/merge later without an approval.
	r2 := modelHistoryReview("t-bind", "pass", 1, false)
	r2["reviewer"] = "alpha-3"
	r2["sha"] = mergeSHA
	modelHistoryEvent(t, &state, created, "r-bind-2", "alpha", "alpha-3", "status", 32, r2, "task:t-bind")
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-bind")
	if row.Review == nil {
		t.Fatalf("missing review: %+v", row)
	}
	if row.Review.Reviewer != "alpha-3" {
		t.Fatalf("selected reviewer = %q, want alpha-3", row.Review.Reviewer)
	}
	if row.Review.ApprovedAt != nil {
		t.Fatalf("alpha-2 approval leaked to alpha-3: %v", row.Review.ApprovedAt)
	}
}

// The approval join keys on the opener's task_ref (the delivery's task label),
// not the resolved internal task ID, so an internal ID differing from its alias
// still matches; a ref naming two tasks, a second distinct GO response, or a
// conflicting verdict on the same head all stay null.
func TestRetroDeliveryApprovalEvidenceAmbiguity(t *testing.T) {
	for _, scenario := range []string{"alias", "beadsAlias", "beadsRetired", "beadsRetiredOnly", "sameTask", "attachmentOnly", "tasks", "beadsCollision", "duplicate", "conflict"} {
		t.Run(scenario, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			mergeSHA := strings.Repeat("b", 40)
			head := strings.Repeat("a", 40)
			delivery := modelHistoryDelivery("t-go", mergeSHA, "S")
			delivery["head"] = head
			modelHistoryEvent(t, &state, created, "d-go", "alpha", "alpha-1", "status", 30, delivery, "task:t-go")
			state.Tasks = map[string]Task{"t-go": {ID: "t-go", Title: "GO task", Fact: Item{State: StateDone, UpdatedAt: created}}}
			review := modelHistoryReview("t-go", "pass", 1, false)
			review["reviewer"] = "codex-lead"
			review["sha"] = mergeSHA
			modelHistoryEvent(t, &state, created, "r-go", "alpha", "codex-lead", "status", 31, review, "task:t-go")
			goAt := created.Add(31*time.Minute - 391*time.Second)
			state.Messages["models#req-go"] = Message{
				Namespace: "models", Key: "models#req-go", Root: state.BaseRoot, ID: "req-go",
				Session: "alpha", From: "alpha-1", To: []string{"codex-lead"}, Kind: "review_request",
				Thread: "p2p/alpha-1__codex-lead", Created: created.Add(20 * time.Minute).Format(time.RFC3339Nano),
				Copies: []MessageCopy{{Session: "alpha", Agents: []string{"alpha-1", "codex-lead"}}},
				Context: map[string]any{
					"handoff":  map[string]any{"commit": head, "reviewer": "codex-lead"},
					"task_ref": "t-go",
				},
			}
			state.Messages["models#resp-go"] = Message{
				Namespace: "models", Key: "models#resp-go", Root: state.BaseRoot, ID: "resp-go",
				Session: "alpha", From: "codex-lead", To: []string{"alpha-1"}, Kind: "review_response",
				Thread: "p2p/alpha-1__codex-lead", Refs: []string{"req-go"},
				Created: goAt.Format(time.RFC3339Nano),
				Copies:  []MessageCopy{{Session: "alpha", Agents: []string{"alpha-1", "codex-lead"}}},
				Context: map[string]any{"review_verdict": map[string]any{"verdict": "go", "commit": head}},
			}
			switch scenario {
			case "alias":
				state.Tasks = map[string]Task{"task-generated": {ID: "task-generated", Aliases: []string{"t-go"}, Fact: Item{State: StateDone, UpdatedAt: created}}}
			case "beadsAlias":
				// Production shape: the task's only alias is the fully-qualified
				// beads identity, while the handoff carries the bare item id as
				// task_ref. The bare id must still resolve to the one task.
				state.Tasks = map[string]Task{"task-generated": {ID: "task-generated", Aliases: []string{"beads:/work/.beads/embeddeddolt:t-go"}, Fact: Item{State: StateDone, UpdatedAt: created}}}
			case "sameTask":
				// A context.task_ref binding plus an attachment to the SAME task
				// must not disqualify the unique task.
				state.Tasks = map[string]Task{"task-generated": {ID: "task-generated", Aliases: []string{"t-go"}, Attachments: []string{"models#req-go"}, Fact: Item{State: StateDone, UpdatedAt: created}}}
			case "attachmentOnly":
				// task_ref t-go is unresolved; the only binding is an attachment
				// to an unrelated task. No context.task_ref binding, so no approval.
				state.Tasks = map[string]Task{"other": {ID: "other", Attachments: []string{"models#req-go"}, Fact: Item{State: StateDone, UpdatedAt: created}}}
			case "tasks":
				state.Tasks["other"] = Task{ID: "other", Aliases: []string{"t-go"}, Fact: Item{State: StateDone, UpdatedAt: created}}
			case "beadsCollision":
				// Two beads stores both holding item id t-go: the bare ref maps to
				// two tasks, so it stays ambiguous and must not approve.
				state.Tasks = map[string]Task{
					"task-a": {ID: "task-a", Aliases: []string{"beads:/work/one/.beads:t-go"}, Fact: Item{State: StateDone, UpdatedAt: created}},
					"task-b": {ID: "task-b", Aliases: []string{"beads:/work/two/.beads:t-go"}, Fact: Item{State: StateDone, UpdatedAt: created}},
				}
			case "beadsRetired":
				// Live shape: two beads namespaces both held item id t-go, but the
				// second store was retired (its alias fact is Missing). A retired
				// alias is historical, not a current binding target, so the bare ref
				// must resolve to only the active task and approve rather than stay
				// ambiguous. Retirement is per-alias, so mark the fact Missing.
				state.Tasks = map[string]Task{
					"task-a": {ID: "task-a", Aliases: []string{"beads:/work/one/.beads:t-go"}, Fact: Item{State: StateDone, UpdatedAt: created}},
					"task-b": {ID: "task-b", Aliases: []string{"beads:/work/two/.beads:t-go"}, Fact: Item{State: StateDone, UpdatedAt: created}},
				}
				state.Facts = map[string]AliasFact{"beads:/work/two/.beads:t-go": {Alias: "beads:/work/two/.beads:t-go", Missing: true}}
			case "beadsRetiredOnly":
				// Historical-only edge: a single retired task holds the bare id and
				// no active task does. The bare ref still resolves to that one
				// historical task (unambiguous), so it must approve rather than drop
				// the binding.
				state.Tasks = map[string]Task{
					"task-b": {ID: "task-b", Aliases: []string{"beads:/work/two/.beads:t-go"}, Fact: Item{State: StateDone, UpdatedAt: created}},
				}
				state.Facts = map[string]AliasFact{"beads:/work/two/.beads:t-go": {Alias: "beads:/work/two/.beads:t-go", Missing: true}}
			case "duplicate", "conflict":
				q, r := state.Messages["models#req-go"], state.Messages["models#resp-go"]
				q.Key, q.ID = "models#q2", "q2"
				r.Key, r.ID, r.Refs = "models#r2", "r2", []string{"q2"}
				if scenario == "conflict" {
					r.Created = created.Add(26 * time.Minute).Format(time.RFC3339Nano)
					r.Context = map[string]any{"review_verdict": map[string]any{"verdict": "changes_requested", "commit": head}}
				}
				state.Messages[q.Key] = q
				state.Messages[r.Key] = r
			}
			until := created.Add(90 * time.Minute)
			row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-go")
			if scenario == "alias" || scenario == "beadsAlias" || scenario == "beadsRetired" || scenario == "beadsRetiredOnly" || scenario == "sameTask" {
				if row.Review == nil || row.Review.ApprovedAt == nil {
					t.Fatalf("%s: unique task_ref equal to the delivery task must approve with a distinct internal ID: %+v", scenario, row.Review)
				}
				return
			}
			if row.Review != nil && row.Review.ApprovedAt != nil {
				t.Fatalf("%s: ambiguous or conflicting evidence must stay null, got %v", scenario, row.Review.ApprovedAt)
			}
		})
	}
}

// A bare task_ref names a task in the sender's own project. A request that
// arrives from another project must not bind a local task through the bare
// bead item id; only a local request resolves the bare ref against local
// beads aliases.
func TestRequestIndexBareBeadRefIsLocalOnly(t *testing.T) {
	local := Message{Key: "ns#local", ID: "local", Namespace: "ns", Kind: "review_request", From: "builder", Context: map[string]any{"task_ref": "t-go"}}
	foreign := Message{Key: "ns#foreign", ID: "foreign", Namespace: "ns", Kind: "review_request", From: "builder", FromProject: "other", Context: map[string]any{"task_ref": "t-go"}}
	s := Snapshot{
		Messages: map[string]Message{local.Key: local, foreign.Key: foreign},
		Tasks:    map[string]Task{"task-local": {ID: "task-local", Aliases: []string{"beads:/work/local/.beads:t-go"}}},
	}
	x := newRequestIndex(s)
	if got := x.tasks[foreign.Key]; len(got) > 0 {
		t.Fatalf("foreign request bound a local task through the bare ref: %+v", got)
	}
	got := x.tasks[local.Key]
	if len(got) != 1 || got[0].TaskID != "task-local" || got[0].Binding != "context.task_ref" {
		t.Fatalf("local request did not resolve the bare bead ref to the local task: %+v", got)
	}
}

func TestRetroDeliveryApprovedAtUnknownWhenMissing(t *testing.T) {
	state, created := modelHistoryFixture(t)
	mergeSHA := strings.Repeat("c", 40)
	modelHistoryEvent(t, &state, created, "d-noappr", "alpha", "alpha-1", "status", 30, modelHistoryDelivery("t-noappr", mergeSHA, "S"), "task:t-noappr")
	// No approved_at: the field stays null, never zero or the record time.
	review := modelHistoryReview("t-noappr", "pass", 1, false)
	review["reviewer"] = "codex-lead"
	modelHistoryEvent(t, &state, created, "r-noappr", "alpha", "codex-lead", "status", 31, review, "task:t-noappr")
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-noappr")
	if row.Review == nil {
		t.Fatalf("missing review: %+v", row)
	}
	if row.Review.ApprovedAt != nil {
		t.Fatalf("approved_at should be null when not recorded, got %v", row.Review.ApprovedAt)
	}
}

func TestRetroDeliverySavedSnapshotWithMainTeamRecordJoinsCI(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-saved-ci", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-saved-ci", sha, "S"), "task:t-saved-ci")
	retroDeliveryAddGitHub(t, &state, created, []CommitChecks{{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS", StartedAt: created}}}})
	// modelHistoryFixture writes the existing main team-record schema. Cross
	// the published snapshot JSON boundary without refreshing team or CI data.
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	var restored Snapshot
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, restored.deliveryHistory(created.Add(10*time.Minute), until, until), "d-saved-ci")
	if row.CI == nil || row.CI.Verdict != "SUCCESS" || row.RepoLabel == nil || *row.RepoLabel != "repo" {
		t.Fatalf("saved main-shaped team or CI evidence did not join: %+v", row)
	}
}

func TestRetroDeliveryDoesNotReadEvidenceAfterCallerClock(t *testing.T) {
	for _, test := range []struct {
		name   string
		minute int
	}{{name: "at caller clock", minute: 90}, {name: "after caller clock", minute: 95}} {
		t.Run(test.name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			modelHistoryEvent(t, &state, created, "delivery-future-clock", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("task-future-clock", strings.Repeat("a", 40), "S"), "task:task-future-clock")
			modelHistoryEvent(t, &state, created, "review-future-clock", "alpha", "alpha-lead", "review_response", test.minute, modelHistoryReview("task-future-clock", "pass", 1, false), "task:task-future-clock")
			report := state.deliveryHistory(created.Add(10*time.Minute), created.Add(90*time.Minute), created.Add(90*time.Minute))
			row := retroDeliveryRow(t, report, "delivery-future-clock")
			if row.Review != nil || row.Reasons[0] != "not_reviewed" {
				t.Fatalf("review at or after the caller clock escaped: %+v", row)
			}
		})
	}
}

func TestRetroDeliveryReviewDoesNotCrossSession(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-session-a", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-session", strings.Repeat("a", 40), "S"), "task:t-session")
	modelHistoryEvent(t, &state, created, "r-session-b", "beta", "beta-lead", "review_response", 31, modelHistoryReview("t-session", "pass", 1, false), "task:t-session")
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-session-a")
	if row.Review != nil || !slices.Contains(row.Reasons, "not_reviewed") {
		t.Fatalf("beta review joined alpha delivery: %+v", row)
	}
}

func TestRetroDeliveryLaterSessionDoesNotStealReview(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-owner-a", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-owner", strings.Repeat("a", 40), "S"), "task:t-owner")
	modelHistoryEvent(t, &state, created, "d-owner-b", "beta", "beta-1", "handoff", 31, modelHistoryDelivery("t-owner", strings.Repeat("b", 40), "M"), "task:t-owner")
	modelHistoryEvent(t, &state, created, "r-owner-a", "alpha", "alpha-lead", "review_response", 32, modelHistoryReview("t-owner", "fix", 1, false), "task:t-owner")
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	a, b := retroDeliveryRow(t, report, "d-owner-a"), retroDeliveryRow(t, report, "d-owner-b")
	if a.Review == nil || a.Review.Verdict != "fix" {
		t.Fatalf("alpha lost its own review: %+v", a)
	}
	if b.Review != nil {
		t.Fatalf("alpha review moved to beta delivery: %+v", b)
	}
}

func TestRetroDeliveryCopiedReviewSettlesOneDeliveryInStableOrder(t *testing.T) {
	for _, test := range []struct {
		name string
		// reviewSHA binds the review to one exact merge. Empty keeps the legacy
		// time/copy-order behavior (alpha wins); the beta SHA must select beta
		// in either copy order.
		reviewSHA string
		copies    []string
		wantBeta  bool
	}{
		{name: "legacy alpha first", copies: []string{"gamma", "alpha", "beta"}},
		{name: "legacy beta first", copies: []string{"beta", "gamma", "alpha"}},
		{name: "sha selects beta, alpha first", reviewSHA: strings.Repeat("b", 40), copies: []string{"gamma", "alpha", "beta"}, wantBeta: true},
		{name: "sha selects beta, beta first", reviewSHA: strings.Repeat("b", 40), copies: []string{"beta", "gamma", "alpha"}, wantBeta: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			modelHistoryEvent(t, &state, created, "d-copy-alpha", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-copy", strings.Repeat("a", 40), "S"), "task:t-copy")
			modelHistoryEvent(t, &state, created, "d-copy-beta", "beta", "beta-1", "handoff", 31, modelHistoryDelivery("t-copy", strings.Repeat("b", 40), "M"), "task:t-copy")
			modelHistoryEvent(t, &state, created, "r-copy", "gamma", "alpha-lead", "review_response", 32, modelHistoryReview("t-copy", "pass", 1, false), "task:t-copy")
			review := state.Messages[state.BaseRoot+"#r-copy"]
			if test.reviewSHA != "" {
				review.Context["sha"] = test.reviewSHA
			}
			for _, session := range test.copies {
				review.Copies = append(review.Copies, MessageCopy{Root: state.BaseRoot, Session: session})
			}
			state.Messages[review.Key] = review
			until := created.Add(90 * time.Minute)
			report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
			joined := 0
			for _, row := range report.Rows {
				if row.Review != nil {
					joined++
				}
			}
			alpha := retroDeliveryRow(t, report, "d-copy-alpha").Review
			beta := retroDeliveryRow(t, report, "d-copy-beta").Review
			if joined != 1 {
				t.Fatalf("copied review joined %d deliveries, want exactly 1: %+v", joined, report.Rows)
			}
			if test.wantBeta && (alpha != nil || beta == nil) {
				t.Fatalf("SHA-bound review did not select beta in copy order %v: alpha=%+v beta=%+v", test.copies, alpha, beta)
			}
			if !test.wantBeta && (alpha == nil || beta != nil) {
				t.Fatalf("legacy copied review did not select alpha in copy order %v: alpha=%+v beta=%+v", test.copies, alpha, beta)
			}
		})
	}
}

func TestRetroDeliveryOmitsIncompleteSHAWithoutMovingReview(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-incomplete-a", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-incomplete", "short", "S"), "task:t-incomplete")
	modelHistoryEvent(t, &state, created, "r-incomplete-b", "beta", "beta-lead", "review_response", 31, modelHistoryReview("t-incomplete", "pass", 1, false), "task:t-incomplete")
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	if len(report.Rows) != 0 || report.OmittedTasks != 1 || report.OmittedReasons["invalid_sha"] != 1 {
		t.Fatalf("invalid-SHA delivery was not excluded: %+v", report)
	}
}

func TestRetroDeliveryOutOfCohortScopeOwnsReview(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-before-alpha", "alpha", "alpha-1", "handoff", 20, modelHistoryDelivery("t-before", strings.Repeat("a", 40), "S"), "task:t-before")
	modelHistoryEvent(t, &state, created, "d-inside-beta", "beta", "beta-1", "handoff", 40, modelHistoryDelivery("t-before", strings.Repeat("b", 40), "M"), "task:t-before")
	modelHistoryEvent(t, &state, created, "r-before", "gamma", "alpha-lead", "review_response", 50, modelHistoryReview("t-before", "pass", 1, false), "task:t-before")
	review := state.Messages[state.BaseRoot+"#r-before"]
	review.Copies = []MessageCopy{{Root: state.BaseRoot, Session: "beta"}, {Root: state.BaseRoot, Session: "alpha"}}
	state.Messages[review.Key] = review
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(30*time.Minute), until, until)
	if len(report.Rows) != 1 || retroDeliveryRow(t, report, "d-inside-beta").Review != nil {
		t.Fatalf("out-of-cohort alpha did not retain review ownership: %+v", report.Rows)
	}
}

func TestRetroDeliveryUnjoinableScopeOwnsReview(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-unlinked-alpha", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-unlinked", strings.Repeat("a", 40), "S"))
	modelHistoryEvent(t, &state, created, "d-linked-beta", "beta", "beta-1", "handoff", 31, modelHistoryDelivery("t-unlinked", strings.Repeat("b", 40), "M"), "task:t-unlinked")
	modelHistoryEvent(t, &state, created, "r-unlinked", "gamma", "alpha-lead", "review_response", 32, modelHistoryReview("t-unlinked", "pass", 1, false), "task:t-unlinked")
	review := state.Messages[state.BaseRoot+"#r-unlinked"]
	review.Copies = []MessageCopy{{Root: state.BaseRoot, Session: "beta"}, {Root: state.BaseRoot, Session: "alpha"}}
	state.Messages[review.Key] = review
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	alpha, beta := retroDeliveryRow(t, report, "d-unlinked-alpha"), retroDeliveryRow(t, report, "d-linked-beta")
	if alpha.Review != nil || beta.Review != nil || !slices.Contains(alpha.Reasons, "task_link_unavailable") {
		t.Fatalf("unjoinable alpha did not retain review ownership: alpha=%+v beta=%+v", alpha, beta)
	}
}

func TestRetroDeliveryExcludesDeliveryAtUntil(t *testing.T) {
	state, created := modelHistoryFixture(t)
	until := created.Add(90 * time.Minute)
	modelHistoryEvent(t, &state, created, "d-before-until", "alpha", "alpha-1", "handoff", 89, modelHistoryDelivery("t-before-until", strings.Repeat("a", 40), "S"), "task:t-before-until")
	modelHistoryEvent(t, &state, created, "d-at-until", "alpha", "alpha-1", "handoff", 90, modelHistoryDelivery("t-at-until", strings.Repeat("b", 40), "S"), "task:t-at-until")
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until.Add(time.Hour))
	if len(report.Rows) != 1 || report.Rows[0].DeliveryEventID != "d-before-until" {
		t.Fatalf("delivery at until entered the closed cohort: %+v", report.Rows)
	}
}

func TestRetroDeliverySameInstantNewDeliveryBlocksPriorReview(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-old", "alpha", "alpha-1", "handoff", 20, modelHistoryDelivery("t-same-instant", strings.Repeat("a", 40), "S"), "task:t-same-instant")
	modelHistoryEvent(t, &state, created, "d-new", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-same-instant", strings.Repeat("b", 40), "M"), "task:t-same-instant")
	modelHistoryEvent(t, &state, created, "r-same-instant", "alpha", "alpha-lead", "review_response", 30, modelHistoryReview("t-same-instant", "pass", 1, false), "task:t-same-instant")
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	for _, row := range report.Rows {
		if row.Review != nil {
			t.Fatalf("same-instant review joined a delivery: %+v", report.Rows)
		}
	}
}

func TestRetroDeliveryReviewJoinsCopyInAnotherRoot(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-cross-root", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-cross-root", strings.Repeat("a", 40), "S"), "task:t-cross-root")
	modelHistorySetScope(t, &state, state.BaseRoot+"#d-cross-root", "/physical/alpha", "alpha")
	modelHistoryEvent(t, &state, created, "r-cross-root", "reviewer", "alpha-lead", "review_response", 31, modelHistoryReview("t-cross-root", "pass", 1, false), "task:t-cross-root")
	review := modelHistorySetScope(t, &state, state.BaseRoot+"#r-cross-root", "/physical/reviewer", "reviewer")
	review.Copies = append(review.Copies, MessageCopy{Root: "/physical/alpha", Session: "alpha"})
	state.Messages[review.Key] = review
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-cross-root")
	if row.Review == nil || row.Review.Verdict != "pass" {
		t.Fatalf("review did not join its physical root copy: %+v", row)
	}
}

func TestRetroDeliverySameMessageIDAcrossNamespaces(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "shared-delivery", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("task-shared-a", strings.Repeat("a", 40), "S"), "task:task-shared-a")
	modelHistoryEvent(t, &state, created, "shared-review", "alpha", "alpha-lead", "review_response", 31, modelHistoryReview("task-shared-a", "pass", 1, false), "task:task-shared-a")
	rootB := state.BaseRoot + "-other"
	deliveryB := state.Messages[state.BaseRoot+"#shared-delivery"]
	deliveryB.Key, deliveryB.Root, deliveryB.Namespace = rootB+"#shared-delivery", rootB, "other"
	deliveryB.Session, deliveryB.From = "beta", "beta-1"
	deliveryB.Context = modelHistoryDelivery("task-shared-b", strings.Repeat("b", 40), "M")
	deliveryB.Labels = []string{"task:task-shared-b"}
	state.Messages[deliveryB.Key] = deliveryB
	reviewB := state.Messages[state.BaseRoot+"#shared-review"]
	reviewB.Key, reviewB.Root, reviewB.Namespace = rootB+"#shared-review", rootB, "other"
	reviewB.Session, reviewB.From = "beta", "beta-lead"
	reviewB.Context = modelHistoryReview("task-shared-b", "fix", 1, false)
	reviewB.Labels = []string{"task:task-shared-b"}
	state.Messages[reviewB.Key] = reviewB

	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	rows := map[string]RetroDeliveryRow{}
	for _, row := range report.Rows {
		rows[row.Task] = row
	}
	if len(rows) != 2 {
		t.Fatalf("same native ID in another namespace lost a delivery: %+v", report.Rows)
	}
	if rows["task-shared-a"].Review == nil || rows["task-shared-a"].Review.Verdict != "pass" {
		t.Fatalf("session A review = %+v, want pass", rows["task-shared-a"].Review)
	}
	if rows["task-shared-b"].Review == nil || rows["task-shared-b"].Review.Verdict != "fix" {
		t.Fatalf("session B review = %+v, want fix", rows["task-shared-b"].Review)
	}
}

func TestRetroDeliveryDeduplicatesIdenticalClaims(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	for _, id := range []string{"d-duplicate-a", "d-duplicate-b"} {
		modelHistoryEvent(t, &state, created, id, "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-duplicate", sha, "S"), "task:t-duplicate")
	}
	modelHistoryEvent(t, &state, created, "r-duplicate", "alpha", "alpha-lead", "review_response", 31, modelHistoryReview("t-duplicate", "pass", 1, false), "task:t-duplicate")
	retroDeliveryAddGitHub(t, &state, created, []CommitChecks{{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS", Runs: []CheckRun{{ID: 1, Name: "test", Conclusion: "SUCCESS"}}}})
	until := created.Add(90 * time.Minute)
	report := state.deliveryHistory(created.Add(10*time.Minute), until, until)
	if len(report.Rows) != 1 || report.Rows[0].DeliveryEventID != "d-duplicate-a" || report.Rows[0].Review == nil {
		t.Fatalf("identical claims were not deduplicated: %+v", report.Rows)
	}
	if len(report.Seats) != 1 || report.Seats[0].CI.Total != 1 || report.Seats[0].Reviews.Total != 1 {
		t.Fatalf("duplicate claims inflated coverage: %+v", report.Seats)
	}
}

func TestRetroDeliveryReviewRequiresExactTaskEvidence(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-linked", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-linked", sha, "S"), "task:t-linked")
	modelHistoryEvent(t, &state, created, "r-unlinked", "alpha", "alpha-lead", "review_response", 31, modelHistoryReview("t-linked", "pass", 1, false))
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-linked")
	if row.Review != nil || !slices.Contains(row.Reasons, "not_reviewed") {
		t.Fatalf("review without the exact task label joined: %+v", row)
	}
}

func TestRetroDeliveryLaterDeliveryOwnsLaterReview(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-in-cohort", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-reset", strings.Repeat("a", 40), "S"), "task:t-reset")
	modelHistoryEvent(t, &state, created, "d-outside-cohort", "alpha", "alpha-1", "handoff", 45, modelHistoryDelivery("t-reset", strings.Repeat("b", 40), "S"), "task:t-reset")
	modelHistoryEvent(t, &state, created, "r-outside-cohort", "alpha", "alpha-lead", "review_response", 50, modelHistoryReview("t-reset", "pass", 1, false), "task:t-reset")
	report := state.deliveryHistory(created.Add(10*time.Minute), created.Add(40*time.Minute), created.Add(90*time.Minute))
	row := retroDeliveryRow(t, report, "d-in-cohort")
	if row.Review != nil {
		t.Fatalf("review of a later delivery joined the cohort delivery: %+v", row.Review)
	}
}

func TestRetroDeliveryRefusesAmbiguousRepository(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-ambiguous-repo", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-ambiguous-repo", sha, "S"), "task:t-ambiguous-repo")
	alpha, _ := state.declaredModelAt(state.newModelAttributionContext(), usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, created.Add(30*time.Minute))
	for i, repository := range []string{"octo-org/demo", "octo-org/other"} {
		state.Input.Results = append(state.Input.Results, NamedResult{Name: "github-" + repository, Result: Result{
			Status: StatusOK, RepositoryRoots: map[string]string{*alpha.Repo: repository},
			CommitChecks: []CommitChecks{{Repository: repository, SHA: sha, Verdict: "SUCCESS", Runs: []CheckRun{{ID: int64(i + 1), Name: "test", Conclusion: "SUCCESS"}}}},
		}})
	}
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-ambiguous-repo")
	if row.Repository != nil || row.CI != nil || !slices.Contains(row.Reasons, "repo_ambiguous") {
		t.Fatalf("ambiguous repository declaration joined CI: %+v", row)
	}
}

func TestRetroDeliveryReportsUndeclaredRepository(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-undeclared-repo", "alpha", "other-worker", "handoff", 30, modelHistoryDelivery("t-undeclared-repo", strings.Repeat("a", 40), "S"), "task:t-undeclared-repo")
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-undeclared-repo")
	if row.RepoLabel != nil || row.Repository != nil || row.CI != nil || !slices.Contains(row.Reasons, "repo_not_declared") {
		t.Fatalf("undeclared repository was inferred: %+v", row)
	}
}

func TestRetroDeliveryRejectsCredentialedRepositoryEvidence(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-private-a", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-private-a", sha, "S"), "task:t-private-a")
	modelHistoryEvent(t, &state, created, "d-private-b", "beta", "beta-1", "handoff", 31, modelHistoryDelivery("t-private-b", sha, "S"), "task:t-private-b")
	alpha, _ := state.declaredModelAt(state.newModelAttributionContext(), usage.RosterKey{Session: "alpha", Handle: "alpha-1"}, created.Add(30*time.Minute))
	remote := "https://usr:fixture-secret-token@github.com/octo-org/demo"
	state.Input.Results = append(state.Input.Results, NamedResult{Name: "github", Result: Result{
		Status: StatusOK, RepositoryRoots: map[string]string{*alpha.Repo: remote, "/fixture/planted-home": "octo-org/demo"},
		CommitChecks: []CommitChecks{{Repository: remote, SHA: sha, Verdict: "SUCCESS"}},
	}})
	until := created.Add(90 * time.Minute)
	data, err := json.Marshal(state.deliveryHistory(created.Add(10*time.Minute), until, until))
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"fixture-secret-token", "user:", "/fixture/planted-home", state.BaseRoot, *alpha.Repo, "native-"} {
		if strings.Contains(string(data), private) {
			t.Errorf("report leaked %q: %s", private, data)
		}
	}
}

// A land-recorded review binds to its delivery by merge SHA, so a review
// recorded before its delivery (a retried partial send) still joins and the
// retro does not report not_reviewed.
func TestRetroDeliveryReviewBeforeDeliveryJoinsBySHA(t *testing.T) {
	state, created := modelHistoryFixture(t)
	mergeSHA := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-order", "alpha", "codex-lead", "status", 30, modelHistoryDelivery("t-order", mergeSHA, "S"), "task:t-order")
	review := modelHistoryReview("t-order", "pass", 1, false)
	review["reviewer"] = "alpha-lead"
	review["sha"] = mergeSHA
	modelHistoryEvent(t, &state, created, "r-order", "alpha", "codex-lead", "status", 29, review, "task:t-order")
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-order")
	if row.Review == nil || row.Review.Reviewer != "alpha-lead" {
		t.Fatalf("review recorded before delivery did not join by SHA: %+v", row)
	}
}

// A reviewer value that is not a valid handle is dropped, never attributed.
func TestRetroDeliveryInvalidReviewerNotAttributed(t *testing.T) {
	state, created := modelHistoryFixture(t)
	mergeSHA := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-bad-rev", "alpha", "codex-lead", "status", 30, modelHistoryDelivery("t-bad-rev", mergeSHA, "S"), "task:t-bad-rev")
	review := modelHistoryReview("t-bad-rev", "pass", 1, false)
	review["reviewer"] = "Not A Valid Handle!"
	review["sha"] = mergeSHA
	modelHistoryEvent(t, &state, created, "r-bad-rev", "alpha", "codex-lead", "status", 29, review, "task:t-bad-rev")
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-bad-rev")
	if row.Review != nil && row.Review.Reviewer == "Not A Valid Handle!" {
		t.Fatalf("invalid reviewer was attributed: %+v", row.Review)
	}
}

// A review carrying a merge SHA that matches no delivery of the task must not
// be attributed to any delivery; it never falls back to time ownership.
func TestRetroDeliveryDifferentMerge(t *testing.T) {
	state, created := modelHistoryFixture(t)
	mergeSHA := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-order", "alpha", "codex-lead", "status", 30, modelHistoryDelivery("t-order", mergeSHA, "S"), "task:t-order")
	review := modelHistoryReview("t-order", "pass", 1, false)
	review["reviewer"] = "alpha-lead"
	review["sha"] = strings.Repeat("b", 40)
	modelHistoryEvent(t, &state, created, "r-order", "alpha", "codex-lead", "status", 31, review, "task:t-order")
	until := created.Add(90 * time.Minute)
	row := retroDeliveryRow(t, state.deliveryHistory(created.Add(10*time.Minute), until, until), "d-order")
	if row.Review != nil {
		t.Fatalf("different merge attributed: %+v", row.Review)
	}
}
