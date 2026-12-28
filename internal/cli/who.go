package cli

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
)

func runWho(args []string) error {
	fs := flag.NewFlagSet("who", flag.ContinueOnError)
	common := addCommonFlags(fs)
	all := fs.Bool("all", false, "include signed agent lists from paired link hosts")
	session := fs.String("session", "", "Show only the named session")

	usage := usageWithFlags(fs, "amq who [--session <name>] [--all] [options]",
		"List sessions and agents in the current project.",
		"Shows active/stale status and whether activity comes from a verified notifier or recent commands.",
		"In a session project, duplicated base compatibility mailboxes are labeled mailbox only.",
		"With --all, ask paired amq-link hosts for signed lists within five seconds.",
		"A silent host shows its last signed list with both times, or unknown. The list grants no access.")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if *session != "" {
		if err := validateSessionName(*session); err != nil {
			return err
		}
	}
	root := resolveRoot(common.Root)
	if *all {
		return runWhoAll(root, *session, common.JSON)
	}

	// Determine base root using the centralized classifier.
	// Falls back to checking if root itself contains session subdirs.
	baseRoot := classifyRootForDisplay(root)
	if baseRoot == "" {
		// classifyRoot couldn't determine from env or sibling sessions.
		// Check if root IS the base root (contains session subdirs).
		// A sessionless queue (its own agents/, no session subdirs, and a
		// parent that is no initialized queue) is listed as its own base.
		if hasSessionSubdirs(root) || isSessionlessQueue(root) {
			baseRoot = root
		} else {
			baseRoot = filepath.Dir(root)
		}
	}
	// Only a resolved base lends its roster to the sessions below it; a
	// display guess picks the tree to list, never declarations.
	_, baseKnown := classifyRootWithEvidence(root)

	scopes, err := inventoryProject(baseRoot, baseKnown)
	if err != nil {
		return err
	}

	type agentInfo struct {
		Handle             string `json:"handle"`
		Kind               string `json:"kind"`
		PresenceApplicable bool   `json:"presence_applicable"`
		Active             bool   `json:"active"`
		PresenceSource     string `json:"presence_source,omitempty"`
		NoteAt             string `json:"note_at,omitempty"`
		NotifierStatus     string `json:"notifier_status,omitempty"`
		NotifierMode       string `json:"notifier_mode,omitempty"`
		NotifierReason     string `json:"notifier_reason,omitempty"`
		Note               string `json:"note,omitempty"`
		agentRegistrationJSON
		MailboxStatus string   `json:"mailbox_status"`
		MailboxIssues []string `json:"mailbox_issues,omitempty"`
		presenceSeen  bool     `json:"-"`
	}
	type sessionInfo struct {
		// Name is the session name, or "" for the base queue's own agents
		// (scope "base"), which has no session name to route by.
		Name   string      `json:"name"`
		Scope  string      `json:"scope"`
		Root   string      `json:"root"`
		Agents []agentInfo `json:"agents"`
	}

	var sessions []sessionInfo
	currentSession := sessionName(root)
	currentRoot := absPath(root)

	for _, scope := range scopes {
		if *session != "" && scope.Session != *session {
			continue
		}
		var agents []agentInfo
		for _, row := range scope.Agents {
			ai := agentInfo{
				Handle:                row.Handle,
				Kind:                  row.Registration.Kind,
				PresenceApplicable:    true,
				agentRegistrationJSON: row.Registration.JSON(),
				MailboxStatus:         inventoryMailboxStatus(row),
				MailboxIssues:         row.MailboxIssues,
				presenceSeen:          row.Presence != nil || row.PresenceErr != nil,
			}
			if ai.Kind == "human" {
				ai.PresenceApplicable = false
				if row.Presence != nil {
					ai.Note = row.Presence.Note
					ai.NoteAt = row.Presence.NoteAt
				}
				agents = append(agents, ai)
				continue
			}

			// Recent presence proves activity only; a verified wake lock separately
			// proves that a prompt notifier is currently attached.
			recentActivity := false
			if p := row.Presence; p != nil {
				recentActivity = recentPresence(p.LastSeen)
				ai.Note = p.Note
				ai.NoteAt = p.NoteAt
				ai.NotifierStatus = p.NotifierStatus
				ai.NotifierMode = p.NotifierMode
				ai.NotifierReason = p.NotifierReason
			}
			ai.PresenceSource = resolvePresenceSource(scope.Root, row.Handle, recentActivity)
			ai.Active = ai.PresenceSource != ""
			agents = append(agents, ai)
		}

		if len(agents) > 0 {
			info := sessionInfo{Name: scope.Session, Scope: "session", Root: absPath(scope.Root), Agents: agents}
			if scope.Kind == inventoryScopeBase {
				info.Scope = inventoryScopeBase
			}
			sessions = append(sessions, info)
		}
	}

	if *session != "" && len(sessions) == 0 {
		return NotFoundError("session %q not found", *session)
	}
	if common.JSON {
		return writeJSON(os.Stdout, sessions)
	}

	// Presence in this output is scoped to one base root. Show which tree is
	// being read so "active/stale" is never mistaken for global liveness when
	// the same session name exists in another root.
	displayBase := baseRoot
	if abs, err := filepath.Abs(baseRoot); err == nil {
		displayBase = abs
	}
	if err := writeStdout("Base root: %s\n", displayBase); err != nil {
		return err
	}

	if len(sessions) == 0 {
		return writeStdoutLine("No sessions found.")
	}

	hasNamedSessions := false
	baseHasNonHumanSeat := false
	sessionHandles := make(map[string]bool)
	for _, s := range sessions {
		if s.Scope == inventoryScopeBase {
			for _, a := range s.Agents {
				if a.PresenceApplicable && (a.Active || a.presenceSeen) {
					baseHasNonHumanSeat = true
				}
			}
			continue
		}
		hasNamedSessions = true
		for _, a := range s.Agents {
			sessionHandles[a.Handle] = true
		}
	}

	for _, s := range sessions {
		marker := ""
		if s.Root == currentRoot || (s.Scope != inventoryScopeBase && s.Name == currentSession) {
			marker = " (current)"
		}
		name := s.Name
		if s.Scope == inventoryScopeBase {
			name = "(base root)"
			if hasNamedSessions && !baseHasNonHumanSeat {
				name = "base root: compatibility mailboxes; seats are in sessions"
			}
		}
		if err := writeStdout("  %s%s\n", name, marker); err != nil {
			return err
		}
		for _, a := range s.Agents {
			status := "stale"
			if !a.PresenceApplicable {
				status = "human"
			} else if a.Active {
				status = "active"
				if a.PresenceSource != "" {
					status += " (" + a.PresenceSource + ")"
				}
				if a.NotifierStatus != "" {
					status += "; " + a.NotifierStatus +
						" mode=" + a.NotifierMode +
						" reason=" + a.NotifierReason
				}
			}
			if s.Scope == inventoryScopeBase && status == "stale" && !a.presenceSeen && sessionHandles[a.Handle] {
				status = "mailbox only"
			}
			if a.RegistrationStatus != registrationDeclared {
				status += " [" + string(a.RegistrationStatus) + "]"
			}
			if a.MailboxStatus != mailboxStatusComplete {
				status += " [mailbox " + a.MailboxStatus + "]"
			}
			note := ""
			if a.Note != "" {
				note = " — " + a.Note
			}
			if err := writeStdout("    %s  %s%s\n", a.Handle, status, note); err != nil {
				return err
			}
		}
		// Each distinct registration diagnostic of a session's rows
		// prints once, in first-seen order, so a text reader sees why
		// rows show [unregistered].
		seen := make(map[string]bool)
		for _, a := range s.Agents {
			for _, d := range a.RegistrationDiagnostics {
				if d == "" || seen[d] {
					continue
				}
				seen[d] = true
				if err := writeStdout("    note: %s\n", d); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// hasSessionSubdirs returns true if dir contains at least one subdirectory
// that itself contains an agents/ directory (i.e., dir is a base root).
func hasSessionSubdirs(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || strings.HasPrefix(e.Name(), "_") {
			continue
		}
		if dirExists(filepath.Join(dir, e.Name(), "agents")) {
			return true
		}
	}
	return false
}

func isSessionlessQueue(root string) bool {
	return dirExists(filepath.Join(root, "agents")) &&
		!fileExists(filepath.Join(filepath.Dir(root), "meta", "config.json"))
}
