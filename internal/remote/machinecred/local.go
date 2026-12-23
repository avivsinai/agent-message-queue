package machinecred

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

// Local machine-agent credential states shared by amq-remote serve and launch
// phone linking.
const (
	LocalNone      = "none"
	LocalReady     = "ready"
	LocalAmbiguous = "identity_ambiguous"
	LocalNoAuth    = "no_authority"
	LocalExpired   = "authority_expired"
)

// LocalCheck classifies the local machine-agent credential directory under an
// AMQ home using the same rules amq-remote serve enforces.
type LocalCheck struct {
	State      string
	Agent      string
	Agents     []string
	Credential Credential
	Code       string
	Line       string
	Err        error
}

// InspectLocal lists the machine-agent keys under home and checks them against
// now. Directory listing errors are returned directly.
func InspectLocal(home string, now time.Time) (LocalCheck, error) {
	agents, err := Agents(home)
	if err != nil {
		return LocalCheck{}, err
	}
	return CheckLocal(home, now, agents, func(agent string) (Credential, error) {
		return Load(home, agent)
	}), nil
}

// CheckLocal classifies a previously listed set of machine-agent keys under
// home using load and now.
func CheckLocal(home string, now time.Time, agents []string, load func(string) (Credential, error)) LocalCheck {
	switch len(agents) {
	case 0:
		return LocalCheck{State: LocalNone}
	case 1:
	default:
		return LocalCheck{
			State:  LocalAmbiguous,
			Agents: agents,
			Code:   LocalAmbiguous,
			Line: fmt.Sprintf("%d machine agent keys under %s; remove the directory of the one you do not use.",
				len(agents), filepath.Join(home, "remote", "machine")),
		}
	}
	agent := agents[0]
	cred, err := load(agent)
	if err != nil {
		return LocalCheck{
			State:  LocalNoAuth,
			Agent:  agent,
			Agents: agents,
			Code:   LocalNoAuth,
			Line:   NoAuthorityLine(agent, err),
			Err:    err,
		}
	}
	if line := GrantEndedLine(agent, cred, now); line != "" {
		return LocalCheck{
			State:      LocalExpired,
			Agent:      agent,
			Agents:     agents,
			Credential: cred,
			Code:       LocalExpired,
			Line:       line,
		}
	}
	return LocalCheck{
		State:      LocalReady,
		Agent:      agent,
		Agents:     agents,
		Credential: cred,
	}
}

// NoAuthorityLine returns the refusal line for a machine agent whose key or
// grant could not be loaded.
func NoAuthorityLine(agent string, err error) string {
	if errors.Is(err, ErrNoAuthority) {
		return shortKey(agent) + ": the owner has not signed its grant; run amq-owner-sign --machine <request>, then amq-remote machine enroll --grant <file>."
	}
	return fmt.Sprintf("%s: its enrolled grant does not load (%v); run amq-owner-sign --machine <request>, then amq-remote machine enroll --grant <file>.", shortKey(agent), err)
}

// GrantEndedLine returns the refusal line when cred's grant window does not
// hold at now, or "".
func GrantEndedLine(agent string, cred Credential, now time.Time) string {
	if cred.Tag.Window(now.Unix()) == nil {
		return ""
	}
	return fmt.Sprintf("%s: the owner's grant ended %s; run amq-remote machine request and have the owner sign again.", shortKey(agent), GrantEnd(cred))
}

// GrantEnd returns cred's grant end in RFC 3339, or "".
func GrantEnd(cred Credential) string {
	end, err := cred.Tag.NotAfter()
	if err != nil {
		return ""
	}
	return time.Unix(end, 0).UTC().Format(time.RFC3339)
}

func shortKey(key string) string {
	if len(key) > 8 {
		return key[:8]
	}
	return key
}
