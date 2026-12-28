package source

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
)

// ClaudeTasks reads Claude Code filesystem task lists of any producer
// version; each task file is accepted only when it has the expected shape.
// Other storage backends are not inferred from an empty filesystem listing.
type ClaudeTasks struct {
	Home     string
	Bindings map[string]board.ClaudeListBinding
}

func (ClaudeTasks) Name() string                            { return "claude-tasks" }
func (ClaudeTasks) Discover(board.Env) (bool, board.Result) { return true, board.Result{} }

func (source ClaudeTasks) readHome(ctx context.Context, env board.Env, budget *claudeReadBudget) board.Result {
	// The producer can use an injected storageV5 backend. This adapter reads
	// filesystem records only and cannot certify that other backends are
	// empty; that is its scope, not a failed read.
	result := board.Result{Status: board.StatusOK, ObservedAt: env.Now(), Version: "Claude filesystem tasks", Feeds: []board.Column{board.ColumnUnclaimed, board.ColumnInFlight, board.ColumnBlocked}, NativeScopes: map[string]board.NativeScope{}, Coverage: board.Coverage{Scope: claudeTasksScope}}
	// fail is a read that could not run: the source is degraded and Detail
	// says why. gap is a record or list the read could not assess.
	fail := func(text string) {
		result.Status = board.StatusDegraded
		result.ReadFailed = true
		result.Detail = text
		result.Coverage.Unresolved++
	}
	gap := func(text string) {
		result.Coverage.Unresolved++
		if result.Coverage.Detail != "" {
			result.Coverage.Detail += "; "
		}
		if len(result.Coverage.Detail) < 4096 {
			result.Coverage.Detail += text
		}
	}
	home := source.Home
	if home == "" {
		dir, err := harness.UserClaudeConfigDir()
		if err != nil {
			fail("Claude home unknown")
			return result
		}
		home = dir
	}
	absolute, err := filepath.Abs(home)
	if err != nil {
		fail("Claude home path invalid")
		return result
	}
	real, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// No Claude home on this machine: the source is not present,
			// not a failed read. Any other home error stays a failed read.
			result.Status = board.StatusUnavailable
			result.HomeAbsent = true
			result.Detail = "Claude home " + board.ClaudeHomeGapRef(env.LabelKey, absolute) + " is absent"
			result.Coverage.Unresolved++
			return result
		}
		fail("Claude home " + board.ClaudeHomeGapRef(env.LabelKey, absolute) + " unavailable")
		return result
	}
	home = real
	result.Namespace = home
	// The version only labels the result; the task shape decides acceptance.
	versionOutput, err := env.Run.Run(ctx, env.Dir, []string{"claude", "--version"})
	version, valid := strings.CutSuffix(strings.TrimSpace(string(versionOutput)), " (Claude Code)")
	if err == nil && valid && version != "" && !strings.ContainsAny(version, " \t\r\n") {
		result.Version = "Claude Code " + version + " filesystem"
	}
	worktrees, err := projectWorktrees(ctx, env)
	if err != nil {
		fail("project worktrees unknown")
		return result
	}
	entries, err := os.ReadDir(filepath.Join(home, "tasks"))
	if errors.Is(err, fs.ErrNotExist) {
		return result // no task list: Claude recorded no filesystem task
	}
	if err != nil {
		fail("Claude task lists unreadable in " + board.ClaudeHomeGapRef(env.LabelKey, home))
		return result
	}
	hosts, hostErr := claudeTaskHosts(ctx, env)
	if hostErr != nil {
		gap("host attribution unavailable")
	}
	count := 0
	for _, entry := range entries {
		if budget.stopped {
			gap("aggregate native acquisition byte budget reached")
			break
		}
		if ctx.Err() != nil {
			gap(ctx.Err().Error())
			break
		}
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		list := entry.Name()
		_, key, err := board.CanonicalClaudeList(home, list)
		if err != nil {
			gap("unsupported list filename")
			continue
		}
		binding, bound := source.Bindings[key]
		if !bound && claudeListEmpty(home, list) {
			continue // no task to attribute: nothing is missing
		}
		if !bound && !claudeDefaultList(ctx, home, list, worktrees, budget) {
			// Keep the raw key private so an opaque remedy can resolve the list.
			result.NativeScopes[key] = board.NativeScope{Complete: false}
			result.UnboundClaudeLists = append(result.UnboundClaudeLists, board.ClaudeUnboundList{Home: home, List: list})
			gap(board.UnboundClaudeListGap(env.LabelKey, home, list))
			continue
		}
		revision := ""
		if bound {
			revision = binding.Revision
		}
		scope := board.NativeScope{Complete: true, BindingRevision: revision}
		files, err := os.ReadDir(filepath.Join(home, "tasks", list))
		if err != nil {
			scope.Complete = false
			result.NativeScopes[key] = scope
			gap("native list unreadable " + board.ClaudeListGapRef(env.LabelKey, home, list))
			continue
		}
		for _, file := range files {
			if budget.stopped {
				scope.Complete = false
				gap("aggregate native acquisition byte budget reached")
				break
			}
			if !strings.HasSuffix(file.Name(), ".json") {
				continue
			}
			count++
			if count > 10000 {
				scope.Complete = false
				gap("native task file bound reached")
				break
			}
			path := filepath.Join(home, "tasks", list, file.Name())
			f, info, err := fsq.OpenRegularNoFollowBounded(path, 1<<20)
			if err != nil {
				scope.Complete = false
				gap("native task unreadable " + board.ClaudeListGapRef(env.LabelKey, home, list))
				continue
			}
			raw, err := io.ReadAll(io.LimitReader(claudeBudgetReader{reader: f, budget: budget}, (1<<20)+1))
			_ = f.Close()
			if err != nil || len(raw) > 1<<20 {
				scope.Complete = false
				gap("native task incomplete " + board.ClaudeListGapRef(env.LabelKey, home, list))
				continue
			}
			var task struct {
				ID          string         `json:"id"`
				Subject     string         `json:"subject"`
				Description string         `json:"description"`
				ActiveForm  string         `json:"activeForm"`
				Owner       string         `json:"owner"`
				Status      string         `json:"status"`
				Blocks      []string       `json:"blocks"`
				BlockedBy   []string       `json:"blockedBy"`
				Metadata    map[string]any `json:"metadata"`
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal(raw, &task) != nil || json.Unmarshal(raw, &fields) != nil || task.ID != strings.TrimSuffix(file.Name(), ".json") || task.Subject == "" || fields["description"] == nil || fields["blocks"] == nil || fields["blockedBy"] == nil || len(fields["description"]) == 0 || fields["description"][0] != '"' || len(fields["blocks"]) == 0 || fields["blocks"][0] != '[' || len(fields["blockedBy"]) == 0 || fields["blockedBy"][0] != '[' {
				scope.Complete = false
				gap("native task schema unsupported " + board.ClaudeListGapRef(env.LabelKey, home, list))
				continue
			}
			_, _, err = board.CanonicalClaudeList(home, task.ID)
			if err != nil {
				scope.Complete = false
				gap("native task ID unsupported")
				continue
			}
			state := board.State("")
			switch task.Status {
			case "pending":
				state = board.StateOpenUnowned
			case "in_progress":
				state = board.StateActive
			case "completed":
				state = board.StateDone
			default:
				scope.Complete = false
				gap("native task status unsupported")
				continue
			}
			owner := board.Owner{Kind: board.OwnerNone}
			if task.Owner != "" {
				owner = board.Owner{Kind: board.OwnerUnmapped, Display: task.Owner}
			}
			item := board.Item{Source: "claude-tasks", Namespace: key, Container: list, BindingRevision: revision, NativeOwner: task.Owner, Ref: board.Ref{Kind: "claude-task", ID: task.ID}, Title: task.Subject, State: state, Owner: owner, Structural: true, UpdatedAt: info.ModTime().UTC(), Reason: board.Reason{Field: "status", Text: "Claude task " + task.Status, Since: info.ModTime().UTC()}, Evidence: []board.Evidence{{Field: "status", Value: task.Status, Text: task.Description, At: info.ModTime().UTC()}}}
			if !bound {
				if host, ok := hosts[list]; ok {
					item.HostAttribution = &host
				}
			}
			if sentence := board.Sentence(task.Description); sentence != "" {
				item.Evidence = append(item.Evidence, board.Evidence{Field: board.FieldSummary, Text: sentence, At: info.ModTime().UTC()})
			}
			if task.ActiveForm != "" {
				item.Evidence = append(item.Evidence, board.Evidence{Field: "activeForm", Value: task.ActiveForm})
			}
			if len(task.Metadata) > 0 {
				metadata, _ := json.Marshal(task.Metadata)
				item.Evidence = append(item.Evidence, board.Evidence{Field: "metadata", Value: string(metadata)})
			}
			for _, id := range task.Blocks {
				item.Relations = append(item.Relations, board.Relation{Kind: board.RelationRelated, To: board.Ref{Kind: "claude-task", ID: id}, Basis: "blocks"})
			}
			for _, id := range task.BlockedBy {
				item.Relations = append(item.Relations, board.Relation{Kind: board.RelationRelated, To: board.Ref{Kind: "claude-task", ID: id}, Basis: "blockedBy"})
			}
			result.Items = append(result.Items, item)
		}
		result.NativeScopes[key] = scope
	}
	for key, binding := range source.Bindings {
		if binding.Home == home {
			if _, ok := result.NativeScopes[key]; !ok {
				result.NativeScopes[key] = board.NativeScope{Complete: false, BindingRevision: binding.Revision}
				gap(board.BoundClaudeListMissingGap + board.ClaudeListGapRef(env.LabelKey, home, binding.List))
			}
		}
	}
	if budget.stopped {
		gap("aggregate native acquisition byte budget reached")
	}
	sort.Slice(result.Items, func(i, j int) bool {
		return result.Items[i].Namespace+result.Items[i].Ref.ID < result.Items[j].Namespace+result.Items[j].Ref.ID
	})
	return result
}

// claudeListEmpty reports whether a native task list holds no task file. A
// list that cannot be read is not empty: its gap is reported where it is read.
func claudeListEmpty(home, list string) bool {
	files, err := os.ReadDir(filepath.Join(home, "tasks", list))
	if err != nil {
		return false
	}
	for _, file := range files {
		if strings.HasSuffix(file.Name(), ".json") {
			return false
		}
	}
	return true
}

// A default list must match a real session in this exact home and a project
// cwd from its transcript. Team/custom names require an owner binding.
func claudeDefaultList(ctx context.Context, home, list string, worktrees map[string]bool, budget *claudeReadBudget) bool {
	if !board.ValidHarnessID(list) {
		return false
	}
	paths, err := filepath.Glob(filepath.Join(home, "projects", "*", list+".jsonl"))
	if err != nil {
		return false
	}
	found := false
	for _, path := range paths {
		f, _, err := fsq.OpenRegularNoFollowBounded(path, 1<<40)
		if err != nil {
			return false
		}
		scan := bufio.NewScanner(io.LimitReader(claudeBudgetReader{reader: f, budget: budget}, 1<<20))
		scan.Buffer(make([]byte, 4096), 1<<20)
		n := 0
		for scan.Scan() && n < 100 {
			n++
			if ctx.Err() != nil {
				_ = f.Close()
				return false
			}
			var record struct {
				SessionID string `json:"sessionId"`
				Cwd       string `json:"cwd"`
			}
			if json.Unmarshal(scan.Bytes(), &record) != nil {
				continue
			}
			if record.SessionID == list && record.Cwd != "" {
				cwd, err := filepath.EvalSymlinks(record.Cwd)
				if err != nil || !worktrees[cwd] {
					_ = f.Close()
					return false
				}
				found = true
			}
		}
		_ = f.Close()
	}
	return found
}

func (source ClaudeTasks) Read(ctx context.Context, env board.Env) board.Result {
	budget := &claudeReadBudget{remaining: claudeAcquisitionByteLimit}
	result := source.readHome(ctx, env, budget)
	// Only a home whose read succeeded makes the aggregate ok; an absent
	// home has no failed read but also no list. One failed read degrades
	// the whole source. The primary home's absence is a gap, not a failure
	// reason, so its detail moves to coverage and the final verdict below
	// restores it when no home read at all.
	readOK := !result.ReadFailed && result.Status == board.StatusOK
	readFailed := result.ReadFailed
	absentDetail := ""
	if result.Status == board.StatusUnavailable {
		absentDetail = result.Detail
		result.Coverage.Detail = strings.TrimPrefix(result.Coverage.Detail+"; "+result.Detail, "; ")
		result.Detail = ""
	}
	result.ReadFailed = false
	seen := map[string]bool{result.Namespace: true}
	var homes []string
	for _, binding := range source.Bindings {
		if !seen[binding.Home] {
			seen[binding.Home] = true
			homes = append(homes, binding.Home)
		}
	}
	sort.Strings(homes)
	for i, home := range homes {
		if budget.stopped {
			result.Coverage.Truncated += len(homes) - i
			result.Coverage.Detail = strings.TrimPrefix(result.Coverage.Detail+"; aggregate native acquisition byte budget reached", "; ")
			break
		}
		if i >= 16 {
			result.Coverage.Truncated += len(homes) - i
			result.Coverage.Detail = strings.TrimPrefix(result.Coverage.Detail+"; native home bound reached", "; ")
			break
		}
		next := (ClaudeTasks{Home: home, Bindings: source.Bindings}).readHome(ctx, env, budget)
		result.Items = append(result.Items, next.Items...)
		result.UnboundClaudeLists = append(result.UnboundClaudeLists, next.UnboundClaudeLists...)
		for key, scope := range next.NativeScopes {
			result.NativeScopes[key] = scope
		}
		result.Coverage.Skipped += next.Coverage.Skipped
		result.Coverage.Unresolved += next.Coverage.Unresolved
		result.Coverage.Truncated += next.Coverage.Truncated
		result.HomeAbsent = result.HomeAbsent || next.HomeAbsent
		if next.Status == board.StatusUnavailable {
			// An absent home is not a failed read: readHome already counted
			// its absence as the coverage gap, so an available home keeps
			// the aggregate ok.
			result.Coverage.Detail = strings.TrimPrefix(result.Coverage.Detail+"; "+next.Detail, "; ")
			continue
		}
		readFailed = readFailed || next.ReadFailed
		readOK = readOK || (!next.ReadFailed && next.Status == board.StatusOK)
		if next.Status != board.StatusOK {
			result.Detail = strings.TrimPrefix(result.Detail+"; "+next.Detail, "; ")
		}
		if next.Coverage.Detail != "" {
			result.Coverage.Detail = strings.TrimPrefix(result.Coverage.Detail+"; "+next.Coverage.Detail, "; ")
		}
	}
	// One read that failed degrades the source; otherwise one read that
	// succeeded keeps it ok; an all-absent source is unavailable, and the
	// absence detail comes back from coverage.
	if readFailed {
		result.Status = board.StatusDegraded
	} else if readOK {
		result.Status = board.StatusOK
	} else {
		result.Status = board.StatusUnavailable
		result.Detail = absentDetail
	}
	result.ReadFailed = readFailed
	return result
}

func claudeTaskHosts(ctx context.Context, env board.Env) (map[string]board.Owner, error) {
	raw, err := env.Run.Run(ctx, env.Dir, []string{"amq", "session", "list", "--json"})
	if err != nil {
		return nil, err
	}
	var listing struct {
		Sessions []struct {
			Name          string                                         `json:"name"`
			Conversations []struct{ Handle, Provider, ID, State string } `json:"conversations"`
		} `json:"sessions"`
	}
	if err = json.Unmarshal(raw, &listing); err != nil {
		return nil, err
	}
	owners := map[string]board.Owner{}
	for _, session := range listing.Sessions {
		for _, conversation := range session.Conversations {
			if conversation.Provider != "claude" || conversation.State != "ready" || !board.ValidHarnessID(conversation.ID) || fsq.ValidateHandle(conversation.Handle) != nil {
				continue
			}
			owner := board.Owner{Kind: board.OwnerAgent, Handle: conversation.Handle, Session: session.Name}
			if prior, ok := owners[conversation.ID]; ok && prior != owner {
				owner = board.Owner{Kind: board.OwnerUnmapped, Display: "ambiguous native container attribution"}
			}
			owners[conversation.ID] = owner
		}
	}
	return owners, nil
}

const claudeTasksScope = "filesystem task lists; storageV5 is not read"

const claudeAcquisitionByteLimit = 16 << 20

var errClaudeBudget = errors.New("aggregate native acquisition byte budget reached")

type claudeReadBudget struct {
	remaining int64
	stopped   bool
}
type claudeBudgetReader struct {
	reader io.Reader
	budget *claudeReadBudget
}

func (r claudeBudgetReader) Read(p []byte) (int, error) {
	if r.budget.remaining == 0 {
		r.budget.stopped = true
		return 0, errClaudeBudget
	}
	if int64(len(p)) > r.budget.remaining {
		p = p[:r.budget.remaining]
	}
	n, err := r.reader.Read(p)
	r.budget.remaining -= int64(n)
	return n, err
}
