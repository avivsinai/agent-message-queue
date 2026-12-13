package machineagent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/mirror"
)

const (
	orphanReplyReason   = "the question this answers expired or its record is unreadable"
	orphanLookupReason  = "the thread could not be checked"
	orphanLookupTimeout = 5 * time.Second
)

// orphanReplyOf recognizes a reply to a root event on our relay after the
// live mirror, dialog and readable-ask readers have declined it. Without a
// readable record no AMQ recipient can be proven, so the reply gets only an
// owner acknowledgement; it never becomes a command or session input.
func (s *Agent) orphanReplyOf(m ownerMsg) (decision, bool) {
	refs, tagged := replyRefs(m.event)
	if !tagged || len(refs) == 0 || s.direct == nil {
		return decision{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), orphanLookupTimeout)
	defer cancel()
	for _, ref := range refs {
		found, err := s.direct.Lookup(ctx, ref)
		if err != nil {
			return decision{kind: decidedOrphan, orphan: m.event, orphanReason: orphanLookupReason, orphanErr: err}, true
		}
		if found {
			return decision{kind: decidedOrphan, orphan: m.event}, true
		}
	}
	return decision{}, false
}

// liveSessionThreadReply reports whether refs name a posted turn of the
// channel's live session. Its ordinary text and slash commands keep the
// session path. Ask and dialog posts are top-level and have no turn claim.
func (s *Agent) liveSessionThreadReply(m ownerMsg) bool {
	refs, tagged := replyRefs(m.event)
	if !tagged || len(refs) == 0 {
		return false
	}
	r, ok := s.channelRoute(m.channel)
	if !ok {
		return false
	}
	b, err := binding.ReadNamed(r.Name)
	if err != nil || !s.serves(r, b) || !s.live(b) {
		return false
	}
	dir, err := mirror.DirFor(r.Name)
	if err != nil {
		return false
	}
	entries, err := os.ReadDir(filepath.Join(dir, "posted"))
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		claim, found := readMirrorClaim(filepath.Join(dir, "posted", entry.Name()))
		if found && claim.Channel == m.channel && claim.Event != "" && slices.Contains(refs, claim.Event) {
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
	return fmt.Sprintf("Not delivered: %q. %s. Send it again as a new message.", excerpt, reason)
}
