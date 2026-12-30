package main

import (
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

const modelCostHistorySchema = 1

type modelCostHistory struct {
	rows     map[boardusage.SessionRef][]edge.HistoryLine
	partial  bool
	revision uint64
	merger   *boardusage.HistoryMerger
}

type modelCostHistoryPersistence interface {
	LoadModelCostHistory() ([]byte, bool)
	SaveModelCostHistory([]byte) error
	LoadIndexMeta() (edge.HistoryIndex, error)
}

type modelCostHistoryDocument struct {
	Schema     int                            `json:"schema"`
	Revision   uint64                         `json:"revision"`
	FilterHash string                         `json:"filter_hash"`
	PriceHash  string                         `json:"price_hash"`
	Partial    bool                           `json:"partial"`
	Rows       []modelCostHistorySessionLines `json:"rows"`
}

// Ref indexes the canonical response-filter rows. Native session IDs stay out
// of persisted JSON and are reconstructed from the verified in-memory filter.
type modelCostHistorySessionLines struct {
	Ref   int                    `json:"ref"`
	Lines []modelCostHistoryLine `json:"lines"`
}

type modelCostHistoryLine struct {
	At             time.Time          `json:"at"`
	Model          string             `json:"model"`
	Counts         edge.HistoryCounts `json:"counts"`
	UnknownVersion bool               `json:"unknown_version,omitempty"`
}

// publishModelCostHistory reuses the exact rows the background history merge
// already produced. The history revision makes the answer valid only for the
// compact records and index the command would otherwise read again.
func publishModelCostHistory(store edge.HistoryPersistence, history modelCostHistory, filter boardusage.HistoryResponseFilter, priceHash string) error {
	persistence, ok := store.(modelCostHistoryPersistence)
	if !ok {
		return nil
	}
	refs := modelCostHistoryFilterRefs(filter)
	indices := make(map[boardusage.SessionRef]int, len(refs))
	for i, ref := range refs {
		indices[ref] = i
	}
	document := modelCostHistoryDocument{Schema: modelCostHistorySchema, Revision: history.revision,
		FilterHash: boardusage.HistoryResponseFilterHash(filter), PriceHash: priceHash,
		Partial: history.partial, Rows: make([]modelCostHistorySessionLines, 0, len(history.rows))}
	for ref, lines := range history.rows {
		index, ok := indices[ref]
		if !ok {
			return errors.New("model cost history session is outside its response filter")
		}
		row := modelCostHistorySessionLines{Ref: index, Lines: make([]modelCostHistoryLine, 0, len(lines))}
		for _, line := range lines {
			row.Lines = append(row.Lines, modelCostHistoryLine{At: line.At, Model: line.Model, Counts: line.Counts, UnknownVersion: line.UnknownVersion})
		}
		document.Rows = append(document.Rows, row)
	}
	sort.Slice(document.Rows, func(i, j int) bool { return document.Rows[i].Ref < document.Rows[j].Ref })
	data, err := json.Marshal(document)
	if err != nil {
		return err
	}
	return persistence.SaveModelCostHistory(data)
}

func readModelCostHistoryDocument(store edge.HistoryPersistence, filter boardusage.HistoryResponseFilter, priceHash string) (modelCostHistoryDocument, map[boardusage.SessionRef][]edge.HistoryLine, bool) {
	persistence, ok := store.(modelCostHistoryPersistence)
	if !ok {
		return modelCostHistoryDocument{}, nil, false
	}
	data, found := persistence.LoadModelCostHistory()
	if !found {
		return modelCostHistoryDocument{}, nil, false
	}
	var document modelCostHistoryDocument
	if json.Unmarshal(data, &document) != nil || document.Schema != modelCostHistorySchema || document.FilterHash != boardusage.HistoryResponseFilterHash(filter) || document.PriceHash != priceHash || document.Rows == nil {
		return modelCostHistoryDocument{}, nil, false
	}
	refs := modelCostHistoryFilterRefs(filter)
	rows := make(map[boardusage.SessionRef][]edge.HistoryLine, len(document.Rows))
	seen := make(map[int]bool, len(document.Rows))
	for _, row := range document.Rows {
		if row.Ref < 0 || row.Ref >= len(refs) || len(row.Lines) == 0 || seen[row.Ref] {
			return modelCostHistoryDocument{}, nil, false
		}
		seen[row.Ref] = true
		ref := refs[row.Ref]
		lines := make([]edge.HistoryLine, 0, len(row.Lines))
		for _, line := range row.Lines {
			lines = append(lines, edge.HistoryLine{Session: ref.ID, At: line.At, Model: line.Model, Counts: line.Counts, UnknownVersion: line.UnknownVersion})
		}
		rows[ref] = lines
	}
	return document, rows, true
}

// readPublishedModelCostHistory reads the background answer without opening
// compact response records. A current index revision is required; any miss
// takes the ordinary exact-history path.
func readPublishedModelCostHistory(store edge.HistoryPersistence, filter boardusage.HistoryResponseFilter, priceHash string) (modelCostHistory, bool, error) {
	result := modelCostHistory{partial: true}
	document, rows, ok := readModelCostHistoryDocument(store, filter, priceHash)
	if !ok {
		return result, false, nil
	}
	persistence := store.(modelCostHistoryPersistence)
	index, err := persistence.LoadIndexMeta()
	if err != nil || document.Revision != index.Revision {
		return result, false, nil
	}
	result.rows = rows
	result.revision = document.Revision
	result.partial = document.Partial || index.Pending || index.More || index.Full || index.UnindexedFiles > 0
	journal, err := store.LoadJournal()
	if err != nil {
		result.partial = true
		return result, true, err
	}
	if modelCostHistoryPassIncomplete(journal.History) {
		result.partial = true
	}
	return result, true, nil
}

func modelCostHistoryFromMerge(merge boardusage.HistoryMerge) modelCostHistory {
	return modelCostHistory{rows: merge.Responses, revision: merge.Stats.Revision,
		partial: merge.Stats.Pending || merge.Stats.More || merge.Stats.Full || merge.Stats.UnindexedFiles > 0}
}

func modelCostHistoryFilterRefs(filter boardusage.HistoryResponseFilter) []boardusage.SessionRef {
	refs := make([]boardusage.SessionRef, 0, len(filter.Windows))
	for ref := range filter.Windows {
		refs = append(refs, ref)
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Harness != refs[j].Harness {
			return refs[i].Harness < refs[j].Harness
		}
		return refs[i].ID < refs[j].ID
	})
	return refs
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
	result.revision = merge.Stats.Revision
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

func attachFilteredCostHistory(state board.Snapshot, store edge.HistoryPersistence, prices boardusage.Prices, merger *boardusage.HistoryMerger, filter boardusage.HistoryResponseFilter, err error) (board.Snapshot, *boardusage.HistoryMerger, error) {
	if err != nil {
		return state.WithModelCostHistory(nil, true), merger, err
	}
	priceHash, err := boardusage.HistoryPriceHash(prices)
	if err != nil {
		return state.WithModelCostHistory(nil, true), merger, err
	}
	if history, published, err := readPublishedModelCostHistory(store, filter, priceHash); published {
		history.merger = merger
		return state.WithModelCostHistory(history.rows, history.partial), history.merger, err
	}
	history, err := readModelCostHistory(store, prices, merger, filter)
	return state.WithModelCostHistory(history.rows, history.partial), history.merger, err
}
