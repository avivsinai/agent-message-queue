package machineagent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	orphanReplyReason  = "the question this answers expired or its record is unreadable"
	orphanTombstoneDir = "_tombstones" // binding.ValidName refuses the leading underscore
	// SHORTCUT: tombstones cover only prunes after this change and expire
	// after 30 days; older replies return to main routing. A durable post
	// index is the upgrade if complete history is required.
	orphanTombstoneKeep = 30 * 24 * time.Hour
)

type orphanTombstone struct {
	Event    string    `json:"event"`
	Kind     string    `json:"kind"`
	PrunedAt time.Time `json:"pruned_at"`
}

func (s *Agent) writeOrphanTombstone(dir, kind, event string, now time.Time) error {
	if event == "" {
		return nil
	}
	id, err := nostr.IDFromHex(event)
	if err != nil {
		return fmt.Errorf("orphan tombstone event: %w", err)
	}
	raw, err := json.Marshal(orphanTombstone{Event: id.Hex(), Kind: kind, PrunedAt: now.UTC()})
	if err != nil {
		return err
	}
	return s.writeState(filepath.Join(dir, id.Hex()+".json"), raw)
}

func readOrphanTombstone(dir, kind, event string, now time.Time) (bool, error) {
	id, err := nostr.IDFromHex(event)
	if err != nil {
		return false, nil
	}
	path := filepath.Join(dir, id.Hex()+".json")
	raw, err := fsq.ReadRegularNoFollowBounded(path, 4096)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var tomb orphanTombstone
	if err := json.Unmarshal(raw, &tomb); err != nil {
		return false, err
	}
	if tomb.Event != id.Hex() || tomb.Kind != kind || tomb.PrunedAt.IsZero() {
		return false, errors.New("invalid orphan tombstone")
	}
	return now.Before(tomb.PrunedAt.Add(orphanTombstoneKeep)), nil
}

func pruneOrphanTombstones(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		raw, err := fsq.ReadRegularNoFollowBounded(path, 4096)
		var tomb orphanTombstone
		if err == nil && json.Unmarshal(raw, &tomb) == nil && !tomb.PrunedAt.IsZero() {
			if now.Before(tomb.PrunedAt.Add(orphanTombstoneKeep)) {
				continue
			}
		} else if info, infoErr := entry.Info(); infoErr == nil && now.Before(info.ModTime().Add(orphanTombstoneKeep)) {
			continue
		}
		_ = os.Remove(path)
	}
}

// orphanReplyOf refuses only positive tombstone evidence. Other posts keep
// main's session, command and notice paths; no relay lookup or mirror scan
// is needed. Pre-upgrade prunes have no tombstone and also keep main's path.
func (s *Agent) orphanReplyOf(m ownerMsg) (decision, bool) {
	refs, tagged := replyRefs(m.event)
	if !tagged || len(refs) == 0 {
		return decision{}, false
	}
	now := time.Now()
	for _, store := range []struct{ kind, dir string }{
		{kind: "ask", dir: filepath.Join(s.stateDir, "asks", orphanTombstoneDir)},
		{kind: "dialog", dir: filepath.Join(s.stateDir, "dialogs", orphanTombstoneDir)},
	} {
		for _, ref := range refs {
			found, err := readOrphanTombstone(store.dir, store.kind, ref, now)
			if err != nil {
				return decision{kind: decidedOrphan, orphan: m.event, orphanErr: err}, true
			}
			if found {
				return decision{kind: decidedOrphan, orphan: m.event}, true
			}
		}
	}
	return decision{}, false
}

func orphanReplyAckReason(text, reason string) string {
	clean := strings.Map(func(r rune) rune {
		if format.IsControl(r) || format.IsBidiControl(r) {
			return ' '
		}
		return r
	}, dropMentions(text))
	excerpt := strings.Join(strings.Fields(clean), " ")
	if excerpt == "" {
		excerpt = "(empty reply)"
	}
	if runes := []rune(excerpt); len(runes) > 80 {
		excerpt = string(runes[:80]) + "…"
	}
	return fmt.Sprintf("Not delivered: %q. %s. Send it again as a new message.", excerpt, reason)
}
