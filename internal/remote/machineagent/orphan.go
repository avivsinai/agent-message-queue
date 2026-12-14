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
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

const (
	orphanReplyReason  = "The question or dialog is no longer available or its record is unreadable."
	orphanTombstoneDir = "_tombstones" // binding.ValidName refuses the leading underscore
	// Refusal evidence expires after 30 days; older tombstones do not alter routing.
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
	d, ok := s.resolvedDialogReplyOf(refs)
	d.orphan = m.event
	return d, ok
}

// resolvedDialogReplyOf covers a saved dialog after resolution and before
// pruning. Its post and resolution records are positive stale evidence.
func (s *Agent) resolvedDialogReplyOf(refs []string) (decision, bool) {
	dialogRoot, err := dialog.Root()
	if err != nil {
		return decision{}, false
	}
	postRoot := filepath.Join(s.stateDir, "dialogs")
	entries, err := os.ReadDir(postRoot)
	if err != nil {
		return decision{}, false
	}
	for _, session := range entries {
		if !session.IsDir() || session.Name() == orphanTombstoneDir {
			continue
		}
		for _, folder := range []string{session.Name(), filepath.Join(session.Name(), "done")} {
			posts, _ := os.ReadDir(filepath.Join(postRoot, folder))
			for _, entry := range posts {
				id, ok := strings.CutSuffix(entry.Name(), ".json")
				if !ok || !entry.Type().IsRegular() {
					continue
				}
				post, found := readDialogPost(filepath.Join(postRoot, folder, entry.Name()))
				if !found || !replyNamesEvent(refs, post.Event) {
					continue
				}
				phase, _, _, _, err := dialog.Lookup(filepath.Join(dialogRoot, session.Name()), id)
				if err != nil {
					return decision{kind: decidedOrphan, orphanErr: err}, true
				}
				if phase != dialog.PhaseOpen {
					return decision{kind: decidedOrphan}, true
				}
			}
		}
	}
	return decision{}, false
}

func replyNamesEvent(refs []string, event string) bool {
	for _, ref := range refs {
		id, err := nostr.IDFromHex(ref)
		if err == nil && id.Hex() == event {
			return true
		}
	}
	return false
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
	return fmt.Sprintf("Not delivered: %q. %s Send it again as a new message.", excerpt, reason)
}
