package main

import (
	"bytes"
	"encoding/gob"
	"io"
	"log"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// historyStateStore keeps the publisher's state between processes. A store
// without it merges in full.
type historyStateStore interface {
	LoadMergeState() ([]byte, bool)
	SaveMergeState(write func(io.Writer) error) error
}

// historyState is the publisher's own part of the saved state. Program names
// the release that wrote it: another release can count or price rows in
// another way, so its state is not used.
type historyState struct {
	Program   string
	RawHash   [32]byte
	PriceHash string
	Schema    int
	Stats     boardusage.HistoryMergeStats
	Codes     []string
	Merger    bool
}

// restore takes over the state a former process saved. The publisher uses it
// only while the view on disk is the one that state describes. With no
// usable state the publisher stays empty and the pass merges in full.
func (p *historyPublisher) restore(store edge.HistoryViewPersistence) {
	states, ok := store.(historyStateStore)
	if !ok {
		return
	}
	data, found := states.LoadMergeState()
	if !found {
		return
	}
	dec := gob.NewDecoder(bytes.NewReader(data))
	var state historyState
	if dec.Decode(&state) != nil || state.Program != version {
		return
	}
	var merger *boardusage.HistoryMerger
	if state.Merger {
		var err error
		if merger, err = boardusage.RestoreHistoryMerger(store, dec); err != nil {
			return
		}
	}
	started, filter, filterHash := p.started, p.modelCostFilter, p.modelCostFilterHash
	*p = historyPublisher{started: started, modelCostFilter: filter, modelCostFilterHash: filterHash,
		hasLast: true, lastRawHash: state.RawHash, lastPriceHash: state.PriceHash, lastSchema: state.Schema,
		lastStats: state.Stats, lastCodes: state.Codes, merger: merger}
}

// save stores the state for the next process. A failed save costs that
// process one full merge.
func (p *historyPublisher) save(store edge.HistoryViewPersistence) {
	states, ok := store.(historyStateStore)
	if !ok {
		return
	}
	err := states.SaveMergeState(func(w io.Writer) error {
		enc := gob.NewEncoder(w)
		if err := enc.Encode(historyState{Program: version, RawHash: p.lastRawHash, PriceHash: p.lastPriceHash, Schema: p.lastSchema,
			Stats: p.lastStats, Codes: p.lastCodes, Merger: p.merger != nil}); err != nil {
			return err
		}
		if p.merger == nil {
			return nil
		}
		return p.merger.WriteState(enc)
	})
	if err != nil {
		log.Printf("amq-board: history merge state not saved: %v", err)
	}
}
