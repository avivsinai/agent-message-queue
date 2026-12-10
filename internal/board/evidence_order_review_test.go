package board

import (
	"strings"
	"testing"
)

// et74 review: concurrent read-ahead must not change the first visible error.
func TestFullJSONFirstDamagedRecord(t *testing.T) {
	const decisionKey = "ns#visible-decision"
	const requestKey = "ns#later-request"
	ctx := t.Context()
	s := Snapshot{Messages: map[string]Message{
		decisionKey: {Key: decisionKey, ID: "visible-decision", EvidenceHash: strings.Repeat("a", 64), Kind: "decision", Created: "2026-12-01T00:00:00Z"},
		requestKey:  {Key: requestKey, ID: "later-request", EvidenceHash: strings.Repeat("b", 64), Kind: "ask", Created: "2026-12-01T00:00:00Z"},
	}, evidence: newMessageSource(ctx, Store{Dir: t.TempDir()})}
	m := Model{}
	m.Requests.Recent = []Request{{Message: s.Messages[requestKey]}}
	err := s.FillModel(ctx, &m, true)
	if err == nil || !strings.Contains(err.Error(), decisionKey) {
		t.Fatalf("first visible damaged item should be %s; got %v", decisionKey, err)
	}
}
