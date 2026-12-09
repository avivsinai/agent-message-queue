package cli

import (
	"encoding/json"
	"io"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const coopCompactionStateFile = ".wake.compact.json"

// ExitPlanMode carries the whole plan in its hook input. PreCompact and
// other shared co-op receivers use the same platform-neutral bound.
const maxWakeDialogHookInputBytes = 8 << 20

// Source is delivery evidence, not running state. The record's original
// write time bounds a started grace; a compact source ends that grace and
// never changes the time. A newer PreCompact supersedes it normally.
type coopCompactionState struct {
	Schema  int    `json:"schema"`
	Session string `json:"session_id"`
	Source  string `json:"source"`
}

type coopCompactionInput struct {
	HookEventName string `json:"hook_event_name"`
	Session       string `json:"session_id"`
	Source        string `json:"source"`
}

func readCoopCompaction(stdin io.Reader) (coopCompactionInput, bool) {
	var in coopCompactionInput
	if json.NewDecoder(io.LimitReader(stdin, maxWakeDialogHookInputBytes)).Decode(&in) != nil || in.Session == "" {
		return coopCompactionInput{}, false
	}
	return in, true
}

// writeCoopCompaction is the bounded evidence of PreCompact. Before the
// installed hook exists, the wake has no record and behaves as before.
func writeCoopCompaction(stdin io.Reader) error {
	in, ok := readCoopCompaction(stdin)
	if !ok || in.HookEventName != "PreCompact" {
		return nil
	}
	root, me, _, err := coopHookContext()
	if err != nil || root == "" || me == "" {
		return nil
	}
	_ = writeCoopHookState(filepath.Join(fsq.AgentBase(root, me), coopCompactionStateFile),
		coopCompactionState{Schema: 1, Session: in.Session, Source: "pre-compact"})
	return nil
}

// A compact SessionStart ends its session's record rather than renewing
// its time. Its waiter takes over delivery; another session does not clear
// the record. Atomic replacement avoids unlinking a concurrent newer start.
func completeCoopCompaction(stdin io.Reader, root, me string) {
	in, ok := readCoopCompaction(stdin)
	if !ok || in.HookEventName != "SessionStart" || in.Source != "compact" {
		return
	}
	path := filepath.Join(fsq.AgentBase(root, me), coopCompactionStateFile)
	var old coopCompactionState
	if _, ok := readCoopHookRecord(path, &old); !ok || old.Schema != 1 || old.Source != "pre-compact" || old.Session != in.Session {
		return
	}
	_ = writeCoopHookState(path, coopCompactionState{Schema: 1, Session: in.Session, Source: "compact"})
}
