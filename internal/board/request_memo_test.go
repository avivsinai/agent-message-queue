package board

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

func TestConcurrentRequestMemoProjectionKeepsPrivateRequests(t *testing.T) {
	original := requestMessage("original", "todo", "old", "lead", []string{"worker"}, "s1", requestNow.Add(-2*time.Hour))
	successor := requestMessage("successor", "todo", "new", "lead", []string{"other"}, "s1", requestNow.Add(-time.Hour))
	settle := requestMessage("marker", "decision", "old", "lead", []string{"worker"}, "s1", requestNow, original.ID)
	settle.Labels = []string{"settled-through"}
	settle.Notify = format.NotifyPassive
	settle.Context = map[string]any{"superseded_by": successor.ID, "settlement_reason": "work moved"}
	reply := requestMessage("reply", "status", "old", "worker", []string{"lead"}, "s1", requestNow, original.ID)
	state := requestSnapshot(original, successor, settle, reply)
	state.Generation = 1
	memo := NewRequestMemo()
	const projections = 16
	models := make([]Model, projections)
	var wg sync.WaitGroup
	for i := range projections {
		wg.Add(1)
		go func() {
			defer wg.Done()
			models[i] = state.ProjectFreshCached(DefaultConfig(), requestNow, "test", Freshness{}, memo)
		}()
	}
	wg.Wait()
	cached := memo.requests[original.Key]
	if len(cached.Recipients) != 1 || len(cached.Recipients[0].DirectReplies) != 1 || cached.Recipients[0].DirectReplies[0] != reply.Key {
		t.Fatalf("concurrent projection changed the memo's private request: %+v", cached)
	}
	for _, model := range models {
		for _, request := range model.Requests.Recent {
			if request.Message.ID != original.ID {
				continue
			}
			if request.ReplacedBy == nil || request.ReplacedBy.ID != successor.ID || request.Recipients[0].DirectReplies[0] != publicMessageKey(reply.Key) {
				t.Fatalf("public request projection = %+v", request)
			}
		}
	}
}

func TestModelHistoryReportMemoCachesAndIsolatesCallers(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	until := since.Add(7 * 24 * time.Hour)
	confirmed, unconfirmed := 3, 2
	firstPass, mean, takeover, escape, falseDone := 0.5, 1.0, 0.1, 0.2, 0.3
	cost, repo, changeRate := 4.5, "repo-label", 0.25
	report := ModelsReport{
		Schema: 1, Generated: until, Window: ModelsWindow{Since: since, Until: until, Covered: true},
		Notes: []string{"original"}, Unattributed: &ModelUnattributed{DeliveredTasks: 5, Reasons: map[string]int{"seat_not_declared": 2}},
		QualityChange: &QualityChangeEvaluation{Baseline: QualityMeasurement{Rate: &changeRate}, Current: QualityMeasurement{Rate: &changeRate}},
		Models: []ModelQuality{{
			Model: "model-a", ConfirmedN: &confirmed, DeclaredUnconfirmedN: &unconfirmed,
			Rates:           ModelRates{FirstPass: &firstPass, ReworkRoundsMean: &mean, Takeover: &takeover, Escape: &escape, FalseDone: &falseDone},
			CostPerAccepted: ModelCost{Status: "available", USD: &cost},
			Tagged:          []ModelMiss{{Miss: "X1", Examples: []ModelExample{{Task: "task-1", Repo: &repo}}}},
		}},
	}
	wantJSON, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	memo := NewRequestMemo()
	computes := 0
	compute := func() (ModelsReport, error) { computes++; return report, nil }
	first, err := memo.modelHistoryReport(7, since, until, "team-v1", compute)
	if err != nil {
		t.Fatal(err)
	}
	first.Notes[0] = "changed"
	first.Unattributed.Reasons["seat_not_declared"] = 99
	*first.QualityChange.Baseline.Rate = 1
	*first.QualityChange.Current.Rate = 1
	*first.Models[0].ConfirmedN = 99
	*first.Models[0].DeclaredUnconfirmedN = 99
	*first.Models[0].Rates.FirstPass = 1
	*first.Models[0].Rates.ReworkRoundsMean = 99
	*first.Models[0].Rates.Takeover = 1
	*first.Models[0].Rates.Escape = 1
	*first.Models[0].Rates.FalseDone = 1
	*first.Models[0].CostPerAccepted.USD = 99
	*first.Models[0].Tagged[0].Examples[0].Repo = "changed"
	second, err := memo.modelHistoryReport(7, since, until, "team-v1", compute)
	if err != nil {
		t.Fatal(err)
	}
	gotJSON, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotJSON, wantJSON) || computes != 1 {
		t.Fatalf("cached report changed or recomputed: computes=%d report=%s", computes, gotJSON)
	}
	if _, err := memo.modelHistoryReport(7, since, until.Add(time.Second), "team-v1", compute); err != nil {
		t.Fatal(err)
	}
	if _, err := memo.modelHistoryReport(8, since, until, "team-v1", compute); err != nil {
		t.Fatal(err)
	}
	if _, err := memo.modelHistoryReport(8, since, until, "team-v2", compute); err != nil {
		t.Fatal(err)
	}
	if computes != 4 {
		t.Fatalf("window, generation, and team misses computed %d reports, want 4", computes)
	}
	wantErr := errors.New("history unavailable")
	if _, err := memo.modelHistoryReport(9, since, until, "team-v1", func() (ModelsReport, error) { return ModelsReport{}, wantErr }); !errors.Is(err, wantErr) {
		t.Fatalf("history error = %v, want %v", err, wantErr)
	}
	if _, err := memo.modelHistoryReport(9, since, until, "team-v1", compute); err != nil {
		t.Fatalf("failed report was cached: %v", err)
	}
	if computes != 5 {
		t.Fatalf("retry after an error did not compute: %d", computes)
	}
}

func TestModelHistoryMemoReloadsChangedTeamRecords(t *testing.T) {
	state, _, until := modelHistoryScaleFixture(t, 1)
	state.Generation = 7
	memo := NewRequestMemo()
	first := state.ProjectFreshCached(DefaultConfig(), until, "test", Freshness{}, memo)
	if first.Models == nil || first.Models.Unattributed != nil {
		t.Fatalf("initial report is not attributed: %+v", first.Models)
	}
	record := filepath.Join(state.BaseRoot, "extensions", "amq-team", "teams", "alpha.json")
	if err := os.WriteFile(record, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	second := state.ProjectFreshCached(DefaultConfig(), until, "test", Freshness{}, memo)
	if second.Models == nil || second.Models.Unattributed == nil || second.Models.Unattributed.Reasons["team_record_unreadable"] != 1 {
		t.Fatalf("same-generation team change reused stale report: %+v", second.Models)
	}
}

func TestConcurrentModelHistoryMemoReturnsIndependentModels(t *testing.T) {
	state, _, until := modelHistoryScaleFixture(t, 20)
	state.Generation = 7
	memo := NewRequestMemo()
	const projections = 16
	models := make([]Model, projections)
	var wg sync.WaitGroup
	for i := range projections {
		wg.Add(1)
		go func() {
			defer wg.Done()
			models[i] = state.ProjectFreshCached(DefaultConfig(), until, "test", Freshness{}, memo)
		}()
	}
	wg.Wait()
	for i := range models {
		if models[i].Models == nil || len(models[i].Models.Models) == 0 || !models[i].Models.Window.Since.Equal(until.Add(-modelReportWindow)) {
			t.Fatalf("projection %d lost model history: %+v", i, models[i].Models)
		}
	}
	baseline, err := json.Marshal(models[0].Models)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(models); i++ {
		models[i].Models.Models[0].Model = fmt.Sprintf("caller-%d", i)
		got, err := json.Marshal(models[0].Models)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, baseline) {
			t.Fatalf("projection %d mutated projection 0", i)
		}
	}
}

func TestPublicMessageRequestClonesReplacedBy(t *testing.T) {
	original := Request{ReplacedBy: &RequestRef{ID: "/base#successor"}}
	projected := original
	publicMessageRequest(&projected)
	if original.ReplacedBy.ID != "/base#successor" {
		t.Fatal("public projection changed the shared replacement")
	}
	if projected.ReplacedBy == original.ReplacedBy || projected.ReplacedBy.ID != publicMessageKey("/base#successor") {
		t.Fatalf("replacement was not cloned: %+v", projected.ReplacedBy)
	}
}

func TestRequestDigestMemoOncePerGenerationAndKey(t *testing.T) {
	memo := NewRequestMemo()
	computes := 0
	compute := func() string { computes++; return "digest" }
	if got := memo.digest(7, "request", compute); got != "digest" {
		t.Fatal(got)
	}
	for i := 0; i < 8; i++ {
		_ = memo.digest(7, "request", compute)
	}
	if computes != 1 {
		t.Fatalf("same generation computed %d digests, want 1", computes)
	}
	if got := memo.digest(8, "request", compute); got != "digest" || computes != 2 {
		t.Fatalf("new generation did not recompute: %q, %d", got, computes)
	}
	if got := memo.digest(8, "other-request", compute); got != "digest" || computes != 3 {
		t.Fatalf("another request did not compute independently: %q, %d", got, computes)
	}

	state := Snapshot{Generation: 7}
	index := state.requestIndexFor(memo)
	if got := state.requestIndexFor(memo); got.byID == nil || len(got.byID) != len(index.byID) {
		t.Fatal("request index was not reused by the retained generation")
	}
	copy := state
	_ = copy.requestIndexFor(memo)

	state = requestSnapshot(requestMessage("boundary", "review_request", "work", "lead", []string{"worker"}, "s1", requestNow))
	state.Generation = 8
	early := state.RequestViewCached(requestNow, memo)
	late := state.RequestViewCached(requestNow.Add(RequestWindow+time.Second), memo)
	if len(early.Recent) != 1 || len(late.Older) != 1 {
		t.Fatalf("age buckets did not follow the projection clock: early=%+v late=%+v", early, late)
	}
	a, b := early.Recent[0], late.Older[0]
	if a.EvidenceDigest == "" || a.EvidenceDigest != b.EvidenceDigest ||
		!reflect.DeepEqual(a.Sender, b.Sender) || !reflect.DeepEqual(a.Recipients, b.Recipients) ||
		!reflect.DeepEqual(a.Tasks, b.Tasks) {
		t.Fatalf("observed evidence changed at the age boundary: %+v != %+v", a, b)
	}
}
