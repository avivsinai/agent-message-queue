package board

import (
	"cmp"
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// olderObligations projects only records whose retained reduction carries the
// configured Expired mark. projectAsks already reduced the snapshot, so this
// adds neither a mailbox read nor a full-history reduction to a normal read.
func olderObligations(s Snapshot, threads map[[2]string][]string, m *Model, sessionPaths map[string]string, peers map[string]bool, cfg Config, identities projectIdentityCache) *OlderObligations {
	var out *OlderObligations
	agents := map[Participant]*OlderAgent{}
	for key, rows := range m.obligations {
		for _, ob := range rows {
			if !unresolvedObligation(ob) || !ob.Expired {
				continue
			}
			if out == nil {
				out = &OlderObligations{Window: obligationMaxAgeString(cfg)}
			}
			out.Total++
			participant := Participant(ob.Owner)
			if participant.Handle == reservedHuman {
				ask := Ask{Key: key, Kind: s.messageEnvelope(key).Kind, Subject: s.messageEnvelope(key).Subject, From: Participant(ob.Requester), Owner: participant, Opened: ob.Opener.RawTime.UTC(), answer: obligationAnswer(ob)}
				out.Owner = append(out.Owner, ownerItemForAsk(s, threads, ask, sessionPaths, peers, m.BaseRoot, identities))
				continue
			}
			agent := agents[participant]
			if agent == nil {
				state := obligationSeatState(m.Stations, participant)
				agent = &OlderAgent{Participant: participant, State: state, Live: state == OlderSeatLive}
				agents[participant] = agent
			}
			agent.Count++
			switch agent.State {
			case OlderSeatLive:
				out.Live++
			case OlderSeatUnknown:
				out.Unknown++
			default:
				out.OffOrDormant++
			}
		}
	}
	if out == nil {
		return nil
	}
	for _, agent := range agents {
		out.Agents = append(out.Agents, *agent)
	}
	slices.SortFunc(out.Agents, func(a, b OlderAgent) int {
		return cmp.Or(cmp.Compare(a.Participant.Project, b.Participant.Project), cmp.Compare(a.Participant.Session, b.Participant.Session), cmp.Compare(a.Participant.Handle, b.Participant.Handle))
	})
	slices.SortFunc(out.Owner, func(a, b OwnerItem) int { return cmp.Or(a.Since.Compare(b.Since), cmp.Compare(a.ID, b.ID)) })
	return out
}

func obligationSeatState(stations []Station, owner Participant) OlderSeatState {
	if owner.Project != "" {
		return OlderSeatUnknown
	}
	for _, station := range stations {
		if station.Handle != owner.Handle || station.Session != owner.Session {
			continue
		}
		if station.State == StationUnknown {
			return OlderSeatUnknown
		}
		if station.Wake.Live {
			return OlderSeatLive
		}
		return OlderSeatOffOrDormant
	}
	return OlderSeatUnknown
}

// olderRequestUnresolved distinguishes window expiry from settlement. Request
// Open deliberately remains false outside the reduction window so current
// alerts keep their existing semantics. Settlement uses unresolvedObligation.
func olderRequestUnresolved(rows []*thread.Obligation) bool {
	for _, ob := range rows {
		if unresolvedObligation(ob) && ob.Expired {
			return true
		}
	}
	return false
}

// unresolvedObligation is the one selection fact shared by the fold and the
// existing settle helpers. Expiry is not settlement; dismissal is handled by
// projectAsks before the retained reduction reaches either presentation.
func unresolvedObligation(ob *thread.Obligation) bool {
	return !ob.Closed
}
