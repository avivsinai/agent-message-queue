package main

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// storeModelCostAnswer publishes the usage answer of state as a history pass does.
func storeModelCostAnswer(t *testing.T, store edge.HistoryPersistence, state board.Snapshot, prices boardusage.Prices) {
	t.Helper()
	filter, err := board.ModelCostHistoryFilter(state)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := store.LoadJournal()
	if err != nil {
		t.Fatal(err)
	}
	publisher := &historyPublisher{modelCost: &modelCostRequest{project: modelCostProject(state.BaseRootID, state.ProjectID), filter: filter}}
	if err := publisher.publishModelCost(store, prices, journal.History); err != nil {
		t.Fatal(err)
	}
}

func attachModelCostAnswer(state board.Snapshot, store edge.HistoryPersistence, prices boardusage.Prices, now time.Time) (board.Snapshot, error) {
	attached, _, err := attachModelCostHistory(state, store, prices, nil, now)
	return attached, err
}
