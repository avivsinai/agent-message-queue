package usage

import (
	"slices"
	"sort"
	"strings"
	"time"
)

// ModelObservation is a persisted native model transition for one exact
// conversation and its structurally mapped seat. It contains no session path
// or message text.
type ModelObservation struct {
	Session        string    `json:"session"`
	Handle         string    `json:"handle"`
	Harness        string    `json:"harness"`
	ConversationID string    `json:"conversation_id"`
	At             time.Time `json:"at"`
	Model          string    `json:"model"`
}

// ModelObservations retains model transitions from the already-read native
// usage events. Repeated observations of one model add no rows. A conversation
// is exported only when every account partition that can contain it has known
// complete coverage; independent complete conversations survive unrelated
// partial accounts.
func (r Report) ModelObservations(mapping Mapping) []ModelObservation {
	var observations []ModelObservation
	r.eachCompleteSession(mapping, func(seat RosterKey, session Session) {
		for _, event := range session.events {
			if event.nonNative || event.at.IsZero() {
				continue
			}
			observations = append(observations, ModelObservation{
				Session: seat.Session, Handle: seat.Handle,
				Harness: session.Harness, ConversationID: session.ID,
				At: event.at.UTC(), Model: event.model,
			})
		}
	})
	// Sort before removing repeats: account/session traversal order cannot
	// decide which native transition came first.
	sort.SliceStable(observations, func(i, j int) bool {
		a, b := observations[i], observations[j]
		if a.Session != b.Session {
			return a.Session < b.Session
		}
		if a.Handle != b.Handle {
			return a.Handle < b.Handle
		}
		if a.Harness != b.Harness {
			return a.Harness < b.Harness
		}
		if a.ConversationID != b.ConversationID {
			return a.ConversationID < b.ConversationID
		}
		if !a.At.Equal(b.At) {
			return a.At.Before(b.At)
		}
		return a.Model < b.Model
	})
	return slices.CompactFunc(observations, func(a, b ModelObservation) bool {
		return a.Session == b.Session && a.Handle == b.Handle &&
			a.Harness == b.Harness && a.ConversationID == b.ConversationID &&
			a.Model == b.Model
	})
}

// eachCompleteSession gives each mapped conversation that every account
// partition which can contain it covers completely.
func (r Report) eachCompleteSession(mapping Mapping, visit func(RosterKey, Session)) {
	incomplete := map[SessionRef]bool{}
	homes := map[SessionRef]string{}
	for _, account := range r.Accounts {
		home := CanonicalHome(account.Home)
		for _, session := range account.Sessions {
			ref := SessionRef{Harness: session.Harness, ID: session.ID}
			sessionHome, known := sessionHome(session)
			if !known && home != "" {
				sessionHome, known = home, true
			}
			if known {
				if previous, exists := homes[ref]; exists && previous != sessionHome {
					incomplete[ref] = true
				}
				homes[ref] = sessionHome
			}
		}
	}
	for _, account := range r.Accounts {
		harness := account.Harness
		if harness == "" && len(account.Sessions) > 0 {
			harness = account.Sessions[0].Harness
		}
		unknownCoverage := account.Unlisted || account.Read != account.Files || account.Skipped > 0 || account.Unverified > 0
		if unknownCoverage {
			home := CanonicalHome(account.Home)
			for ref, sessionHome := range homes {
				if ref.Harness == harness && sessionHome == home {
					incomplete[ref] = true
				}
			}
		}
		for _, id := range account.ListedIDs {
			ref := SessionRef{Harness: harness, ID: id}
			if _, mapped := mapping[ref]; mapped && unknownCoverage {
				incomplete[ref] = true
			}
		}
		for _, session := range account.Sessions {
			ref := SessionRef{Harness: session.Harness, ID: session.ID}
			if _, mapped := mapping[ref]; !mapped {
				continue
			}
			if unknownCoverage || session.CoveragePartial || session.Unknown != "" {
				incomplete[ref] = true
			}
		}
	}
	for _, account := range r.Accounts {
		for _, session := range account.Sessions {
			ref := SessionRef{Harness: session.Harness, ID: session.ID}
			if seat, ok := mapping[ref]; ok && !incomplete[ref] {
				visit(seat, session)
			}
		}
	}
}

// sessionHome returns physical-home evidence already present in the scan.
func sessionHome(session Session) (string, bool) {
	home, ok := strings.CutPrefix(session.AccountKey, ProviderForHarness(session.Harness)+"@")
	if !ok || home == "" || strings.HasSuffix(home, "#unattributed") {
		return "", false
	}
	return home, true
}
