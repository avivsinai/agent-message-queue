//go:build darwin || linux

package launch

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestReplaceSeatGateSkipsAbandonAndSettlement(t *testing.T) {
	newFailedUngatedReplacement := func(t *testing.T) *seatReplaceFixture {
		t.Helper()
		fixture := newSeatReplaceFixture(t, []string{"lead", "codex"}, "codex")
		fixture.req.Config.Agents[1].Adapter = CodexProvider
		fixture.req.Config.Agents[1].Command = []string{CodexProvider}
		fixture.req.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}
		providerBin := filepath.Join(filepath.SplitList(os.Getenv("PATH"))[0], CodexProvider)
		if err := os.WriteFile(providerBin, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		_, _, digest, _, _, err := buildSeatReplaceFreshPlan(fixture.req, fixture.req.Config, fixture.req.AMQPath, testConversationID)
		if err != nil {
			t.Fatal(err)
		}
		if err := fixture.req.TrustStore.Replace(TrustRecord{SemanticDigest: digest}); err != nil {
			t.Fatal(err)
		}
		fixture.onRespawn = func(pane, nonce string) string {
			view := fixture.panes[pane]
			view.generation = nonce
			view.dead = true
			view.deadTime = "99999"
			return "dispatched"
		}
		if result := ReplaceSeat(fixture.req); result.ExitCode != 6 || result.Reason != "seat_replace_exited_unconfirmed" {
			t.Fatalf("failed replacement = %#v", result)
		}
		config := []byte(`{"version":1,"agents":["lead","codex"],"one_way_actions":{"enabled":true}}`)
		if err := os.WriteFile(filepath.Join(fixture.req.Root.Base(), "meta", "config.json"), config, 0o600); err != nil {
			t.Fatal(err)
		}
		return fixture
	}

	t.Run("abandon-failed", func(t *testing.T) {
		fixture := newFailedUngatedReplacement(t)
		var warning bytes.Buffer
		req := fixture.req
		req.AbandonFailed = true
		req.GateWarningOutput = &warning
		if result := ReplaceSeat(req); result.ExitCode != 0 || result.Outcome != "abandoned_failed" {
			t.Fatalf("abandonment = %#v", result)
		}
		if warning.Len() != 0 {
			t.Fatalf("abandonment emitted gate warning %q", warning.String())
		}
	})

	t.Run("settling-absent replay", func(t *testing.T) {
		fixture := newFailedUngatedReplacement(t)
		var warning bytes.Buffer
		crash := fixture.req
		crash.AbandonFailed = true
		crash.GateWarningOutput = &warning
		crash.CrashHook = func(stage string) error {
			if stage == "seat_settling_journal_written" {
				return errors.New("stop before settlement")
			}
			return nil
		}
		if result := ReplaceSeat(crash); result.ExitCode != 6 {
			t.Fatalf("interrupted abandonment = %#v", result)
		}
		journal, present, err := loadOptionalJournal(fixture.req.Root)
		if err != nil || !present || journal.SeatOp == nil || journal.SeatOp.Phase != SeatOpPhaseSettlingAbsent {
			t.Fatalf("settlement journal = %#v, present = %t, err = %v", journal, present, err)
		}
		replay := fixture.req
		replay.GateWarningOutput = &warning
		if result := ReplaceSeat(replay); result.ExitCode != 0 || result.Outcome != "abandoned_failed" {
			t.Fatalf("settlement replay = %#v", result)
		}
		if warning.Len() != 0 {
			t.Fatalf("settlement emitted gate warning %q", warning.String())
		}
	})

	t.Run("mutated journal abandonment", func(t *testing.T) {
		fixture := newRexSeatFixture(t, []string{"lead", "codex"}, "codex", false)
		crash := fixture.replace
		crash.CrashHook = func(stage string) error {
			if stage == "seat_rex_mutated" {
				return errors.New("stop after mutation")
			}
			return nil
		}
		if result := ReplaceSeat(crash); result.ExitCode != 6 || result.Reason != "crash_injected" {
			t.Fatalf("interrupted replacement = %#v", result)
		}
		journal, present, err := loadOptionalJournal(fixture.replace.Root)
		if err != nil || !present || journal.SeatOp == nil || journal.SeatOp.Phase != SeatOpPhaseMutated {
			t.Fatalf("mutated journal = %#v, present = %t, err = %v", journal, present, err)
		}
		newBlock := "block:" + strings.TrimPrefix(journal.SeatOp.NewResource, rexBlockPrefix)
		tab := fixture.base.fake.launched()
		tab.Panes = slices.DeleteFunc(tab.Panes, func(p fakeRexPane) bool { return p.ID == newBlock })

		fixture.replace.Config.Agents[1].Adapter = CodexProvider
		fixture.replace.Config.Agents[1].Command = []string{CodexProvider}
		fixture.replace.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}
		config := []byte(`{"version":1,"agents":["lead","codex"],"one_way_actions":{"enabled":true}}`)
		if err := os.WriteFile(filepath.Join(fixture.replace.Root.Base(), "meta", "config.json"), config, 0o600); err != nil {
			t.Fatal(err)
		}
		var warning bytes.Buffer
		abandon := fixture.replace
		abandon.AbandonFailed = true
		abandon.GateWarningOutput = &warning
		if result := ReplaceSeat(abandon); result.ExitCode != 0 || result.Outcome != "abandoned_failed" {
			t.Fatalf("mutated journal abandonment = %#v", result)
		}
		if warning.Len() != 0 {
			t.Fatalf("mutated journal abandonment emitted gate warning %q", warning.String())
		}
	})
}

func TestRexReplaceSeatRefusesUngatedTarget(t *testing.T) {
	fixture := newRexSeatFixture(t, []string{"lead", "codex"}, "codex", false)
	fixture.replace.Config.Agents[1].Adapter = CodexProvider
	fixture.replace.Config.Agents[1].Command = []string{CodexProvider}
	fixture.replace.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}
	fixture.replace.DryRun = true
	config := []byte(`{"version":1,"agents":["lead","codex"],"one_way_actions":{"enabled":true}}`)
	if err := os.WriteFile(filepath.Join(fixture.replace.Root.Base(), "meta", "config.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	result := ReplaceSeat(fixture.replace)
	if result.ExitCode != 6 || result.Reason != "gate_adapter_unavailable" {
		t.Fatalf("result = %#v", result)
	}
}

func TestReplaceSeatRefusesUngatedTargetBeforeTicketWrite(t *testing.T) {
	fixture := newSeatReplaceFixture(t, []string{"codex"}, "codex")
	fixture.req.Config.Agents[0].Adapter = CodexProvider
	fixture.req.Config.Agents[0].Command = []string{CodexProvider}
	fixture.req.Adapters = map[string]HarnessAdapter{CodexProvider: reconcileAdapter{name: CodexProvider, mode: AdapterModeMint, available: true}}
	config := []byte(`{"version":1,"agents":["codex"],"one_way_actions":{"enabled":true}}`)
	if err := os.WriteFile(filepath.Join(fixture.req.Root.Base(), "meta", "config.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := LoadExecutionTicket(fixture.req.Root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	result := ReplaceSeat(fixture.req)
	if result.ExitCode != 6 || result.Reason != "gate_adapter_unavailable" {
		t.Fatalf("result = %#v", result)
	}
	if result.Remedy == nil || *result.Remedy != "use a harness listed by `amq gate status`, or set one_way_actions.enabled=false; see docs/one-way-actions.md" {
		t.Fatalf("remedy = %v", result.Remedy)
	}
	after, err := LoadExecutionTicket(fixture.req.Root, "codex")
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("ticket changed: before = %#v, after = %#v, err = %v", before, after, err)
	}
	if len(fixture.respawned) != 0 || len(fixture.closedPanes) != 0 {
		t.Fatalf("terminal mutation: respawned = %v, closed = %v", fixture.respawned, fixture.closedPanes)
	}
}
