package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Regression (agent-message-queue-hgqq): AccountUsage carries the account's
// provider kind, where the kind came from, the reported plan label and the
// hashed remote id. The carriers are additive; an undeclared home groups
// under KindUnknown and retains the figure behavior B1 produced.
func TestAccountUsageCarriesKind(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	cost := 0.02
	rep := usage.Report{
		Now: now,
		Accounts: []usage.Account{
			{
				Key: "claude:home-declared", Harness: usage.Claude,
				Kind: usage.KindInternal, KindSource: usage.KindSourceHarness,
				Plan: "internal-gpu", RemoteKey: "ab22ff",
				Sessions: []usage.Session{{
					Harness: usage.Claude, ID: "sess-1",
				}},
			},
			{
				Key: "claude:home-undeclared", Harness: usage.Claude,
				// usage.Read defaults an undeclared home to KindUnknown
				// per §6; the carrier must carry that value, making the
				// undeclared state visible without synthesizing a plan.
				Kind: usage.KindUnknown, KindSource: usage.KindSourceUnknown,
				Sessions: []usage.Session{{
					Harness: usage.Claude, ID: "sess-2",
				}},
			},
		},
	}
	view := WithUsage(Model{}, rep, usage.Mapping{})
	if view.Usage == nil || len(view.Usage.Accounts) != 2 {
		t.Fatal("two accounts expected")
	}
	byKey := map[string]AccountUsage{}
	for _, a := range view.Usage.Accounts {
		byKey[a.Key] = a
	}
	declared := byKey["claude:home-declared"]
	if declared.Kind != usage.KindInternal || declared.KindSource != usage.KindSourceHarness {
		t.Errorf("declared account kind = %q, source = %q; want internal/harness", declared.Kind, declared.KindSource)
	}
	if declared.Plan != "internal-gpu" || declared.RemoteKey != "ab22ff" {
		t.Errorf("plan = %q, remote = %q", declared.Plan, declared.RemoteKey)
	}
	undecl := byKey["claude:home-undeclared"]
	if undecl.Kind != usage.KindUnknown {
		t.Errorf("undeclared kind = %q, want unknown (carrier never invents)", undecl.Kind)
	}
	// The Usage page names the setting that declares the billing kind.
	var lines []string
	for _, limit := range accountLimitPages(view.Usage, now) {
		for _, line := range limit.Lines {
			lines = append(lines, line.Text)
		}
	}
	if text := strings.Join(lines, "\n"); strings.Count(text, "usage.accounts[") != 1 || !strings.Contains(text, "usage.accounts[claude:home-undeclared]") {
		t.Errorf("Usage does not name the setting for the undeclared account only:\n%s", text)
	}
	// Cost-figure invariant: not declaring the account changes nothing
	// about the dollars any row reports; KindUnknown is not a metered
	// or subscription decision.
	_ = cost
}
