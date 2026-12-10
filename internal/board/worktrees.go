package board

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

// RemovableWorktree is a merged, clean linked worktree that can be removed
// safely. The board never removes a worktree.
type RemovableWorktree struct {
	Label         string `json:"label"`
	Path          string `json:"path"`
	Commit        string `json:"commit,omitempty"`
	Branch        string `json:"branch,omitempty"`
	Seat          string `json:"seat,omitempty"`
	SeatSource    string `json:"seat_source,omitempty"`
	RemoveCommand string `json:"remove_command,omitempty"`
	RemoveReason  string `json:"remove_reason,omitempty"`
}

const privateWorktreeIDReason = "No copy command: the folder name is a private session ID. Run `git worktree list` in the project folder."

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
	var unresolved []workspace.WorktreeAuditEntry
	for _, entry := range candidates {
		if _, ok := singleSeat(launchSeats[entry.Path]); !ok {
			unresolved = append(unresolved, entry)
		}
	}
	var dispatchSeats map[string]map[string]struct{}
	if len(unresolved) > 0 {
		dispatchSeats = s.worktreeSeatsFromDispatch(unresolved, m)
	}
	removable := make([]RemovableWorktree, 0, len(candidates))
	for _, entry := range candidates {
		if hasControl(audit.RepoRoot) || hasControl(entry.Path) {
			continue
		}
		removeCommand, ok := removeWorktreeCommand(m.Dir, entry.Path)
		if !ok && !worktreePathHasNativeID(canonicalWorktreePath(entry.Path)) {
			log.Printf("amq-board: skipping one merged clean worktree: no safe removal command")
			continue
		}
		item := RemovableWorktree{
			Path:          entry.Path,
			Commit:        entry.Commit,
			Branch:        entry.Branch,
			RemoveCommand: removeCommand,
		}
		if !ok {
			item.RemoveReason = privateWorktreeIDReason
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
		labelRemovableWorktrees(removable)
		m.RemovableWorktrees = removable
	}
}

func worktreePathHasNativeID(path string) bool {
	for _, segment := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if ValidHarnessID(segment) {
			return true
		}
	}
	return false
}

func removeWorktreeCommand(projectDir, path string) (string, bool) {
	if hasControl(projectDir) || hasControl(path) {
		return "", false
	}
	path = canonicalWorktreePath(path)
	if hasControl(path) || worktreePathHasNativeID(path) {
		return "", false
	}
	projectRoot := canonicalWorktreePath(projectDir)
	if hasControl(projectRoot) {
		return "", false
	}
	if projectRoot != "" {
		if rel, err := filepath.Rel(projectRoot, path); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			if hasControl(rel) || worktreePathHasNativeID(rel) {
				return "", false
			}
			argv := workspace.RemoveCommandArgv(projectDir, path)
			if argv != nil {
				for _, arg := range argv {
					if hasControl(arg) {
						return "", false
					}
				}
				return Quote(argv), true
			}
		}
	}
	home, _ := os.UserHomeDir()
	home = canonicalWorktreePath(home)
	if hasControl(home) {
		return "", false
	}
	if home != "" {
		if rel, err := filepath.Rel(home, path); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			if hasControl(rel) || worktreePathHasNativeID(rel) {
				return "", false
			}
			return `git worktree remove -- "$HOME"/` + Quote([]string{filepath.ToSlash(rel)}), true
		}
	}
	argv := workspace.RemoveCommandArgv(projectDir, path)
	if argv == nil {
		return "", false
	}
	for _, arg := range argv {
		if hasControl(arg) {
			return "", false
		}
	}
	return Quote(argv), true
}

func labelRemovableWorktrees(worktrees []RemovableWorktree) {
	counts := make(map[string]int, len(worktrees))
	for i := range worktrees {
		path := filepath.Clean(worktrees[i].Path)
		base := filepath.Base(path)
		parent := filepath.Base(filepath.Dir(path))
		worktrees[i].Label = base
		if parent != "." && parent != string(filepath.Separator) && parent != base {
			worktrees[i].Label = parent + "/" + base
		}
		counts[worktrees[i].Label]++
	}
	for i := range worktrees {
		if counts[worktrees[i].Label] > 1 {
			sum := sha256.Sum256([]byte(filepath.Clean(worktrees[i].Path)))
			worktrees[i].Label += " · " + hex.EncodeToString(sum[:4])
		}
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

// worktreeSeatsFromDispatch requires affirmative creation evidence from the
// creating seat (msg.From) for an exact canonical worktree path: either a
// typed context["worktree_created"] value or a standalone "worktree=<path>"
// creation output line from scripts/worktree.sh add. Arbitrary path mentions
// (such as briefs, prohibitions, or reuse notes) leave the seat unknown.
func (s Snapshot) worktreeSeatsFromDispatch(candidates []workspace.WorktreeAuditEntry, m *Model) map[string]map[string]struct{} {
	matches := map[string]map[string]struct{}{}
	if len(s.Messages) == 0 || len(candidates) == 0 {
		return matches
	}
	multiSession := m != nil && len(m.Sessions) > 1
	var workMsgs []Message
	for _, msg := range s.Messages {
		if strings.HasPrefix(msg.Thread, "work/") && msg.Kind != "todo" && msg.From != "" {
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
	candidateSet := make(map[string]struct{}, len(candidates))
	for _, entry := range candidates {
		if canon := canonicalWorktreePath(entry.Path); canon != "" {
			candidateSet[canon] = struct{}{}
		}
	}
	if len(candidateSet) == 0 {
		return matches
	}
	canonCache := make(map[string]string)
	canonicalCached := func(raw string) string {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || !filepath.IsAbs(trimmed) {
			return ""
		}
		if canon, ok := canonCache[trimmed]; ok {
			return canon
		}
		canon := canonicalWorktreePath(trimmed)
		canonCache[trimmed] = canon
		return canon
	}
	recordMatch := func(raw, seat string) {
		canon := canonicalCached(raw)
		if canon == "" {
			return
		}
		if _, ok := candidateSet[canon]; !ok {
			return
		}
		if matches[canon] == nil {
			matches[canon] = make(map[string]struct{})
		}
		matches[canon][seat] = struct{}{}
	}
	for _, msg := range workMsgs {
		seat := formatWorktreeSeat(msg.Session, msg.From, multiSession)
		if seat == "" {
			continue
		}
		if raw, ok := msg.Context["worktree_created"].(string); ok {
			recordMatch(raw, seat)
		}
		body := msg.Body
		if body == "" && s.evidence != nil && msg.EvidenceHash != "" {
			body = s.verifiedMessage(msg.Key).Body
		}
		if body == "" || !strings.Contains(body, "worktree=") {
			continue
		}
		for line := range strings.SplitSeq(body, "\n") {
			trimmed := strings.TrimSpace(line)
			if val, ok := strings.CutPrefix(trimmed, "worktree="); ok {
				recordMatch(val, seat)
			}
		}
	}
	return matches
}
