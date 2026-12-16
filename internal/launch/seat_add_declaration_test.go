package launch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSeatAddDeclarationRaceCannotRollbackWinner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launch.json")
	original, err := json.MarshalIndent(seatAddConfig("alpha", 1), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	newPlan := func() SeatAddPlan {
		plan, err := PlanSeatAdd(SeatAddRequest{Session: "alpha", Model: "new-model", Config: seatAddConfig("alpha", 1),
			Binding: seatAddBinding("alpha", 1), HasTeamRecord: true, RecordedCoders: 1,
			TicketHandles: []string{"alpha-lead", "alpha-1"}})
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	first, err := PrepareSeatAddDeclaration(path, newPlan())
	if err != nil {
		t.Fatal(err)
	}
	second, err := PrepareSeatAddDeclaration(path, newPlan())
	if err != nil {
		t.Fatal(err)
	}
	if err := first.WriteDeclarationLocked(); err != nil {
		t.Fatal(err)
	}
	if err := second.WriteDeclarationLocked(); err == nil {
		t.Fatal("stale writer replaced the winner")
	}
	if err := second.RollbackDeclarationLocked(); err == nil {
		t.Fatal("stale writer rolled back the winner")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseProjectConfig(path, data)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Agents) != 3 || parsed.Agents[2].Handle != "alpha-2" {
		t.Fatalf("winner declaration was lost: %+v", parsed.Agents)
	}
}
