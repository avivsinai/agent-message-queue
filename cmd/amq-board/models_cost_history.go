package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

const modelCostHistorySchema = 2

type modelCostHistory struct {
	rows     map[boardusage.SessionRef][]edge.HistoryLine
	partial  bool
	revision uint64
	merger   *boardusage.HistoryMerger
}

// modelCostHistoryPersistence keeps one usage answer for each project.
type modelCostHistoryPersistence interface {
	LoadModelCostHistory(project string) ([]byte, bool)
	SaveModelCostHistory(project string, data []byte) error
}

// modelCostRequest asks a history pass for the usage answer of one project.
type modelCostRequest struct {
	project string
	filter  boardusage.HistoryResponseFilter
}

// modelCostProject identifies the board whose tasks an answer serves.
func modelCostProject(baseRootID, projectID string) string {
	return baseRootID + "\x00" + projectID
}

// modelCostHistoryDocument is the stored answer: the usage responses of the
// settled tasks of one project, by conversation, as of ReadAt.
type modelCostHistoryDocument struct {
	Schema        int                       `json:"schema"`
	ReadAt        time.Time                 `json:"read_at"`
	Incomplete    bool                      `json:"incomplete,omitempty"`
	Conversations []modelCostHistorySession `json:"conversations"`
}

// modelCostHistorySession holds every response of one conversation in Windows.
// Key is a digest: a native session ID does not enter this file.
type modelCostHistorySession struct {
	Key     string                   `json:"key"`
	Windows []modelCostHistoryWindow `json:"windows"`
	Lines   []modelCostHistoryLine   `json:"lines,omitempty"`
}

// A window without Since starts with the conversation.
type modelCostHistoryWindow struct {
	Since time.Time `json:"since,omitzero"`
	Until time.Time `json:"until"`
}

// modelCostHistoryLine keeps the tokens and only a cost that the harness
// recorded. The reader gives the other lines the price of its own table, so a
// new price table needs no new answer.
type modelCostHistoryLine struct {
	At             time.Time          `json:"at"`
	Model          string             `json:"model"`
	Counts         edge.HistoryCounts `json:"counts"`
	UnknownVersion bool               `json:"unknown_version,omitempty"`
}

func modelCostSessionKey(ref boardusage.SessionRef) string {
	sum := sha256.Sum256([]byte(ref.Harness + "\x00" + ref.ID))
	return hex.EncodeToString(sum[:])
}

func newModelCostHistoryDocument(filter boardusage.HistoryResponseFilter, rows map[boardusage.SessionRef][]edge.HistoryLine, readAt time.Time, incomplete bool) modelCostHistoryDocument {
	document := modelCostHistoryDocument{Schema: modelCostHistorySchema, ReadAt: readAt.UTC(), Incomplete: incomplete,
		Conversations: make([]modelCostHistorySession, 0, len(filter.Windows))}
	for ref, windows := range filter.Windows {
		session := modelCostHistorySession{Key: modelCostSessionKey(ref), Windows: []modelCostHistoryWindow{}}
		for _, window := range windows {
			if !window.Since.Before(readAt) {
				continue
			}
			until := window.Until
			if until.IsZero() || until.After(readAt) {
				until = readAt
			}
			session.Windows = append(session.Windows, modelCostHistoryWindow{Since: window.Since, Until: until})
		}
		for _, line := range rows[ref] {
			counts := line.Counts
			if counts.CostKind == boardusage.ListPrice {
				counts.Cost, counts.CostKind = nil, ""
			}
			session.Lines = append(session.Lines, modelCostHistoryLine{At: line.At, Model: line.Model, Counts: counts, UnknownVersion: line.UnknownVersion})
		}
		document.Conversations = append(document.Conversations, session)
	}
	slices.SortFunc(document.Conversations, func(a, b modelCostHistorySession) int { return strings.Compare(a.Key, b.Key) })
	return document
}

func loadModelCostHistoryDocument(store edge.HistoryPersistence, project string) (modelCostHistoryDocument, bool) {
	persistence, ok := store.(modelCostHistoryPersistence)
	if !ok {
		return modelCostHistoryDocument{}, false
	}
	data, found := persistence.LoadModelCostHistory(project)
	if !found {
		return modelCostHistoryDocument{}, false
	}
	var document modelCostHistoryDocument
	if json.Unmarshal(data, &document) != nil || document.Schema != modelCostHistorySchema || document.ReadAt.IsZero() || document.Conversations == nil {
		return modelCostHistoryDocument{}, false
	}
	return document, true
}

// answer gives the rows of the conversations that the board names now. The
// document has only digests, so refs supplies the native IDs.
func (d modelCostHistoryDocument) answer(refs []boardusage.SessionRef, prices boardusage.Prices, now time.Time) (map[boardusage.SessionRef][]edge.HistoryLine, board.ModelCostReading) {
	sessions := make(map[string]modelCostHistorySession, len(d.Conversations))
	for _, session := range d.Conversations {
		sessions[session.Key] = session
	}
	rows := map[boardusage.SessionRef][]edge.HistoryLine{}
	reading := board.ModelCostReading{ReadAt: d.ReadAt, Now: now, Incomplete: d.Incomplete, Covered: map[boardusage.SessionRef][]boardusage.HistoryWindow{}}
	for _, ref := range refs {
		session, ok := sessions[modelCostSessionKey(ref)]
		if !ok {
			continue
		}
		windows := make([]boardusage.HistoryWindow, 0, len(session.Windows))
		for _, window := range session.Windows {
			windows = append(windows, boardusage.HistoryWindow{Since: window.Since, Until: window.Until})
		}
		reading.Covered[ref] = windows
		for _, line := range session.Lines {
			rows[ref] = append(rows[ref], prices.PriceHistoryLine(edge.HistoryLine{Session: ref.ID, At: line.At, Model: line.Model, Counts: line.Counts, UnknownVersion: line.UnknownVersion}))
		}
	}
	return rows, reading
}

func modelCostHistoryFromMerge(merge boardusage.HistoryMerge) modelCostHistory {
	return modelCostHistory{rows: merge.Responses, revision: merge.Stats.Revision,
		partial: merge.Stats.Pending || merge.Stats.More || merge.Stats.Full || merge.Stats.UnindexedFiles > 0}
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
	read := modelCostHistoryFromMerge(merge)
	result.rows, result.revision, result.partial = read.rows, read.revision, read.partial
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

// attachModelCostHistory takes the stored answer of this board's project, of
// any age. Only a project without an answer reads the whole history.
func attachModelCostHistory(state board.Snapshot, store edge.HistoryPersistence, prices boardusage.Prices, merger *boardusage.HistoryMerger, now time.Time) (board.Snapshot, *boardusage.HistoryMerger, error) {
	if document, ok := loadModelCostHistoryDocument(store, modelCostProject(state.BaseRootID, state.ProjectID)); ok {
		return state.WithModelCostReading(document.answer(board.ModelCostConversations(state), prices, now)), merger, nil
	}
	filter, err := board.ModelCostHistoryFilter(state)
	if err != nil {
		return state.WithModelCostHistory(nil, true), merger, err
	}
	history, err := readModelCostHistory(store, prices, merger, filter)
	return state.WithModelCostHistory(history.rows, history.partial), history.merger, err
}
