package cli

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/pi"
)

// sessionConversation is one harness session that exact AMQ evidence ties to
// an agent of a session. Source names the evidence: launch (a managed launch
// conversation record), codex-thread (the Codex thread coop exec created),
// exec-pid (the Claude Code process coop exec became, joined with Claude's
// sessions/<pid>.json), remote (an amq-remote binding whose harness
// process is that exec record), or pi-bridge (the pi bridge in the agent's
// mailbox names its session). State is ready, revoked (a later coop exec
// replaced it), stopped (the last session of a pi bridge that is not live), or
// uncertain. Nothing is inferred from a cwd.
type sessionConversation struct {
	Handle      string `json:"handle"`
	Provider    string `json:"provider"`
	ID          string `json:"id"`
	State       string `json:"state"`
	Source      string `json:"source"`
	SessionFile string `json:"session_file,omitempty"`
}

const (
	conversationReady     = "ready"
	conversationRevoked   = "revoked"
	conversationStopped   = "stopped"
	conversationUncertain = "uncertain"
)

// revokedConversationRetention is how long a revoked record stays listed
// after it was revoked, so usage spent before revocation still attributes.
const revokedConversationRetention = 7 * 24 * time.Hour

// claudeProcStartLayout is the format of procStart in Claude Code's
// sessions/<pid>.json: the ps lstart form, in UTC (Claude Code 2.1.309). The
// format is Claude-private: a value that does not parse joins nothing.
const claudeProcStartLayout = "Mon Jan _2 15:04:05 2006"

var claudeSessionIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// conversationSources holds the per-user stores read once per listing.
type conversationSources struct {
	now       time.Time
	codex     []harnessidentity.CodexBinding
	agy       []harnessidentity.AgyBinding
	execs     []harnessidentity.ExecEntry
	bindings  []binding.Binding
	claudeDir string
}

// loadConversationSources reads the per-user stores. It never writes; a
// store that is missing or unreadable contributes nothing.
func loadConversationSources(now time.Time) conversationSources {
	sources := conversationSources{now: now}
	sources.codex, _ = harnessidentity.CodexBindings()
	sources.agy, _ = harnessidentity.AgyBindings()
	sources.execs, _ = harnessidentity.ExecList()
	sources.bindings, _ = binding.List()
	sources.claudeDir = claudeConfigDir()
	return sources
}

func claudeConfigDir() string {
	dir, _ := harness.UserClaudeConfigDir()
	return dir
}

// forSession lists the conversations of the session at sessionRoot.
func (sources conversationSources) forSession(sessionRoot string, agents []string) []sessionConversation {
	out := launchConversations(sessionRoot, agents)
	if rootID, err := resolveTreeIdentityToken(sessionRoot); err == nil {
		out = append(out, sources.codexConversations(rootID)...)
		out = append(out, sources.execConversations(rootID)...)
	}
	seen := map[[3]string]int{}
	for i, conv := range out {
		seen[[3]string{conv.Handle, conv.Provider, conv.ID}] = i
	}
	if rootID, err := resolveTreeIdentityToken(sessionRoot); err == nil {
		for _, conv := range sources.agyConversations(sessionRoot, rootID) {
			key := [3]string{conv.Handle, conv.Provider, conv.ID}
			if idx, exists := seen[key]; !exists {
				seen[key] = len(out)
				out = append(out, conv)
			} else if out[idx].SessionFile == "" && conv.SessionFile != "" {
				out[idx].SessionFile = conv.SessionFile
			}
		}
	}
	for _, handle := range agents {
		_, sessionID, _, ok := pi.LiveBridge(sessionRoot, handle, sources.now)
		if ok && sessionID != "" {
			sessionFile := pi.LiveSessionFile(sessionRoot, handle, sources.now)
			key := [3]string{handle, harness.Pi, sessionID}
			if idx, exists := seen[key]; !exists {
				seen[key] = len(out)
				out = append(out, sessionConversation{Handle: handle, Provider: harness.Pi, ID: sessionID, State: conversationReady, Source: "pi-bridge", SessionFile: sessionFile})
			} else if out[idx].SessionFile == "" && sessionFile != "" {
				out[idx].SessionFile = sessionFile
			}
		}
		if last := pi.LastSession(sessionRoot, handle); !ok && last != "" {
			key := [3]string{handle, harness.Pi, last}
			stopped := sessionConversation{Handle: handle, Provider: harness.Pi, ID: last, State: conversationStopped, Source: "pi-bridge"}
			if idx, exists := seen[key]; !exists {
				seen[key] = len(out)
				out = append(out, stopped)
			} else if out[idx].State == conversationUncertain {
				out[idx] = stopped
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Handle != b.Handle {
			return a.Handle < b.Handle
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		return a.ID < b.ID
	})
	if out == nil {
		return []sessionConversation{}
	}
	return out
}

func launchConversations(sessionRoot string, agents []string) []sessionConversation {
	identity, err := fsq.SnapshotDeliveryRoot(sessionRoot)
	if err != nil {
		return nil
	}
	root, err := fsq.OpenDeliveryRoot(sessionRoot, identity)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	var out []sessionConversation
	for _, handle := range agents {
		record, err := launch.LoadConversation(root, handle)
		if err != nil || record.Identity.ID == "" {
			continue
		}
		state := conversationUncertain
		if record.State == launch.CaptureReady {
			state = conversationReady
		}
		out = append(out, sessionConversation{
			Handle: handle, Provider: record.Identity.Provider, ID: record.Identity.ID, State: state, Source: "launch",
		})
	}
	return out
}

// bindingState is the state of a binding that was revoked at revoked (zero
// while it holds). A revoked binding older than the retention is dropped
// (ok false).
func bindingState(revoked time.Time, uncertain bool, now time.Time) (string, bool) {
	switch {
	case revoked.IsZero() && uncertain:
		return conversationUncertain, true
	case revoked.IsZero():
		return conversationReady, true
	case now.Sub(revoked) > revokedConversationRetention:
		return "", false
	default:
		return conversationRevoked, true
	}
}

func (sources conversationSources) codexConversations(rootID string) []sessionConversation {
	var out []sessionConversation
	for _, b := range sources.codex {
		if !fsq.SamePersistedTreeIdentity(b.RootID, rootID) {
			continue
		}
		state, ok := bindingState(b.Revoked, b.Uncertain, sources.now)
		if !ok {
			continue
		}
		out = append(out, sessionConversation{Handle: b.Me, Provider: launch.CodexProvider, ID: b.Thread, State: state, Source: "codex-thread"})
	}
	return out
}

func (sources conversationSources) agyConversations(sessionRoot, rootID string) []sessionConversation {
	canonicalRoot := canonicalExistingPath(sessionRoot)
	var out []sessionConversation
	for _, b := range sources.agy {
		// fsq.SamePersistedTreeIdentity requires the canonical path to match first
		// because file IDs can repeat across volumes.
		if canonicalExistingPath(b.Root) != canonicalRoot || !fsq.SamePersistedTreeIdentity(b.RootID, rootID) {
			continue
		}
		state, ok := bindingState(b.Revoked, b.Uncertain, sources.now)
		if !ok {
			continue
		}
		out = append(out, sessionConversation{
			Handle:      b.Me,
			Provider:    launch.AgyProvider,
			ID:          b.ConversationID,
			State:       state,
			Source:      "agy-env",
			SessionFile: b.SessionFile,
		})
	}
	return out
}

// execRevocations returns, per entry, when a later coop exec for the same
// handle replaced it: the write time of the next record of that handle.
// Exec records are written once, when coop exec becomes the harness, so
// their file times are those events. The newest record has none.
func execRevocations(entries []harnessidentity.ExecEntry) []time.Time {
	order := make([]int, len(entries))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return entries[order[a]].RecordedAt.Before(entries[order[b]].RecordedAt) })
	revoked := make([]time.Time, len(entries))
	next := map[string]time.Time{}
	for i := len(order) - 1; i >= 0; i-- {
		idx := order[i]
		revoked[idx] = next[entries[idx].Record.Me]
		next[entries[idx].Record.Me] = entries[idx].RecordedAt
	}
	return revoked
}

func (sources conversationSources) execConversations(rootID string) []sessionConversation {
	var entries []harnessidentity.ExecEntry
	for _, entry := range sources.execs {
		if fsq.SamePersistedTreeIdentity(entry.Record.RootID, rootID) {
			entries = append(entries, entry)
		}
	}
	revoked := execRevocations(entries)
	var out []sessionConversation
	for i, entry := range entries {
		state, ok := bindingState(revoked[i], !entry.Current, sources.now)
		if !ok {
			continue
		}
		record := entry.Record
		if record.Harness == launch.ClaudeProvider {
			if id := sources.claudeSessionID(record); id != "" {
				out = append(out, sessionConversation{Handle: record.Me, Provider: launch.ClaudeProvider, ID: id, State: state, Source: "exec-pid"})
			}
		}
		for _, b := range sources.bindings {
			if b.Mailbox() || b.NativeSession == "" || b.Harness == "" || b.Holder.PID <= 0 ||
				b.Holder.PID != record.Holder.PID || b.Holder.ProcessStart != record.Holder.ProcessStart || b.Holder.BootID != record.Holder.BootID {
				continue
			}
			out = append(out, sessionConversation{Handle: record.Me, Provider: b.Harness, ID: b.NativeSession, State: state, Source: "remote"})
		}
	}
	return out
}

// claudeSessionID joins an exec record with Claude Code's
// sessions/<pid>.json: the file must name the same pid and a process start
// at the recorded second.
func (sources conversationSources) claudeSessionID(record harnessidentity.ExecRecord) string {
	if sources.claudeDir == "" {
		return ""
	}
	path := filepath.Join(sources.claudeDir, "sessions", strconv.Itoa(record.Holder.PID)+".json")
	f, _, err := fsq.OpenRegularNoFollowBounded(path, 1<<20)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	var state struct {
		PID       int    `json:"pid"`
		ProcStart string `json:"procStart"`
		SessionID string `json:"sessionId"`
	}
	if err := json.NewDecoder(f).Decode(&state); err != nil {
		return ""
	}
	start, err := time.ParseInLocation(claudeProcStartLayout, state.ProcStart, time.UTC)
	if err != nil || state.PID != record.Holder.PID || start.Unix() != record.StartUnix || !claudeSessionIDPattern.MatchString(state.SessionID) {
		return ""
	}
	return state.SessionID
}
