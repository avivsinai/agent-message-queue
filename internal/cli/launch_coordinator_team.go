package cli

import (
	"os"

	"github.com/avivsinai/agent-message-queue/internal/team"
)

// declaredCoordinatorTeam checks the hub session pin and coordinator handle.
// The launched record must name the requesting coordinator. Resume still
// requires the owner-approved trust match.
func declaredCoordinatorTeam(session string) (team.Record, bool, error) {
	pin, err := loadSessionPin()
	if err != nil {
		return team.Record{}, false, err
	}
	if !pin.IdentityPin || pin.Session == "" || pin.Session == session {
		return team.Record{}, false, nil
	}
	if err := verifyRootUnderBase(pin.BaseRoot, pin.BaseRootID, pin.Session, pin.ExpectedRoot, pin.RootID); err != nil {
		return team.Record{}, false, err
	}
	cfg, present, err := loadProjectLaunchConfig()
	if err != nil {
		return team.Record{}, false, err
	}
	if !present || cfg.DefaultSession != pin.Session {
		return team.Record{}, false, nil
	}
	coordinators := 0
	coordinatorHandle := ""
	for _, agent := range cfg.Agents {
		if agent.Role != "coordinator" {
			continue
		}
		coordinators++
		coordinatorHandle = agent.Handle
	}
	if coordinators == 0 {
		return team.Record{}, false, nil
	}
	me, err := normalizeHandle(os.Getenv(envMe))
	if err != nil || me != os.Getenv(envMe) {
		return team.Record{}, false, ContextMismatchError("coordinator team routing requires a canonical coordinator handle")
	}
	if coordinators != 1 || coordinatorHandle != me {
		return team.Record{}, false, ContextMismatchError("coordinator team routing requires exactly one declared coordinator matching the hub session pin and coordinator handle")
	}
	record, err := team.ReadRecord(pin.BaseRoot, session)
	if err != nil {
		return team.Record{}, false, ContextMismatchError("cannot verify launched team %q in the coordinator hub: %v", session, err)
	}
	if record.Origin != team.OriginLaunched {
		return team.Record{}, false, ContextMismatchError("session %q is not a launched team in the coordinator hub", session)
	}
	if record.Coordinator != me {
		return team.Record{}, false, ContextMismatchError("coordinator team routing requires team record coordinator %q for team %q", me, session)
	}
	return record, true, nil
}

func requireOpenCoordinatorTeam(record team.Record) error {
	// Layout close keeps this record open for resume. A closed record names an
	// archived session, not a team whose layout can be closed or resumed.
	if record.State != "open" {
		return ContextMismatchError("team %q is archived and has no resumable layout", record.Session)
	}
	return nil
}
