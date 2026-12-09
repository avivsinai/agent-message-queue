package board

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

// RemovableWorktree is a merged, clean linked worktree that can be removed
// safely. The board never removes a worktree.
type RemovableWorktree struct {
	Path          string `json:"path"`
	Commit        string `json:"commit,omitempty"`
	Branch        string `json:"branch,omitempty"`
	Seat          string `json:"seat,omitempty"`
	SeatSource    string `json:"seat_source,omitempty"`
	RemoveCommand string `json:"remove_command"`
}

const maxLaunchRecordBytes = 1 << 20

// AttachRemovableWorktrees audits project worktrees read-only and populates
// m.RemovableWorktrees with linked worktrees that are merged into origin's
// default branch and clean of modified or untracked files.
func (s Snapshot) AttachRemovableWorktrees(ctx context.Context, m *Model) {
	if m == nil || len(m.RemovableWorktrees) > 0 || strings.TrimSpace(m.Dir) == "" {
		return
	}
	audit, err := workspace.AuditWorktrees(ctx, m.Dir)
	if err != nil {
		return
	}
	var candidates []workspace.WorktreeAuditEntry
	for _, entry := range audit.Worktrees {
		if entry.Removable() {
			candidates = append(candidates, entry)
		}
	}
	if len(candidates) == 0 {
		return
	}
	launchSeats := s.worktreeSeatsFromLaunch(m)
	dispatchSeats := s.worktreeSeatsFromDispatch(candidates, m)
	removable := make([]RemovableWorktree, 0, len(candidates))
	for _, entry := range candidates {
		if hasControl(audit.RepoRoot) || hasControl(entry.Path) {
			continue
		}
		item := RemovableWorktree{
			Path:          entry.Path,
			Commit:        entry.Commit,
			Branch:        entry.Branch,
			RemoveCommand: Quote(workspace.RemoveCommandArgv(audit.RepoRoot, entry.Path)),
		}
		if seat, ok := singleSeat(launchSeats[entry.Path]); ok {
			item.Seat = seat
			item.SeatSource = "launch_journal"
		} else if seat, ok := singleSeat(dispatchSeats[entry.Path]); ok {
			item.Seat = seat
			item.SeatSource = "dispatch_thread"
		}
		removable = append(removable, item)
	}
	if len(removable) > 0 {
		m.RemovableWorktrees = removable
	}
}

func singleSeat(seats map[string]struct{}) (string, bool) {
	if len(seats) != 1 {
		return "", false
	}
	for seat := range seats {
		return seat, true
	}
	return "", false
}

func addSeatMatch(matches map[string]map[string]struct{}, path, seat string) {
	canon := canonicalWorktreePath(path)
	if canon == "" || seat == "" {
		return
	}
	if matches[canon] == nil {
		matches[canon] = make(map[string]struct{})
	}
	matches[canon][seat] = struct{}{}
}

func canonicalWorktreePath(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" || !filepath.IsAbs(trimmed) {
		return ""
	}
	cleaned := filepath.Clean(trimmed)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}
	return cleaned
}

func formatWorktreeSeat(session, handle string, multiSession bool) string {
	handle = strings.TrimSpace(handle)
	session = strings.TrimSpace(session)
	if handle == "" {
		return ""
	}
	if multiSession && session != "" {
		return session + "/" + handle
	}
	return handle
}

type launchRootEntry struct {
	session string
	root    string
}

func (s Snapshot) launchRoots(m *Model) []launchRootEntry {
	seen := map[string]bool{}
	var roots []launchRootEntry
	add := func(session, root string) {
		root = strings.TrimSpace(root)
		if root == "" {
			return
		}
		cleaned := filepath.Clean(root)
		if seen[cleaned] {
			return
		}
		seen[cleaned] = true
		roots = append(roots, launchRootEntry{session: session, root: cleaned})
	}
	if s.BaseRoot != "" {
		add("", s.BaseRoot)
	}
	for _, nr := range s.Input.Results {
		if nr.Name != "amq" || nr.Result.AMQ == nil {
			continue
		}
		for _, sess := range nr.Result.AMQ.Sessions {
			add(sess.Name, sess.Path)
		}
	}
	if s.BaseRoot != "" && m != nil {
		for _, sess := range m.Sessions {
			if sess == "" || strings.ContainsAny(sess, `/\`) || sess == "." || sess == ".." {
				continue
			}
			add(sess, filepath.Join(s.BaseRoot, sess))
		}
	}
	return roots
}

type launchJournalSummary struct {
	Plan struct {
		Agents []struct {
			Handle   string `json:"handle"`
			Worktree *struct {
				Path   string `json:"path"`
				Action string `json:"action"`
			} `json:"worktree"`
		} `json:"agents"`
	} `json:"plan"`
}

// worktreeSeatsFromLaunch records only explicit worktree creation entries from
// launch journals. Bare cwd and reuse entries do not prove which seat added a
// worktree.
func (s Snapshot) worktreeSeatsFromLaunch(m *Model) map[string]map[string]struct{} {
	matches := map[string]map[string]struct{}{}
	multiSession := m != nil && len(m.Sessions) > 1
	for _, entry := range s.launchRoots(m) {
		journalPath := filepath.Join(entry.root, "meta", "launch", "journal.json")
		data, err := readBounded(journalPath, maxLaunchRecordBytes)
		if err != nil {
			continue
		}
		var journal launchJournalSummary
		if json.Unmarshal(data, &journal) != nil {
			continue
		}
		for _, agent := range journal.Plan.Agents {
			if agent.Worktree == nil || agent.Worktree.Action != string(workspace.WorktreeCreate) || agent.Worktree.Path == "" {
				continue
			}
			seat := formatWorktreeSeat(entry.session, agent.Handle, multiSession)
			addSeatMatch(matches, agent.Worktree.Path, seat)
		}
	}
	return matches
}

// worktreeSeatsFromDispatch binds each worktree mention chronologically to the
// seat active when that message was sent, never retroactively applying a later
// reassignment to earlier messages.
func (s Snapshot) worktreeSeatsFromDispatch(candidates []workspace.WorktreeAuditEntry, m *Model) map[string]map[string]struct{} {
	matches := map[string]map[string]struct{}{}
	if len(s.Messages) == 0 || len(candidates) == 0 {
		return matches
	}
	multiSession := m != nil && len(m.Sessions) > 1
	var workMsgs []Message
	for _, msg := range s.Messages {
		if strings.HasPrefix(msg.Thread, "work/") {
			workMsgs = append(workMsgs, msg)
		}
	}
	if len(workMsgs) == 0 {
		return matches
	}
	sort.Slice(workMsgs, func(i, j int) bool {
		if workMsgs[i].Created != workMsgs[j].Created {
			return workMsgs[i].Created < workMsgs[j].Created
		}
		return workMsgs[i].Key < workMsgs[j].Key
	})
	activeAssignee := map[string]string{}
	for _, msg := range workMsgs {
		if msg.Kind == "todo" && len(msg.To) == 1 && msg.To[0] != "" {
			activeAssignee[msg.Thread] = formatWorktreeSeat(msg.Session, msg.To[0], multiSession)
		}
		seat := activeAssignee[msg.Thread]
		if seat == "" && msg.Kind != "todo" {
			seat = formatWorktreeSeat(msg.Session, msg.From, multiSession)
		}
		if seat == "" {
			continue
		}
		body := msg.Body
		if body == "" && s.evidence != nil && msg.EvidenceHash != "" {
			body = s.verifiedMessage(msg.Key).Body
		}
		for _, entry := range candidates {
			if dispatchMessageMentionsWorktree(msg, body, entry.Path) {
				addSeatMatch(matches, entry.Path, seat)
			}
		}
	}
	return matches
}

func dispatchMessageMentionsWorktree(msg Message, body, wtPath string) bool {
	if wtPath == "" {
		return false
	}
	base := filepath.Base(wtPath)
	parent := filepath.Base(filepath.Dir(wtPath))
	for _, key := range []string{"worktree", "worktree_path"} {
		raw, ok := msg.Context[key].(string)
		if !ok || strings.TrimSpace(raw) == "" {
			continue
		}
		if canonicalWorktreePath(raw) == wtPath || (base != "" && strings.TrimSpace(raw) == base) {
			return true
		}
	}
	if body == "" {
		return false
	}
	if containsBoundedToken(body, wtPath) {
		return true
	}
	if base != "" && parent != "" && parent != "." && parent != string(filepath.Separator) {
		if containsBoundedToken(body, parent+"/"+base) {
			return true
		}
	}
	if base != "" {
		for _, prefix := range []string{"worktree.sh add ", "worktree add --detach ", "worktree add "} {
			if containsBoundedToken(body, prefix+base) {
				return true
			}
		}
	}
	return false
}

func containsBoundedToken(text, token string) bool {
	if token == "" {
		return false
	}
	for offset := 0; offset < len(text); {
		idx := strings.Index(text[offset:], token)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(token)
		leftOK := start == 0 || !isPathTokenByte(text[start-1])
		rightOK := end == len(text) || !isPathTokenByte(text[end])
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
	return false
}

func isPathTokenByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
		slices.Contains([]byte{'_', '-', '.', '/'}, b)
}
