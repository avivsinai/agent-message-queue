package dispatch

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/wip"
)

// DefaultWIPMaxAge is the maximum age of a published wip-state.json decision
// before dispatch treats it as stale and falls back to cold-start admission.
const DefaultWIPMaxAge = 15 * time.Minute

// LoadWIPDecision reads the board's latest published dynamic WIP decision from
// extensions/board/wip-state.json without importing internal/board or making
// any network/forge calls. Missing, unreadable, symlinked, or corrupt files
// return (nil, false) so callers fall back cleanly to cold-start admission.
func LoadWIPDecision(fs *fsq.DeliveryRoot, baseRoot string) (*wip.Decision, bool) {
	if fs != nil {
		if raw, err := fs.ReadRegularNoFollow(wip.CheckpointRelPath); err == nil {
			if cp, err := wip.UnmarshalCheckpoint(raw); err == nil && !cp.Decision.At.IsZero() {
				dec := cp.Decision
				return &dec, true
			}
		}
	}
	if strings.TrimSpace(baseRoot) != "" && (fs == nil || filepath.Clean(baseRoot) != filepath.Clean(fs.Base())) {
		path := filepath.Join(baseRoot, filepath.FromSlash(wip.CheckpointRelPath))
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
			if raw, err := os.ReadFile(path); err == nil {
				if cp, err := wip.UnmarshalCheckpoint(raw); err == nil && !cp.Decision.At.IsZero() {
					dec := cp.Decision
					return &dec, true
				}
			}
		}
	}
	return nil, false
}

// LoadExternalPressure reads the optional producer-agnostic external compute
// pressure feed (default extensions/board/wip-pressure.json, or explicitPath
// when configured via .amqrc dispatch.pressure_file). Missing, unreadable,
// symlinked, corrupt, unsupported-version, or expired files return nil
// (strict fail-open).
func LoadExternalPressure(fs *fsq.DeliveryRoot, baseRoot, explicitPath string, now time.Time) *wip.ExternalPressure {
	if path := strings.TrimSpace(explicitPath); path != "" {
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
			if raw, err := os.ReadFile(path); err == nil {
				if ext, ok := wip.ParseExternalPressure(raw, now); ok {
					return ext
				}
			}
		}
		return nil
	}
	if fs != nil {
		if raw, err := fs.ReadRegularNoFollow(wip.ExternalPressureRelPath); err == nil {
			if ext, ok := wip.ParseExternalPressure(raw, now); ok {
				return ext
			}
		}
	}
	if strings.TrimSpace(baseRoot) != "" && (fs == nil || filepath.Clean(baseRoot) != filepath.Clean(fs.Base())) {
		path := filepath.Join(baseRoot, filepath.FromSlash(wip.ExternalPressureRelPath))
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
			if raw, err := os.ReadFile(path); err == nil {
				if ext, ok := wip.ParseExternalPressure(raw, now); ok {
					return ext
				}
			}
		}
	}
	return nil
}

func resolveWIPNow(r Request) time.Time {
	if !r.Now.IsZero() {
		return r.Now
	}
	return time.Now()
}

func resolveWIPMaxAge(r Request) time.Duration {
	if r.WIPMaxAge > 0 {
		return r.WIPMaxAge
	}
	return DefaultWIPMaxAge
}

func isFreshWIPDecision(dec *wip.Decision, now time.Time, maxAge time.Duration) bool {
	if dec == nil || dec.At.IsZero() {
		return false
	}
	if maxAge > 0 && !now.IsZero() && now.Sub(dec.At) > maxAge {
		return false
	}
	return true
}

// checkWIPAdmission evaluates dynamic WIP admission for seat.
// When dec is nil or stale, wip.Admit returns AdmitColdStart (allowed).
// When isMove is true, board delivery inventory delta is 0, so only destination
// seat headroom is checked.
func checkWIPAdmission(
	dec *wip.Decision,
	ext *wip.ExternalPressure,
	seat string,
	isMove bool,
	forceReason string,
	now time.Time,
	maxAge time.Duration,
	localActive []Card,
) (wip.Verdict, error) {
	req := wip.AdmissionRequest{
		Seat:           seat,
		Kind:           wip.WorkBuild,
		ForceReason:    strings.TrimSpace(forceReason),
		Now:            now,
		MaxDecisionAge: maxAge,
	}
	if dec == nil {
		v := wip.Admit(wip.Decision{}, req)
		return v, nil
	}

	d := cloneDecisionForDispatch(*dec)
	if len(localActive) > 0 && seat != "" {
		sc, ok := d.Seats[seat]
		if ok {
			mergedIDs := mergeIDs(sc.CountedTaskIDs, localActive)
			if len(localActive) > sc.Active {
				delta := len(localActive) - sc.Active
				sc.Active = len(localActive)
				d.Board.Active += delta
			}
			sc.CountedTaskIDs = mergedIDs
			d.Seats[seat] = sc
		}
		d.Board.CountedTaskIDs = mergeIDs(d.Board.CountedTaskIDs, localActive)
	}
	if !isMove && ext != nil && isFreshWIPDecision(&d, now, maxAge) {
		wip.ApplyExternalOverlay(&d, ext, now)
	}
	if isMove {
		// Moving an already-in-flight item changes destination seat load (+1)
		// with zero net board delivery inventory delta (+0).
		d.Board.Active = 0
		d.Board.Target = 0
	}

	v := wip.Admit(d, req)
	if !v.Allowed {
		return v, exitcode.ActionRequiredError("%s", v.Reason)
	}
	return v, nil
}

func cloneDecisionForDispatch(d wip.Decision) wip.Decision {
	out := d
	out.Board.CountedTaskIDs = slices.Clone(d.Board.CountedTaskIDs)
	out.Board.Signals = slices.Clone(d.Board.Signals)
	out.Seats = make(map[string]wip.Scope, len(d.Seats))
	for name, sc := range d.Seats {
		sc.CountedTaskIDs = slices.Clone(sc.CountedTaskIDs)
		sc.Signals = slices.Clone(sc.Signals)
		out.Seats[name] = sc
	}
	return out
}

func mergeIDs(existing []string, cards []Card) []string {
	seen := make(map[string]bool, len(existing)+len(cards))
	out := make([]string, 0, len(existing)+len(cards))
	for _, id := range existing {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, c := range cards {
		if c.ID != "" && !seen[c.ID] {
			seen[c.ID] = true
			out = append(out, c.ID)
		}
	}
	slices.Sort(out)
	return out
}
