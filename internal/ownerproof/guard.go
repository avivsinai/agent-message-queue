// Package ownerproof authenticates writes that carry owner authority.
package ownerproof

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const envMe = sessionpin.EnvMe

// GuardWrite binds an owner-proof writer to the shell's exact identity and
// root. A flag may narrow those pins, never replace or widen them. An unset
// AM_ME is the plain-terminal path only outside a marked agent session.
// These markers stop confusion, not a hostile process that scrubs its env.
func GuardWrite(root, me string) error {
	actor, actorErr := route.NormalizeHandle(me)
	raw, pinned := os.LookupEnv(envMe)
	if pinned {
		seat, err := route.NormalizeHandle(raw)
		if err != nil || seat != raw {
			if me == thread.HumanHandle {
				return exitcode.ContextMismatchError("refusing to act as reserved owner handle %q with malformed AM_ME or noncanonical value %q; use an unpinned owner terminal", me, raw)
			}
			return exitcode.ContextMismatchError("instruction owner evidence requires a valid, canonical AM_ME pin %q; use an unpinned owner terminal", raw)
		}
		if actorErr != nil || actor != seat {
			if me == thread.HumanHandle {
				return exitcode.ContextMismatchError("refusing to act as reserved owner handle %q from seat %q (AM_ME); use an unpinned owner terminal: ask the owner to run this command in a terminal that runs no agent", me, seat)
			}
			return exitcode.ContextMismatchError("instruction owner evidence actor %q does not match AM_ME pin %q; use an unpinned owner terminal", me, seat)
		}
	}
	managedPins := strings.TrimSpace(os.Getenv(sessionpin.EnvBaseRoot)) != "" || strings.TrimSpace(os.Getenv(sessionpin.EnvRootID)) != "" || strings.TrimSpace(os.Getenv(sessionpin.EnvBaseRootID)) != ""
	if !pinned && managedPins {
		return exitcode.ContextMismatchError("owner-proof writes with managed session pins require AM_ME; use an unpinned owner terminal")
	}
	if marker := sessionguard.AgentSessionMarker(); marker != "" && (!pinned || actor == thread.HumanHandle) {
		// Name the marker, never its value: a shell in a terminal server that
		// an agent started keeps the agent's markers.
		return exitcode.ContextMismatchError("owner-proof writes require an unpinned owner terminal outside an agent session: this shell sets %s, which marks an agent session; open a new terminal", marker)
	}
	if rawRoot, rootPinned := os.LookupEnv(sessionpin.EnvRoot); rootPinned {
		if strings.TrimSpace(rawRoot) == "" || strings.TrimSpace(root) == "" {
			return exitcode.ContextMismatchError("owner-proof writes require nonempty AM_ROOT and --root values")
		}
		walker := route.Walker{}
		target, source := absPath(walker.ResolveRoot(root)), absPath(walker.ResolveRoot(rawRoot))
		// A base pin covers its direct child sessions. A session pin does
		// not cover a sibling; the final routed root is checked as well.
		baseChild := walker.SameTreeIdentity(filepath.Dir(target), source)
		if target != source && !walker.SameTreeIdentity(target, source) && !baseChild {
			return exitcode.ContextMismatchError("owner-proof write root %q does not match AM_ROOT %q; use the pinned root or an unpinned owner terminal", root, rawRoot)
		}
	}
	return nil
}

func absPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return abs
}
