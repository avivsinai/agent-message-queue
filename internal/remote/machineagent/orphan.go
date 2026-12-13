package machineagent

import (
	"context"
	"fmt"
	"strings"
)

const orphanReplyReason = "the question this answers expired or its record is unreadable"

// orphanReplyOf recognizes a reply to a root event on our relay after the
// live mirror, dialog and readable-ask readers have declined it. Without a
// readable record no AMQ recipient can be proven, so the reply gets only an
// owner acknowledgement; it never becomes a command or session input.
func (s *Agent) orphanReplyOf(m ownerMsg) (decision, bool) {
	refs, tagged := replyRefs(m.event)
	if !tagged || len(refs) == 0 || s.direct == nil {
		return decision{}, false
	}
	ctx, cancel := s.bound(context.Background())
	defer cancel()
	for _, ref := range refs {
		found, err := s.direct.Lookup(ctx, ref)
		if err == nil && found {
			return decision{kind: decidedOrphan, orphan: m.event}, true
		}
	}
	return decision{}, false
}

func orphanReplyAck(text string) string {
	excerpt := strings.Join(strings.Fields(dropMentions(text)), " ")
	if excerpt == "" {
		excerpt = "(empty reply)"
	}
	if runes := []rune(excerpt); len(runes) > 80 {
		excerpt = string(runes[:80]) + "…"
	}
	return fmt.Sprintf("Not delivered: %q. %s. Send it again as a new message.", excerpt, orphanReplyReason)
}
