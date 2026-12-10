package board

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func TestLastCoderMessagesSelectsExactP2PWithoutBodies(t *testing.T) {
	coder := usage.RosterKey{Session: "team-one", Handle: "coder"}
	lead := usage.RosterKey{Session: "team-one", Handle: "lead"}
	otherCoder := usage.RosterKey{Session: "team-two", Handle: "worker-two"}
	otherLead := usage.RosterKey{Session: "team-two", Handle: "other-lead"}
	messages := map[string]Message{
		"early-offset":    {Session: coder.Session, From: coder.Handle, To: []string{lead.Handle}, Thread: "p2p/coder__lead", Created: "2026-12-09T10:00:00+02:00", Subject: "earlier timestamp"},
		"latest":          {Session: coder.Session, From: coder.Handle, To: []string{lead.Handle}, Thread: "p2p/coder__lead", Created: "2026-12-09T09:00:00Z", Subject: "selected subject", Body: "do-not-export-this-body"},
		"lead-reply":      {Session: coder.Session, From: lead.Handle, To: []string{coder.Handle}, Thread: "p2p/coder__lead", Created: "2026-12-09T10:00:00Z", Subject: "reply, not a coder message"},
		"other-recipient": {Session: coder.Session, From: coder.Handle, To: []string{"other"}, Thread: "p2p/coder__lead", Created: "2026-12-09T11:00:00Z"},
		"other-session":   {Session: "another-session", From: coder.Handle, To: []string{lead.Handle}, Thread: "p2p/coder__lead", Created: "2026-12-09T12:00:00Z"},
		"other-thread":    {Session: coder.Session, From: coder.Handle, To: []string{lead.Handle}, Thread: "work/coder", Created: "2026-12-09T12:00:00Z"},
		"valid-second":    {Session: otherCoder.Session, From: otherCoder.Handle, To: []string{otherLead.Handle}, Thread: "p2p/other-lead__worker-two", Created: "2026-12-09T08:00:00Z", Subject: "not the known latest"},
		"undated":         {Session: otherCoder.Session, From: otherCoder.Handle, To: []string{otherLead.Handle}, Thread: "p2p/other-lead__worker-two", Created: "not-a-time", Subject: "undated"},
	}
	got := lastCoderMessages(messages, map[usage.RosterKey]usage.RosterKey{coder: lead, otherCoder: otherLead})
	last, ok := got[coder]
	if !ok || last.Subject != "selected subject" || last.At != "2026-12-09T09:00:00Z" || len(got) != 1 {
		t.Fatalf("last messages = %+v", got)
	}
	encoded, err := json.Marshal(last)
	if err != nil || !strings.Contains(string(encoded), "selected subject") || strings.Contains(string(encoded), "do-not-export-this-body") || strings.Contains(string(encoded), "/queue") {
		t.Fatalf("message export = %s, %v", encoded, err)
	}
}

func TestCoderMessageThreadUsesNameOrder(t *testing.T) {
	if got := coderMessageThread("second", "first"); got != "p2p/first__second" {
		t.Fatalf("thread = %q", got)
	}
}
