package inventory

import (
	"crypto/ed25519"
	"errors"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

// Local is what one binding lets this host show. Every field comes from
// the local binding and none from a peer.
type Local struct {
	Base    string // the resolved base root, also for a session scope
	Binding xferv3.WhoBinding
	Person  string // an explicit display name, or "" when none is set
	// SameGroup is true only when the binding says that the reader belongs to
	// the same trust group. Without it no task title leaves this host.
	SameGroup bool
	// TaskTitle returns a title that is safe to show, or "". Nil means that
	// there is no such source.
	TaskTitle func(session, handle string) string
}

// Card lists the agents that the binding covers. It copies only the fields
// that a reader may see: no path, note, program text or diagnostic.
func (l Local) Card(now time.Time) (xferv3.WhoCard, error) {
	scopes, err := l.scopes()
	if err != nil {
		return xferv3.WhoCard{}, err
	}
	now = now.UTC().Truncate(time.Millisecond)
	card := xferv3.WhoCard{Observed: now}
	if xferv3.ValidWhoLabel(l.Person) {
		card.Person = l.Person
	}
	for _, scope := range scopes {
		declared := l.declaredHarnesses(scope.Session)
		for _, row := range scope.Agents {
			if row.Registration.Kind == "human" {
				continue
			}
			agent := xferv3.WhoAgent{Session: scope.Session, Handle: row.Handle, Harness: whoHarness(declared[row.Handle], row)}
			agent.State, agent.Since = whoActivity(scope.Root, row, now)
			if l.SameGroup && l.TaskTitle != nil {
				if title := l.TaskTitle(scope.Session, row.Handle); xferv3.ValidWhoTask(title) {
					agent.Task = title
				}
			}
			card.Agents = append(card.Agents, agent)
		}
	}
	return card, nil
}

// scopes reads one bound session alone, or the base queue and its valid
// sessions. A bound queue that cannot be listed is an error, never an empty
// list. A child of a bound base that cannot be listed is no valid session.
func (l Local) scopes() ([]Scope, error) {
	if l.Binding.Scope == (xferv3.WhoScope{}) {
		return nil, errors.New("the agent list has no scope")
	}
	if session := l.Binding.Scope.Session(); session != "" {
		if _, reason := route.SessionKind(l.Base, session); reason != "" {
			return nil, errors.New("the bound session is not available: " + reason)
		}
		scope := DeliveryRoot(filepath.Join(l.Base, session), l.Base)
		return []Scope{scope}, scope.Err
	}
	all, err := Project(l.Base, true)
	if err != nil {
		return nil, err
	}
	var scopes []Scope
	for _, scope := range all {
		if scope.Kind == Base {
			if scope.Err != nil {
				return nil, scope.Err
			}
			scopes = append(scopes, scope)
			continue
		}
		// One folder name that a list cannot hold must not hide the others.
		if _, err := xferv3.WhoSessionScope(scope.Session); err == nil && scope.Err == nil {
			scopes = append(scopes, scope)
		}
	}
	return scopes, nil
}

// declaredHarnesses maps the handles of the open team of one session to the
// programs that the team record declares.
func (l Local) declaredHarnesses(session string) map[string]string {
	if session == "" {
		return nil
	}
	record, err := team.ReadRecord(l.Base, session)
	if err != nil || record.State != "open" || record.Session != session {
		return nil
	}
	programs := map[string]string{record.Lead.Handle: record.Lead.Program}
	for _, seat := range record.Coders {
		programs[seat.Handle] = seat.Program
	}
	return programs
}

// whoHarness names the harness of a seat with a name from the harness table
// only, because a program text can hold a path or a private command name.
func whoHarness(program string, row Agent) string {
	facts, known := harness.ForExecutable(program)
	if !known {
		facts = harness.Lookup(program)
	}
	if facts.Name == harness.Other && row.Registration.Identity != nil {
		return harness.Lookup(row.Registration.Identity.Harness).Name
	}
	if program == "" {
		return ""
	}
	return facts.Name
}

// CurrentHookActivity hides activity from a displaced generation. Records
// without a source generation have no owner authority to compare and remain
// compatible with Claude and existing presence records.
func CurrentHookActivity(root, handle string, activity *presence.HookActivity) *presence.HookActivity {
	if activity == nil || activity.SourceGeneration == "" {
		return activity
	}
	heartbeat, _, err := harness.ReadPiHeartbeat(root, handle)
	if err != nil || heartbeat.ServingGeneration() != activity.SourceGeneration {
		return nil
	}
	return activity
}

// whoActivity reads only what a hook of the harness observed. LastSeen moves
// with each wake and says nothing about work.
func whoActivity(root string, row Agent, now time.Time) (xferv3.WhoState, time.Time) {
	if row.Presence == nil {
		return xferv3.WhoUnknown, time.Time{}
	}
	activity := CurrentHookActivity(root, row.Handle, row.Presence.HookActivity)
	if activity == nil {
		return xferv3.WhoUnknown, time.Time{}
	}
	state := xferv3.WhoUnknown
	switch {
	case activity.BackgroundActive, activity.State == "running":
		state = xferv3.WhoWorking
	case activity.State == "idle":
		state = xferv3.WhoIdle
	default:
		return state, time.Time{}
	}
	since, err := time.Parse(time.RFC3339Nano, activity.ObservedAt)
	if err != nil || since.After(now) || since.Before(time.UnixMilli(1)) {
		return state, time.Time{}
	}
	return state, since.UTC().Truncate(time.Millisecond)
}

// Answer constructs a fresh list only after authentication and a valid query.
func (l Local) Answer(session *xferv3.Session, key ed25519.PrivateKey, now func() time.Time) error {
	return xferv3.AnswerWho(session, key, l.Binding, func() (xferv3.WhoCard, error) { return l.Card(now()) })
}
