// Package inventory reads the same mailbox and session facts for local and paired listings.
package inventory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/internal/route"
)

// Base marks the base or sessionless queue's own agents/, which
// has no session name. Listings must not invent one for it.
const Base = "base"

// Scope is the read-only mailbox inventory of one delivery
// root. Every mailbox directory with an inspectable handle name yields a row;
// a missing presence file, an invalid identity record or an incomplete
// mailbox is reported on the row and never hides it.
type Scope struct {
	Root         string
	Session      string // "" for the base or sessionless queue
	Kind         string // Base, route.Canonical or route.Legacy
	Declarations roster.Declarations
	Agents       []Agent
	Skipped      []Skip
	Err          error // agents/ exists but is not a listable local directory
}

type Agent struct {
	Handle       string
	Registration roster.Registration
	// MailboxIssues names each mailbox component, parent first, that is
	// missing, unreadable, a symlink or not a directory; components below one
	// are not inspected. Empty means the local layout is complete.
	MailboxIssues []string
	Presence      *presence.Presence
	PresenceErr   error // presence.json exists but cannot be read
}

type Skip struct {
	Name   string
	Reason string
}

// DeliveryRoot inventories one delivery root. base is the resolved
// base root that supplies the base roster ("" when root is its own base).
func DeliveryRoot(root, base string) Scope {
	scope := Scope{
		Root:         root,
		Kind:         Base,
		Declarations: roster.For(root, base),
	}
	if base != "" && filepath.Clean(base) != filepath.Clean(root) {
		scope.Session = filepath.Base(root)
		scope.Kind = route.Canonical
		if !route.CanonicalName(scope.Session) {
			scope.Kind = route.Legacy
		}
	}
	agentsDir := filepath.Join(root, "agents")
	info, err := os.Lstat(agentsDir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return scope
	case err != nil:
		scope.Err = err
		return scope
	case info.Mode()&os.ModeSymlink != 0:
		scope.Err = fmt.Errorf("%s is a symlink", agentsDir)
		return scope
	case !info.IsDir():
		scope.Err = fmt.Errorf("%s is not a directory", agentsDir)
		return scope
	}
	entries, err := os.ReadDir(agentsDir)
	if err != nil {
		scope.Err = err
		return scope
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		handle := entry.Name()
		if err := fsq.ValidateLegacyHandleForInspection(handle); err != nil {
			scope.Skipped = append(scope.Skipped, Skip{Name: handle, Reason: err.Error()})
			continue
		}
		agent := Agent{
			Handle:        handle,
			Registration:  roster.ClassifyAt(scope.Declarations, root, handle),
			MailboxIssues: MailboxIssues(root, handle),
		}
		if p, err := presence.Read(root, handle); err == nil {
			agent.Presence = &p
		} else if !errors.Is(err, os.ErrNotExist) {
			agent.PresenceErr = err
		}
		scope.Agents = append(scope.Agents, agent)
	}
	return scope
}

func MailboxIssues(root, handle string) []string {
	var issues []string
	broken := map[string]bool{}
	for _, leaf := range fsq.RequiredMailboxLeaves() {
		parts := strings.Split(string(leaf), "/")
		for i := range parts {
			component := strings.Join(parts[:i+1], "/")
			if broken[component] {
				break
			}
			info, err := os.Lstat(filepath.Join(fsq.AgentBase(root, handle), filepath.FromSlash(component)))
			issue := ""
			switch {
			case errors.Is(err, os.ErrNotExist):
				issue = fmt.Sprintf("%s missing", component)
			case err != nil:
				issue = fmt.Sprintf("%s unreadable: %v", component, err)
			case info.Mode()&os.ModeSymlink != 0:
				issue = fmt.Sprintf("%s is a symlink", component)
			case !info.IsDir():
				issue = fmt.Sprintf("%s is not a directory", component)
			}
			if issue != "" {
				broken[component] = true
				issues = append(issues, issue)
				break
			}
		}
	}
	return issues
}

// Project inventories a whole project: the base queue's own agents/
// first, then every child that the session validator accepts. With
// baseDeclares, each session's declarations include the base roster; a
// caller passes it only when base is a resolved base, never a display guess.
func Project(base string, baseDeclares bool) ([]Scope, error) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil, err
	}
	var scopes []Scope
	if _, err := os.Lstat(filepath.Join(base, "agents")); err == nil {
		scopes = append(scopes, DeliveryRoot(base, ""))
	}
	declBase := ""
	if baseDeclares {
		declBase = base
	}
	// ReadDir visits names in lexical order.
	for _, entry := range entries {
		name := entry.Name()
		if kind, reason := route.SessionKind(base, name); reason == "" {
			scope := DeliveryRoot(filepath.Join(base, name), declBase)
			scope.Session, scope.Kind = name, kind
			scopes = append(scopes, scope)
		}
	}
	return scopes, nil
}
