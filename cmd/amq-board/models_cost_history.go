package main

import (
	"errors"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

type modelCostHistory struct {
	rows    map[boardusage.SessionRef][]edge.HistoryLine
	partial bool
	merger  *boardusage.HistoryMerger
}

// readModelCostHistory reads only the durable local index, compact response
// records, and journal. It never collects transcripts or writes history state.
func readModelCostHistory(store edge.HistoryPersistence, prices boardusage.Prices, merger *boardusage.HistoryMerger, filter boardusage.HistoryResponseFilter) (modelCostHistory, error) {
	result := modelCostHistory{partial: true, merger: merger}
	if store == nil {
		return result, errors.New("history store unavailable")
	}
	if result.merger == nil {
		result.merger = boardusage.NewHistoryMerger(store)
	}
	merge, err := result.merger.MergeResponsesReadOnly(prices, filter)
	if err != nil {
		return result, err
	}
	result.rows = merge.Responses
	result.partial = merge.Stats.Pending || merge.Stats.More || merge.Stats.Full || merge.Stats.UnindexedFiles > 0
	journal, err := store.LoadJournal()
	if err != nil {
		result.partial = true
		return result, err
	}
	if modelCostHistoryPassIncomplete(journal.History) {
		result.partial = true
	}
	return result, nil
}

func modelCostHistoryPassIncomplete(pass *edge.HistoryPass) bool {
	return pass == nil || pass.State != "complete" || pass.More || pass.MalformedRows > 0 || pass.ReadErrors > 0 || pass.OversizeRecords > 0
}

func attachModelCostHistory(state board.Snapshot, store edge.HistoryPersistence, prices boardusage.Prices, merger *boardusage.HistoryMerger) (board.Snapshot, *boardusage.HistoryMerger, error) {
	filter, err := board.ModelCostHistoryFilter(state)
	return attachFilteredCostHistory(state, store, prices, merger, filter, err)
}

func attachTaskActivityHistory(state board.Snapshot, store edge.HistoryPersistence, prices boardusage.Prices, cfg board.Config, fresh board.Freshness, now time.Time, opts board.TaskActivityOptions) (board.Snapshot, error) {
	filter, err := board.TaskActivityHistoryFilter(state, cfg, fresh, now, opts)
	state, _, err = attachFilteredCostHistory(state, store, prices, nil, filter, err)
	return state, err
}

func attachFilteredCostHistory(state board.Snapshot, store edge.HistoryPersistence, prices boardusage.Prices, merger *boardusage.HistoryMerger, filter boardusage.HistoryResponseFilter, err error) (board.Snapshot, *boardusage.HistoryMerger, error) {
	if err != nil {
		return state.WithModelCostHistory(nil, true), merger, err
	}
	history, err := readModelCostHistory(store, prices, merger, filter)
	return state.WithModelCostHistory(history.rows, history.partial), history.merger, err
}
