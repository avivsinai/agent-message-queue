package linkio

import (
	"testing"
	"time"
)

// agent-message-queue-ogfz: live calls, requests, writes and consent/work
// hold refresh; offers and durable counters alone do not.
func TestCarrierBusySeparatesLiveWorkFromDurableRecords(t *testing.T) {
	fixed := time.Date(2026, 12, 6, 21, 0, 0, 0, time.UTC)
	queued := &dispatcher{queued: 1}
	cases := []struct {
		name      string
		component *Carrier
		text      string
	}{
		{name: "call", component: &Carrier{waiters: map[string]waiter{"request": {}}}, text: "a link call waiting for its response"},
		{name: "retiring grant", component: &Carrier{retiringGrants: map[string]int{"grant": 1}}, text: "a grant or consent revocation awaiting its durable decision"},
		{name: "write", component: &Carrier{writing: 1}, text: "a write in progress"},
		{name: "consent removal", component: &Carrier{revokes: map[string]revokePending{"credential": {}}}, text: "a consent removal that is not yet written"},
		{name: "request", component: &Carrier{sess: &session{dispatch: queued}}, text: "a link request queued or running"},
		{name: "retired connection", component: &Carrier{retired: map[*dispatcher]struct{}{queued: {}}}, text: "a request from a retired connection still running"},
		{name: "held task", component: &Carrier{held: held{tasks: map[string]*HeldTask{"task": {NotAfter: fixed.Add(time.Minute)}}}, cfg: Config{Now: func() time.Time { return fixed }}}, text: "a held task waiting for the user's confirmation"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if busy, text := tc.component.Busy(); !busy || text != tc.text {
				t.Fatalf("live work Busy() = %t, %q, want busy %q", busy, text, tc.text)
			}
		})
	}

	durable := &Carrier{
		offers: map[string]map[int64]*offer{"owned": {1: {}}},
		owed:   map[string]int64{"owned": 1},
		cfg:    Config{Now: func() time.Time { return fixed }},
	}
	if busy, text := durable.Busy(); busy || text != "" {
		t.Fatalf("durable offers/counters Busy() = %t, %q", busy, text)
	}
	durable.held.tasks = map[string]*HeldTask{"expired": {NotAfter: fixed}}
	if busy, text := durable.Busy(); busy || text != "" {
		t.Fatalf("expired task Busy() = %t, %q", busy, text)
	}
	legacy := map[string]uint64{"grant": 1}
	durable.revokedBindings.Store(&legacy)
	if busy, text := durable.Busy(); !busy || text != "a grant revocation awaiting its replacement generation" {
		t.Fatalf("unwritten replacement generation Busy() = %t, %q", busy, text)
	}
	legacy = map[string]uint64{}
	durable.revokedBindings.Store(&legacy)
	named := map[namedRevoke]namedHold{{binding: "one", digest: "d"}: {held: 1, awaitingReplay: true}}
	durable.named.Store(&named)
	if busy, text := durable.Busy(); !busy || text != "a grant revocation awaiting its durable decision" {
		t.Fatalf("undecided store replay Busy() = %t, %q", busy, text)
	}
	named = map[namedRevoke]namedHold{{binding: "one", digest: "d"}: {unsettled: true}}
	durable.named.Store(&named)
	if busy, text := durable.Busy(); !busy || text != "a grant revocation awaiting its durable decision" {
		t.Fatalf("unsettled grant Busy() = %t, %q", busy, text)
	}
	named = map[namedRevoke]namedHold{{binding: "one", digest: "d"}: {}}
	durable.named.Store(&named)
	if busy, text := durable.Busy(); busy || text != "" {
		t.Fatalf("settled revocation Busy() = %t, %q", busy, text)
	}
}
