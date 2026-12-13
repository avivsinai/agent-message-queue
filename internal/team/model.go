package team

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// Model changes and declared-record closure use this clock. Tests replace it
// with a fixed value so canonical timestamps and writes are reproducible.
var modelHistoryClock = time.Now

// SeatModel records one model declaration and when it took effect.
type SeatModel struct {
	Model string `json:"model"`
	Since string `json:"since"`
}

// ModelAt returns the model in force at t. History is oldest first; a time
// before its first entry predates every declaration and returns ok=false.
func ModelAt(seat Seat, t time.Time) (model string, ok bool) {
	previous := time.Time{}
	for _, entry := range seat.Models {
		since, err := strictUTCTime(entry.Since)
		if err != nil || (!previous.IsZero() && since.Before(previous)) {
			return "", false
		}
		previous = since
	}
	for _, entry := range seat.Models {
		since, _ := strictUTCTime(entry.Since)
		if t.Before(since) {
			break
		}
		model, ok = entry.Model, entry.Model != ""
	}
	return model, ok
}

// initModelHistory backfills only a missing initial declaration. Existing
// history is immutable input and is never reordered or rewritten.
func (record *Record) initModelHistory() {
	record.Coders = slices.Clone(record.Coders)
	for i, seat := range record.seats() {
		if len(seat.Models) != 0 || seat.Model == "" {
			continue
		}
		seat.Models = []SeatModel{{Model: seat.Model, Since: record.CreatedUTC}}
		record.setSeat(i, seat)
	}
}

// mergeModelChanges permits only Seat.Model differences in an existing record.
// Supplied history must match stored history exactly; internal/team owns appends.
func mergeModelChanges(stored, incoming Record, now time.Time) (Record, error) {
	withoutModels := func(value Record) Record {
		value.Coders = slices.Clone(value.Coders)
		for i, seat := range value.seats() {
			seat.Model = ""
			seat.Models = nil
			value.setSeat(i, seat)
		}
		return value
	}
	comparableStored := stored
	if stored.Origin == OriginDeclared && stored.DeclarationFact == "" && incoming.DeclarationFact != "" {
		comparableStored.DeclarationFact = incoming.DeclarationFact
	}
	if !recordsEqual(withoutModels(comparableStored), withoutModels(incoming)) {
		return Record{}, fmt.Errorf("%w: %s is preserved", ErrRecordExists, stored.Name)
	}
	updated := comparableStored
	updated.Coders = slices.Clone(stored.Coders)
	incomingSeats := incoming.seats()
	for i, seat := range stored.seats() {
		incomingSeat := incomingSeats[i]
		if len(incomingSeat.Models) > 0 && !slices.Equal(incomingSeat.Models, seat.Models) {
			return Record{}, fmt.Errorf("%w: caller model history for %s is preserved", ErrRecordExists, stored.Name)
		}
		if incomingSeat.Model == seat.Model {
			continue
		}
		if seat.Model != "" && incomingSeat.Model == "" {
			return Record{}, errors.New("seat model cannot be cleared")
		}
		since := now.UTC().Format(time.RFC3339)
		if len(seat.Models) > 0 && since < seat.Models[len(seat.Models)-1].Since {
			return Record{}, errors.New("model change time precedes the existing model history")
		}
		seat.Model = incomingSeat.Model
		seat.Models = append(slices.Clone(seat.Models), SeatModel{Model: seat.Model, Since: since})
		updated.setSeat(i, seat)
	}
	return updated, nil
}
