//go:build darwin || linux

package launch

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Round 2 review: an older or interrupted write leaves facts unlinked. A
// rollback must drop them, not relink them to the restored approval.
func TestRestoreSeatReplaceTrustDropsUnlinkedPreviousFacts(t *testing.T) {
	project := t.TempDir()
	requestA := resumeFactsRequest(project)
	store, err := OpenTrustStore(t.TempDir(), project)
	if err != nil {
		t.Fatal(err)
	}
	requestA.TrustStore = store
	factsA := declarationTrustFacts(requestA)
	recordA := TrustRecord{SemanticDigest: testDigest('a')}
	if err := store.ReplaceWithFacts(recordA, &factsA); err != nil {
		t.Fatal(err)
	}
	recordB := TrustRecord{SemanticDigest: testDigest('b')}
	if err := store.Replace(recordB); err != nil {
		t.Fatal(err)
	}
	requestB := requestA
	requestB.Config.Agents[0].Command[2] = "config-b-model"
	previous, found, legacy, err := readSeatReplaceTrustRecord(store)
	if err != nil || !found {
		t.Fatalf("read restored approval = found %v, %v", found, err)
	}
	previousFacts, err := store.readFacts()
	if err != nil || previousFacts == nil {
		t.Fatalf("read old facts = %#v, %v", previousFacts, err)
	}
	result := SeatReplaceResult{trustApproval: &seatReplaceTrustApproval{
		previous: previous, previousFacts: previousFacts, previousFound: found, previousLegacy: legacy, written: true,
	}}
	if err := restoreSeatReplaceTrust(SeatReplaceRequest{TrustStore: store}, &result); err != nil {
		t.Fatal(err)
	}
	factsAfter, err := store.readFacts()
	if err != nil || factsAfter != nil {
		t.Fatalf("rollback relinked old facts = %#v, %v", factsAfter, err)
	}
	matched, refusal := CheckResumeDeclaration(requestB)
	if matched || refusal != nil {
		t.Fatalf("exact restored plan refused = matched %v, %#v", matched, refusal)
	}
}

// Review finding: confirmed trust was lost when a replacement failed after
// dispatch, so its rerun refused to resume.
func TestReplaceSeatConfirmedTrustSurvivesUnconfirmedDispatch(t *testing.T) {
	t.Run("retained pane", func(t *testing.T) {
		f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
		f.backend.healthTimeout, f.backend.healthPoll = 20*time.Millisecond, time.Millisecond
		f.onRespawn = func(pane, nonce string) string {
			v := f.panes[pane]
			v.generation, v.dead, v.deadTime, v.panePID = nonce, false, "", 2147483645
			return "dispatched"
		}
		first := ReplaceSeat(f.req)
		if first.ExitCode != 6 || first.Reason != "seat_replace_unconfirmed" || first.SeatGeneration == "" {
			t.Fatalf("first replacement = %+v", first)
		}
		f.ackReplacement("coder", "%11", first.SeatGeneration, 2147483645)
		second := ReplaceSeat(f.req)
		if second.ExitCode != 0 || second.Outcome != "replaced" || second.SeatGeneration != first.SeatGeneration || len(f.respawned) != 1 {
			t.Fatalf("resumed replacement = %+v remedy=%s respawned=%v", second, seatRemedy(second), f.respawned)
		}
		facts, err := f.req.TrustStore.readFacts()
		if err != nil || facts == nil || len(facts.Models) != 2 {
			t.Fatalf("written seat replacement facts = %#v, %v", facts, err)
		}
	})

	t.Run("absent pane path B", func(t *testing.T) {
		f := newPathBSeatFixture(t, false)
		if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: testDigest('b')}); err != nil {
			t.Fatal(err)
		}
		f.onNewWindow = func(string, string, string) {}
		req := f.req
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		req.Context = ctx
		first := ReplaceSeat(req)
		if first.ExitCode != 6 || first.Reason != "seat_replace_unconfirmed" || first.SeatGeneration == "" || len(f.created) != 1 {
			t.Fatalf("first path B replacement = %+v created=%v", first, f.created)
		}
		f.ackPathBReplacement("coder", f.created[0], first.SeatGeneration)
		second := ReplaceSeat(f.req)
		if second.ExitCode != 0 || second.Outcome != "replaced" || second.SeatGeneration != first.SeatGeneration || len(f.created) != 1 {
			t.Fatalf("resumed path B replacement = %+v remedy=%s created=%v", second, seatRemedy(second), f.created)
		}
	})
}

// Review finding: a refusal after the declaration write must restore the
// declaration and leave trust.json unchanged.
func TestReplaceSeatRefusalAfterDeclarationWriteRestoresDeclarationAndTrust(t *testing.T) {
	f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
	path := filepath.Join(t.TempDir(), "launch.json")
	data := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["claude","--model","old"]}]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.req.Config = mustParseProjectConfig(t, path)
	f.req.DeclarationPath, f.req.Model = path, "new-model"
	f.req.ReloadConfig = func() (ProjectConfig, error) { return ParseProjectConfig(path, data) }
	if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: testDigest('c')}); err != nil {
		t.Fatal(err)
	}
	trustBefore, err := os.ReadFile(f.req.TrustStore.Path())
	if err != nil {
		t.Fatal(err)
	}
	f.req.Stop = true
	f.req.PlanStopSeats = func(StopSeatsRequest) (StopSeatPlan, string, string, error) {
		return removeStopSeatPlan{apply: func([]LayoutCloseTarget, func() error) (string, string, error) {
			return "", "", errors.New("stop refused after declaration write")
		}}, "", "", nil
	}
	result := ReplaceSeat(f.req)
	if result.ExitCode != 6 || result.Reason != "wake_retire_failed" || len(f.respawned) != 0 {
		t.Fatalf("post-declaration refusal = %+v respawned=%v", result, f.respawned)
	}
	declarationAfter, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(declarationAfter, data) {
		t.Fatalf("declaration changed after refusal\nbefore: %s\nafter:  %s", data, declarationAfter)
	}
	trustAfter, err := os.ReadFile(f.req.TrustStore.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(trustAfter, trustBefore) {
		t.Fatalf("trust record changed after refusal\nbefore: %s\nafter:  %s", trustBefore, trustAfter)
	}
}

// Review finding: a pre-effect state refusal must restore the trust record
// written at dispatch in its original session or project scope.
func TestReplaceSeatStateChangeRestoresConfirmedTrust(t *testing.T) {
	for _, scope := range []string{"session", "project", "none"} {
		t.Run(scope, func(t *testing.T) {
			f := newSeatReplaceFixture(t, []string{"lead", "coder"}, "coder")
			path := filepath.Join(t.TempDir(), "launch.json")
			data := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["claude","--model","old"]}]}`)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			f.req.Config = mustParseProjectConfig(t, path)
			f.req.DeclarationPath, f.req.Model = path, "new-model"
			f.req.ReloadConfig = func() (ProjectConfig, error) { return ParseProjectConfig(path, data) }
			previousDigest := testDigest('d')
			var trustBefore []byte
			switch scope {
			case "session":
				if err := f.req.TrustStore.Replace(TrustRecord{SemanticDigest: previousDigest}); err != nil {
					t.Fatal(err)
				}
				var err error
				trustBefore, err = os.ReadFile(f.req.TrustStore.Path())
				if err != nil {
					t.Fatal(err)
				}
			case "project":
				projectTrust, err := OpenTrustStore(f.req.TrustStore.stateDir, f.req.ProjectRoot)
				if err != nil {
					t.Fatal(err)
				}
				if err := projectTrust.Replace(TrustRecord{SemanticDigest: previousDigest}); err != nil {
					t.Fatal(err)
				}
				if _, trusted, err := f.req.TrustStore.loadForDigests(testDigest('e'), previousDigest); err != nil || !trusted {
					t.Fatalf("project grant before rollback: trusted=%t err=%v", trusted, err)
				}
			}
			f.onRespawn = func(string, string) string { return "refused" }
			result := ReplaceSeat(f.req)
			if result.ExitCode != 6 || result.Reason != "seat_state_changed" {
				t.Fatalf("state-change refusal = %+v", result)
			}
			declarationAfter, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(declarationAfter, data) {
				t.Fatalf("declaration changed after state refusal\nbefore: %s\nafter:  %s", data, declarationAfter)
			}
			if scope == "session" {
				trustAfter, err := os.ReadFile(f.req.TrustStore.Path())
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(trustAfter, trustBefore) {
					t.Fatalf("trust record changed after state refusal\nbefore: %s\nafter:  %s", trustBefore, trustAfter)
				}
			} else if _, err := os.Stat(f.req.TrustStore.Path()); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("session trust exists after %s-scope rollback: %v", scope, err)
			}
			if scope == "project" {
				if _, trusted, err := f.req.TrustStore.loadForDigests(testDigest('e'), previousDigest); err != nil || !trusted {
					t.Fatalf("project grant after rollback: trusted=%t err=%v", trusted, err)
				}
			}
		})
	}
}

// Review finding: a trust write failure was marked dispatched, which kept the
// declaration and claimed that the seat was replaced before any terminal action.
func TestReplaceSeatTrustWriteFailurePrecedesDispatch(t *testing.T) {
	f := newPathBSeatFixture(t, false)
	path := filepath.Join(t.TempDir(), "launch.json")
	data := []byte(`{"schema":1,"agents":[{"handle":"lead","command":["claude"]},{"handle":"coder","command":["claude","--model","old"]}]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.req.Config = mustParseProjectConfig(t, path)
	f.req.DeclarationPath, f.req.Model = path, "new-model"
	f.req.ReloadConfig = func() (ProjectConfig, error) { return ParseProjectConfig(path, data) }
	blockedTrustDir := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blockedTrustDir, []byte("block trust writes"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.req.CrashHook = func(stage string) error {
		if stage == "seat_pathb_staged" {
			f.req.TrustStore.dir = blockedTrustDir
		}
		return nil
	}
	result := ReplaceSeat(f.req)
	if result.ExitCode != 6 || result.Reason != "trust_state_unwritable" || len(f.created) != 0 {
		t.Fatalf("trust write refusal = %+v created=%v", result, f.created)
	}
	journal, err := LoadJournal(f.req.Root)
	if err != nil {
		t.Fatal(err)
	}
	if journal.SeatOp == nil || journal.SeatOp.Dispatched {
		t.Fatalf("trust write failure was dispatched: %+v", journal.SeatOp)
	}
	declarationAfter, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(declarationAfter, data) {
		t.Fatalf("declaration changed after trust write refusal\nbefore: %s\nafter:  %s", data, declarationAfter)
	}
	if remedy := seatRemedy(result); strings.Contains(remedy, "seat was replaced") {
		t.Fatalf("pre-dispatch remedy claims replacement: %s", remedy)
	}
}
