package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

type sessionPin struct {
	Present      bool
	Session      string
	BaseRoot     string
	ExpectedRoot string
	BaseRootID   string
	RootID       string
	IdentityPin  bool
}

func sessionGuardPinStateFor(pin sessionPin) sessionguard.PinState {
	if !pin.Present {
		return sessionguard.PinAbsent
	}
	if pin.IdentityPin {
		return sessionguard.PinIdentity
	}
	return sessionguard.PinLegacy
}

func sessionGuardInputForContext(kind sessionguard.Kind, channel sessionguard.Channel, pin sessionguard.PinState, mismatch *SessionContextError, flags sessionguard.Flags) sessionguard.Input {
	relation := sessionguard.TargetUnbound
	if mismatch != nil {
		relation = sessionguard.TargetMismatch
	} else if pin != sessionguard.PinAbsent {
		relation = sessionguard.TargetMatch
	}
	return sessionguard.Input{Kind: kind, Channel: channel, Pin: pin, Relation: relation, Flags: flags}
}

func sessionGuardDecisionForContext(kind sessionguard.Kind, channel sessionguard.Channel, pin sessionguard.PinState, mismatch *SessionContextError, flags sessionguard.Flags) sessionguard.Decision {
	return sessionguard.Decide(sessionGuardInputForContext(kind, channel, pin, mismatch, flags))
}

// loadSessionPin distinguishes an absent legacy pin from an explicitly empty
// base-root pin. New shell writers always replace the complete context set.
func loadSessionPin() (sessionPin, error) {
	return loadSessionPinFrom(os.LookupEnv)
}

// loadSessionPinFrom reads the pin from lookup: this process's environment,
// or the environment of a process about to start.
func loadSessionPinFrom(lookup func(string) (string, bool)) (sessionPin, error) {
	rawSession, present := lookup(envSession)
	_, rootIDPresent := lookup(envRootID)
	_, baseRootIDPresent := lookup(envBaseRootID)
	if !present && !rootIDPresent && !baseRootIDPresent {
		return sessionPin{}, nil
	}

	pin := sessionPin{Present: true, Session: strings.TrimSpace(rawSession)}
	if pin.Session != "" {
		if err := validateSessionName(pin.Session); err != nil {
			return sessionPin{}, ContextMismatchError("invalid %s=%q: %v", envSession, rawSession, err)
		}
	}

	base, _ := lookup(envBaseRoot)
	base = strings.TrimSpace(base)
	if base != "" {
		if !filepath.IsAbs(base) {
			return sessionPin{}, ContextMismatchError("invalid %s=%q: pinned base root must be absolute", envBaseRoot, base)
		}
		pin.BaseRoot = absPath(filepath.Clean(base))
	}

	if pin.BaseRoot == "" {
		evidence := make([]string, 0, 3)
		if present {
			evidence = append(evidence, envSession)
		}
		if rootIDPresent {
			evidence = append(evidence, envRootID)
		}
		if baseRootIDPresent {
			evidence = append(evidence, envBaseRootID)
		}
		return sessionPin{}, ContextMismatchError(
			"incomplete AMQ session pin: evidence from %s requires an exact %s; re-run amq env with explicit --root <path> to replace the complete context, or clear stale pin variables before using --session <name>",
			strings.Join(evidence, ", "),
			envBaseRoot,
		)
	}
	if pin.Session != "" {
		pin.ExpectedRoot = filepath.Join(pin.BaseRoot, pin.Session)
	} else {
		pin.ExpectedRoot = pin.BaseRoot
	}

	rootID, rootIDPresent := lookup(envRootID)
	baseRootID, baseRootIDPresent := lookup(envBaseRootID)
	if !rootIDPresent && !baseRootIDPresent {
		return pin, nil
	}
	rootID = strings.TrimSpace(rootID)
	baseRootID = strings.TrimSpace(baseRootID)
	if !rootIDPresent || !baseRootIDPresent || rootID == "" || baseRootID == "" {
		return sessionPin{}, ContextMismatchError("incomplete AMQ identity pin: %s and %s must both be present and non-empty", envRootID, envBaseRootID)
	}
	if !validTreeIdentityToken(rootID) || !validTreeIdentityToken(baseRootID) {
		return sessionPin{}, ContextMismatchError("unverifiable AMQ identity pin: unsupported or malformed %s/%s", envRootID, envBaseRootID)
	}
	pin.RootID = rootID
	pin.BaseRootID = baseRootID
	pin.IdentityPin = true
	return pin, nil
}

// validateLegacySessionPinRoot keeps a complete legacy base/session pin from
// silently overriding a contradictory live AM_ROOT. Identity pins authenticate
// the same relationship separately; a missing AM_ROOT retains legacy support
// for callers that inherited only AM_BASE_ROOT and AM_SESSION.
func validateLegacySessionPinRoot(pin sessionPin) error {
	if !pin.Present || pin.IdentityPin {
		return nil
	}
	ambientRoot := strings.TrimSpace(os.Getenv(envRoot))
	if ambientRoot == "" {
		return nil
	}
	ambientRoot = absPath(resolveRoot(ambientRoot))
	if ambientRoot == pin.ExpectedRoot {
		return nil
	}
	return ContextMismatchError(
		"session context mismatch: target root %s differs from pinned root %s (AM_SESSION=%q)",
		ambientRoot,
		pin.ExpectedRoot,
		pin.Session,
	)
}

// verifyRootUnderBase authenticates the base and proves that session is a
// direct, non-symlink child of it before authenticating the resulting root.
func verifyRootUnderBase(base, baseID, session, root, rootID string) error {
	if verifyTreeIdentityToken(base, baseID) != TreeRelationSame {
		return ContextMismatchError("pinned base root identity is not current: %s", base)
	}
	base = absPath(resolveRoot(base))
	root = absPath(resolveRoot(root))
	if session == "" {
		if !sameTreeIdentity(base, root) {
			return ContextMismatchError("root is not the pinned base root")
		}
	} else {
		entry := filepath.Join(base, session)
		info, err := os.Lstat(entry)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return ContextMismatchError("pinned session %q is not a direct directory under base", session)
		}
		if !sameTreeIdentity(entry, root) {
			return ContextMismatchError("root is not the pinned session directory")
		}
	}
	if verifyTreeIdentityToken(root, rootID) != TreeRelationSame {
		return ContextMismatchError("target root identity is not current: %s", root)
	}
	return nil
}

func sessionPinMismatch(target string) (*SessionContextError, error) {
	target = absPath(resolveRoot(target))
	pin, err := loadSessionPin()
	if err != nil {
		return nil, err
	}
	return sessionPinMismatchWithPin(target, pin)
}

func sessionPinMismatchWithPin(target string, pin sessionPin) (*SessionContextError, error) {
	target = absPath(resolveRoot(target))
	if pin.Present {
		if err := validateLegacySessionPinRoot(pin); err != nil {
			return &SessionContextError{Message: err.Error()}, nil
		}
		if pin.IdentityPin {
			if err := verifyRootUnderBase(pin.BaseRoot, pin.BaseRootID, pin.Session, target, pin.RootID); err != nil {
				if verifyTreeIdentityToken(pin.BaseRoot, pin.BaseRootID) == TreeRelationSame &&
					verifyTreeIdentityToken(target, pin.BaseRootID) != TreeRelationSame {
					return &SessionContextError{Message: fmt.Sprintf(
						"session context mismatch: target root %s differs from pinned root %s (AM_SESSION=%q)",
						target, pin.BaseRoot, pin.Session,
					)}, nil
				}
				return &SessionContextError{Message: err.Error()}, nil
			}
			return nil, nil
		}
		expected := pin.ExpectedRoot
		if target == expected {
			return nil, nil
		}
		return &SessionContextError{Message: fmt.Sprintf(
			"session context mismatch: target root %s differs from pinned root %s (AM_SESSION=%q)",
			target, expected, pin.Session,
		)}, nil
	}

	if source, ok := conflictingSourceRoot(target); ok {
		return &SessionContextError{Message: fmt.Sprintf(
			"session context mismatch: target root %s belongs to a different AMQ tree than established root %s",
			target, source,
		)}, nil
	}
	return nil, nil
}

func isPinnedBaseRoot(target string) bool {
	pin, err := loadSessionPin()
	if err != nil || !pin.Present {
		return false
	}
	return isPinnedBaseRootWithPin(target, pin)
}

func isPinnedBaseRootWithPin(target string, pin sessionPin) bool {
	if !pin.Present {
		return false
	}
	if err := validateLegacySessionPinRoot(pin); err != nil {
		return false
	}
	target = absPath(resolveRoot(target))
	if !pin.IdentityPin {
		return target == pin.BaseRoot
	}
	if err := verifyRootUnderBase(
		pin.BaseRoot,
		pin.BaseRootID,
		pin.Session,
		pin.ExpectedRoot,
		pin.RootID,
	); err != nil {
		return false
	}
	return verifyTreeIdentityToken(target, pin.BaseRootID) == TreeRelationSame
}

// resolveMailboxRoot makes --session a routing operation. With a pin, the
// target is always constructed from the authorized base rather than ambient
// AM_ROOT. Without a pin, an explicit session remains deliberate legacy input.
func resolveMailboxRoot(common *commonFlags, rawSession string) (root string, routed bool, err error) {
	root = absPath(resolveRoot(common.Root))
	session := strings.TrimSpace(rawSession)
	if session == "" {
		return root, false, nil
	}
	if common.rootExplicit() {
		return "", false, UsageError("--session and --root are mutually exclusive")
	}
	if err := validateSessionName(session); err != nil {
		return "", false, UsageError("--session: %v", err)
	}

	pin, err := loadSessionPin()
	if err != nil {
		return "", false, err
	}
	base := ""
	switch {
	case pin.Present:
		if err := validateLegacySessionPinRoot(pin); err != nil {
			return "", false, err
		}
		if pin.IdentityPin {
			if err := verifyRootUnderBase(pin.BaseRoot, pin.BaseRootID, pin.Session, root, pin.RootID); err != nil {
				return "", false, err
			}
			// The requested session must be a direct, non-symlink child of the
			// authenticated base; do not route through an attacker-controlled alias.
			if verifyTreeIdentityToken(pin.BaseRoot, pin.BaseRootID) != TreeRelationSame {
				return "", false, ContextMismatchError("refusing routed session: pinned base root identity is not current")
			}
			entry := filepath.Join(pin.BaseRoot, session)
			info, e := os.Lstat(entry)
			if e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return "", false, ContextMismatchError("refusing routed session: %q is not a direct directory under pinned base", session)
			}
		}
		base = pin.BaseRoot
	default:
		base = baseRootOf(root)
	}

	target, err := resolveSessionRoot(base, session)
	if err != nil {
		return "", false, err
	}
	return target, true, nil
}

// resolveSessionRoot is route.Walker.ResolveSessionRoot under the test walk
// ceiling.
func resolveSessionRoot(base, session string) (string, error) {
	return routeWalker().ResolveSessionRoot(base, session)
}

func cwdLocalMailboxRoot(target string) (string, bool, error) {
	pin, err := loadSessionPin()
	if err != nil || !pin.Present {
		return "", false, err
	}
	preferredSession := pin.Session
	if preferredSession == "" {
		preferredSession = resolveSessionName(target)
	}
	local, _, ok, err := cwdLocalMailboxRootForSession(preferredSession)
	return local, ok, err
}

// cwdLocalMailboxRootForSession finds the initialized queue that discovery
// selects from cwd, and the .amqrc that selected it when one did.
func cwdLocalMailboxRootForSession(preferredSession string) (local, amqrc string, ok bool, err error) {
	cwd, err := os.Getwd()
	if err != nil {
		// With no working directory there is no folder queue to find. AM_ROOT
		// outranks the failed lookup, as it outranks a broken .amqrc below.
		if strings.TrimSpace(os.Getenv(envRoot)) != "" {
			return "", "", false, nil
		}
		return "", "", false, err
	}
	return folderMailboxRoot(cwd, os.LookupEnv, preferredSession)
}

// folderMailboxRoot is cwdLocalMailboxRootForSession for a process that
// works in dir with the environment that lookup reads.
func folderMailboxRoot(dir string, lookup func(string) (string, bool), preferredSession string) (local, amqrc string, ok bool, err error) {
	result, err := routeWalker().FindAmqrc(dir)
	ambientRoot, _ := lookup(envRoot)
	switch {
	case err == nil && result.Config.Root != "":
		amqrc = result.Path
		local = result.Config.Root
		if !filepath.IsAbs(local) {
			local = filepath.Join(result.Dir, local)
		}
	case err == nil, errors.Is(err, errAmqrcNotFound):
		local = detectAgentMailDirFrom(dir)
	case strings.TrimSpace(ambientRoot) != "":
		// AM_ROOT outranks a project config, including a broken one. The cwd
		// safety probe must not re-select that lower-precedence error after root
		// resolution already accepted the override. A detectable repo-local
		// .agent-mail is still independent routing evidence and must keep the
		// ordinary conflict refusal/warning behavior.
		local = detectAgentMailDirFrom(dir)
	default:
		return "", "", false, err
	}
	if strings.TrimSpace(local) == "" {
		return "", "", false, nil
	}
	if !filepath.IsAbs(local) {
		local = filepath.Join(dir, local)
	}
	local = absPath(resolveRoot(local))

	// Prefer the local peer of the active session only when that peer is
	// initialized. An empty same-named directory must not mask an initialized
	// base or another initialized session in this tree.
	if preferredSession != "" {
		if candidate, ok := initializedDirectSessionRoot(local, preferredSession); ok {
			return candidate, amqrc, true, nil
		}
	}

	if dirExists(filepath.Join(local, "agents")) {
		return local, amqrc, true, nil
	}

	entries, err := os.ReadDir(local)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", false, nil
		}
		return "", "", false, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		if candidate, ok := initializedDirectSessionRoot(local, entry.Name()); ok {
			return candidate, amqrc, true, nil
		}
	}
	return "", "", false, nil
}

func initializedDirectSessionRoot(base, session string) (string, bool) {
	candidate := filepath.Join(base, session)
	info, err := os.Lstat(candidate)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", false
	}
	if !dirExists(filepath.Join(candidate, "agents")) {
		return "", false
	}
	return candidate, true
}

// identityPinNamesRoot reports a live identity pin whose exact root, under
// its session name or with none, is target.
func identityPinNamesRoot(pin sessionPin, target string) bool {
	return pin.Present && pin.IdentityPin &&
		verifyRootUnderBase(pin.BaseRoot, pin.BaseRootID, pin.Session, target, pin.RootID) == nil
}

// folderQueueConflict reports the initialized queue that find selects for
// the pin's session when it is not in target's tree, and the .amqrc that
// selected it when one did.
func folderQueueConflict(target string, pin sessionPin, find func(session string) (local, amqrc string, ok bool, err error)) (local, amqrc string, conflict bool, err error) {
	if !pin.Present {
		return "", "", false, nil
	}
	if pin.Session == "" && identityPinNamesRoot(pin, target) {
		// A live identity-bound exact-root pin is stronger routing evidence
		// than ambient cwd discovery. A named identity pin also names an exact
		// root, but only amq wake dialog acts on that (guardMailboxContextFor);
		// every other command keeps the cwd check for named and legacy pins.
		return "", "", false, nil
	}
	local, amqrc, ok, err := find(pin.Session)
	if err != nil || !ok || sameBaseTree(local, absPath(resolveRoot(target))) {
		return "", "", false, err
	}
	return local, amqrc, true, nil
}

func guardCwdLocalContextWithPin(command, target string, pin sessionPin) error {
	local, amqrc, conflict, err := folderQueueConflict(target, pin, cwdLocalMailboxRootForSession)
	if err != nil || !conflict {
		return err
	}
	target = absPath(resolveRoot(target))
	if amqrc != "" {
		amqrc = " (selected by " + amqrc + ")"
	}
	return ContextMismatchError(
		"refusing %s: active root %s conflicts with initialized repo-local root %s detected from cwd%s. Repin with `amq_context=\"$(amq env --root %s --me <handle>)\" && eval \"$amq_context\"`, or pass explicit --root %s to confirm the active queue",
		command,
		target,
		local,
		amqrc,
		shellQuotePosix(local),
		shellQuotePosix(target),
	)
}

func guardMailboxContext(fs *flag.FlagSet, command, target string, routed, ignorePin, explicitRoot bool) error {
	return guardMailboxContextFor(fs, command, target, routed, ignorePin, explicitRoot, false)
}

// guardMailboxContextFor is guardMailboxContext. With pinOutranksCwd, the
// pin check runs before the folder check, and an identity pin that names
// target exactly, also under a session name, skips the folder check; every
// other check still runs.
func guardMailboxContextFor(fs *flag.FlagSet, command, target string, routed, ignorePin, explicitRoot, pinOutranksCwd bool) error {
	if routed {
		decision := sessionguard.Decide(sessionguard.Input{
			Kind: sessionguard.KindMailbox,
			Pin:  sessionguard.PinAbsent, Relation: sessionguard.TargetUnbound,
			Flags: sessionguard.Flags{Routed: true},
		})
		if decision.Verdict == sessionguard.Allow {
			return nil
		}
	}
	if ignorePin {
		decision := sessionguard.Decide(sessionguard.Input{
			Kind: sessionguard.KindMailbox,
			Pin:  sessionguard.PinInvalid, Relation: sessionguard.TargetMismatch,
			Flags: sessionguard.Flags{ExplicitRoot: explicitRoot, IgnorePin: true},
		})
		if decision.Verdict == sessionguard.Allow {
			return nil
		}
	}
	pin, err := loadSessionPin()
	if err != nil {
		// The caller owns the error wording and exit code; the table owns the
		// refusal decision for malformed or incomplete pin evidence.
		decision := sessionGuardDecisionForContext(
			sessionguard.KindMailbox,
			sessionguard.ChannelExit5,
			sessionguard.PinInvalid,
			&SessionContextError{Message: err.Error()},
			sessionguard.Flags{ExplicitRoot: explicitRoot},
		)
		if decision.Verdict == sessionguard.Allow {
			return nil
		}
		return err
	}
	pinState := sessionGuardPinStateFor(pin)
	pinNamesRoot := pinOutranksCwd && identityPinNamesRoot(pin, target)
	// folderCheck runs the cwd check; done reports that it decided the guard.
	folderCheck := func() (done bool, err error) {
		if explicitRoot || pinNamesRoot {
			return false, nil
		}
		if err := guardCwdLocalContextWithPin(command, target, pin); err != nil {
			decision := sessionGuardDecisionForContext(
				sessionguard.KindMailbox,
				sessionguard.ChannelExit5,
				pinState,
				&SessionContextError{Message: err.Error()},
				sessionguard.Flags{ExplicitRoot: explicitRoot},
			)
			if decision.Verdict == sessionguard.Allow {
				return true, nil
			}
			return true, err
		}
		return false, nil
	}
	// With pinOutranksCwd the pin check runs first, so a pin that does not
	// name target is the reason that a refusal names.
	if !pinOutranksCwd {
		if done, err := folderCheck(); done {
			return err
		}
	}
	pinAllows := func() error {
		if !pinOutranksCwd {
			return nil
		}
		_, err := folderCheck()
		return err
	}
	mismatch, err := sessionPinMismatchWithPin(target, pin)
	if err != nil {
		decision := sessionGuardDecisionForContext(
			sessionguard.KindMailbox,
			sessionguard.ChannelExit5,
			sessionguard.PinInvalid,
			&SessionContextError{Message: err.Error()},
			sessionguard.Flags{ExplicitRoot: explicitRoot},
		)
		if decision.Verdict == sessionguard.Allow {
			return pinAllows()
		}
		return err
	}
	decision := sessionGuardDecisionForContext(
		sessionguard.KindMailbox,
		sessionguard.ChannelExit5,
		pinState,
		mismatch,
		sessionguard.Flags{ExplicitRoot: explicitRoot},
	)
	if decision.Verdict == sessionguard.Allow {
		return pinAllows()
	}
	return ContextMismatchError("refusing %s: %s. Use %s", command, mismatch.Error(), mailboxPinRemedy(fs))
}

func guardPinnedSourceContext(fs *flag.FlagSet, command, target string, crossProject, ignorePin, explicitRoot bool) error {
	return guardPinnedSourceContextWithChannel(fs, command, target, crossProject, ignorePin, explicitRoot, sessionguard.ChannelExit5)
}

func guardPinnedSourceContextJSON(fs *flag.FlagSet, command, target string, crossProject, explicitRoot bool) error {
	return guardPinnedSourceContextWithChannel(fs, command, target, crossProject, false, explicitRoot, sessionguard.ChannelJSON)
}

func guardPinnedSourceContextWithChannel(fs *flag.FlagSet, command, target string, crossProject, ignorePin, explicitRoot bool, channel sessionguard.Channel) error {
	if ignorePin {
		decision := sessionguard.Decide(sessionguard.Input{
			Kind: sessionguard.KindSource,
			Pin:  sessionguard.PinInvalid, Relation: sessionguard.TargetMismatch,
			Flags: sessionguard.Flags{ExplicitRoot: explicitRoot, IgnorePin: true},
		})
		if decision.Verdict == sessionguard.Allow {
			return nil
		}
	}
	pin, err := loadSessionPin()
	if err != nil {
		decision := sessionGuardDecisionForContext(
			sessionguard.KindSource,
			channel,
			sessionguard.PinInvalid,
			&SessionContextError{Message: err.Error()},
			sessionguard.Flags{ExplicitRoot: explicitRoot, CrossProject: crossProject},
		)
		if decision.Verdict == sessionguard.Allow {
			return nil
		}
		return err
	}
	pinState := sessionGuardPinStateFor(pin)
	if !explicitRoot && !crossProject {
		if err := guardCwdLocalContextWithPin(command, target, pin); err != nil {
			decision := sessionGuardDecisionForContext(
				sessionguard.KindSource,
				channel,
				pinState,
				&SessionContextError{Message: err.Error()},
				sessionguard.Flags{ExplicitRoot: explicitRoot, CrossProject: crossProject},
			)
			if decision.Verdict == sessionguard.Allow {
				return nil
			}
			return err
		}
	}
	mismatch, err := sessionPinMismatchWithPin(target, pin)
	if err != nil {
		decision := sessionGuardDecisionForContext(
			sessionguard.KindSource,
			channel,
			sessionguard.PinInvalid,
			&SessionContextError{Message: err.Error()},
			sessionguard.Flags{ExplicitRoot: explicitRoot, CrossProject: crossProject},
		)
		if decision.Verdict == sessionguard.Allow {
			return nil
		}
		return err
	}
	decision := sessionGuardDecisionForContext(
		sessionguard.KindSource,
		channel,
		pinState,
		mismatch,
		sessionguard.Flags{ExplicitRoot: explicitRoot, CrossProject: crossProject},
	)
	if decision.Verdict == sessionguard.Allow {
		return nil
	}
	if mismatch == nil {
		return ContextMismatchError("refusing %s: session context did not authorize the source. %s", command, sourcePinRemedy(fs))
	}
	return ContextMismatchError("refusing %s: %s. %s", command, mismatch.Error(), sourcePinRemedy(fs))
}

const (
	explicitRootPinRemedy  = "explicit --root with --ignore-session-pin"
	ownerTerminalPinRemedy = "a separate owner terminal outside this agent session for another queue"
)

// commandTakes reports whether the command that the user ran registers an
// option. A nil fs is a step of another command, which has other options than
// the step, so advice names none.
func commandTakes(fs *flag.FlagSet, name string) bool {
	return fs != nil && fs.Lookup(name) != nil
}

// mailboxPinRemedy completes "Use ..." in a pin refusal with only the options
// that the command accepts.
func mailboxPinRemedy(fs *flag.FlagSet) string {
	remedy := ownerTerminalPinRemedy
	if commandTakes(fs, "ignore-session-pin") {
		remedy = explicitRootPinRemedy
	}
	if commandTakes(fs, "session") {
		remedy = "--session <name> to route deliberately, or " + remedy
	}
	return remedy
}

// sourcePinRemedy is mailboxPinRemedy for a command that sends from its queue.
func sourcePinRemedy(fs *flag.FlagSet) string {
	remedy := ownerTerminalPinRemedy
	if commandTakes(fs, "ignore-session-pin") {
		remedy = "an explicit source route, or " + explicitRootPinRemedy
	}
	return "Target routing does not authorize a mismatched source; use " + remedy
}

func validatePinOverride(common *commonFlags, ignorePin bool, routed bool) error {
	if !ignorePin {
		return nil
	}
	if routed {
		return UsageError("--ignore-session-pin cannot be used with --session")
	}
	if !common.rootExplicit() {
		return UsageError("--ignore-session-pin requires an explicit --root")
	}
	return nil
}

func requireMailbox(root, me string) error {
	for _, dir := range []string{
		fsq.AgentInboxNew(root, me),
		fsq.AgentInboxCur(root, me),
		fsq.AgentDLQNew(root, me),
	} {
		info, err := os.Stat(dir)
		if err != nil {
			if os.IsNotExist(err) {
				return NotFoundError("mailbox for %q is missing at root %s (missing %s); check AM_ROOT or use --session <name>", me, root, dir)
			}
			return err
		}
		if !info.IsDir() {
			return NotFoundError("mailbox path for %q is not a directory: %s", me, dir)
		}
	}
	return nil
}
