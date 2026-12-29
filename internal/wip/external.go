package wip

import (
	"encoding/json"
	"math"
	"strings"
	"time"
)

// ExternalPressureRelPath is the default queue-relative path for the optional
// producer-agnostic external compute pressure feed.
const ExternalPressureRelPath = "extensions/board/wip-pressure.json"

// ExternalPressureVersion is the supported schema version for wip-pressure.json.
const ExternalPressureVersion = 1

// ExternalSignal is one named pressure reading inside wip-pressure.json.
type ExternalSignal struct {
	Name     string  `json:"name"`
	Pressure float64 `json:"pressure"`
	Detail   string  `json:"detail,omitempty"`
}

// ExternalPressureFile is the generic JSON contract produced by external
// infrastructure observers (for example, compute or inference queue monitors).
// Missing, invalid, unsupported-version, or expired files always fail open.
type ExternalPressureFile struct {
	Version   int              `json:"version"`
	UpdatedAt time.Time        `json:"updated_at"`
	TTLS      int              `json:"ttl_s"`
	Signals   []ExternalSignal `json:"signals"`
}

// ParseExternalPressure parses a wip-pressure.json payload and reduces its
// signals by weightless max/argmax into a single ExternalPressure observation.
//
// Strict fail-open contract: invalid JSON, unsupported version, non-positive
// TTL, missing timestamp, expired TTL (now - updated_at > ttl_s), or empty
// valid signals all return (nil, false), contributing neutral pressure.
func ParseExternalPressure(data []byte, now time.Time) (*ExternalPressure, bool) {
	var doc ExternalPressureFile
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, false
	}
	if doc.Version != ExternalPressureVersion || doc.UpdatedAt.IsZero() || doc.TTLS <= 0 {
		return nil, false
	}
	validUntil := doc.UpdatedAt.Add(time.Duration(doc.TTLS) * time.Second)
	if !now.IsZero() && now.After(validUntil) {
		return nil, false
	}

	var (
		found   bool
		bestP   float64
		bestSig ExternalSignal
	)
	for _, sig := range doc.Signals {
		if math.IsNaN(sig.Pressure) || math.IsInf(sig.Pressure, 0) {
			continue
		}
		p := clampFloat(sig.Pressure, 0, 1)
		name := strings.TrimSpace(sig.Name)
		if !found || p > bestP || (p == bestP && name < strings.TrimSpace(bestSig.Name)) {
			found = true
			bestP = p
			bestSig = ExternalSignal{
				Name:     name,
				Pressure: p,
				Detail:   strings.TrimSpace(sig.Detail),
			}
		}
	}
	if !found {
		return nil, false
	}
	return &ExternalPressure{
		Value:      bestP,
		AsOf:       doc.UpdatedAt,
		ValidUntil: validUntil,
		Label:      bestSig.Name,
		Detail:     bestSig.Detail,
	}, true
}

// ApplyExternalOverlay overlays a fresh external compute pressure reading onto
// an existing board Decision (for example, when dispatch reads a newer
// wip-pressure.json between board sync cycles).
//
// Strict fail-open contract: nil decision, missing decision timestamp, nil or
// expired ext, or non-positive normalized pressure leave d untouched.
func ApplyExternalOverlay(d *Decision, ext *ExternalPressure, now time.Time) {
	if d == nil || d.At.IsZero() || ext == nil {
		return
	}
	alpha := d.Alpha
	if alpha <= 0 || alpha >= 1 {
		alpha = d.Profile.Alpha()
	}
	sig := evalExternalSignal(ext, now, alpha)
	if !sig.Active {
		return
	}

	// Replace or append the external signal reading on the board scope.
	replaced := false
	for i := range d.Board.Signals {
		if d.Board.Signals[i].Signal == SignalExternal {
			d.Board.Signals[i] = sig
			replaced = true
			break
		}
	}
	if !replaced {
		d.Board.Signals = append(d.Board.Signals, sig)
	}

	if sig.Pressure <= 0 {
		return
	}
	if sig.Pressure > d.Board.X || d.Board.Bottleneck.Signal == SignalNone {
		d.Board.X = sig.Pressure
		d.Board.Bottleneck = sig
		d.Board.Phase = PhaseCongested
	}
	// Only reduce the board target if ext is strictly newer than the board's
	// published decision (so we never double-cut a spike already applied in Step).
	if d.Board.Target > 1 && (ext.AsOf.IsZero() || ext.AsOf.After(d.At)) {
		cut := math.Floor(float64(d.Board.Target) * (1.0 - (1.0-alpha)*sig.Pressure))
		newTarget := max(1, int(cut))
		if newTarget < d.Board.Target {
			d.Board.Target = newTarget
			d.Board.Headroom = max(0, d.Board.Target-d.Board.Active)
		}
	}
}
