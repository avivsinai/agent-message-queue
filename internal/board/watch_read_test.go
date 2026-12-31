package board

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// A watch verifies the effective row, including nested journal edits, and
// its retained generation is valid only for the exact published bytes.
func TestReadWatchStateVerifiesEffectiveJournalRows(t *testing.T) {
	ctx := t.Context()
	store, _ := acquisitionTestStore(t)
	base, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	entry := thread.Entry{ID: "ask", Thread: "work", From: "worker", To: []string{"user"}, Subject: "Review", Body: "Review the change", Kind: "question"}
	blob, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	hash := evidenceDigest(blob)
	msg := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, hash)
	if _, err := store.saveEvidence(ctx, [][]byte{blob}, nil); err != nil {
		t.Fatal(err)
	}
	msg.Subject = "before journal replay"
	base.Messages[msg.Key] = msg
	base.Observations = map[string]MessageObservation{msg.Key: {FirstSeen: time.Unix(10, 0).UTC()}}
	raw, err := snapshotBytes(&base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, "snapshot.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	gen, err := json.Marshal(base.Generation + 1)
	if err != nil {
		t.Fatal(err)
	}
	record := journalRecord{Generation: base.Generation + 1, Ops: []journalOp{
		{Path: []string{"generation"}, Value: gen},
		{Path: []string{"message_observations", msg.Key, "bootstrap"}, Value: json.RawMessage("true")},
		{Path: []string{"messages", msg.Key, "subject"}, Value: json.RawMessage(`"Review"`)},
	}}
	writeJournal := func() {
		t.Helper()
		line, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(store.Dir, journalName), append(line, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeJournal()
	state, err := store.ReadWatchState(ctx, Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	if state.Generation != record.Generation || state.watch == nil || state.Messages != nil || state.Observations != nil {
		t.Fatalf("generation %d, compact %v, retained %d messages and %d observations", state.Generation, state.watch != nil, len(state.Messages), len(state.Observations))
	}
	meta, ok := state.HistoryMeta(msg.Key)
	if !ok || meta.Thread != entry.Thread || meta.EvidenceHash != hash || meta.Body != "" {
		t.Fatalf("watch message metadata = %+v, present %v", meta, ok)
	}
	if obs, ok := state.watch.observation(msg.Key); !ok || !obs.Bootstrap || !obs.FirstSeen.Equal(base.Observations[msg.Key].FirstSeen) {
		t.Fatalf("watch observation = %+v, present %v", obs, ok)
	}
	record.Ops[2].Value = json.RawMessage(`"Unverified"`)
	writeJournal()
	if _, err := store.ReadWatchState(ctx, state); err == nil || !strings.Contains(err.Error(), "message evidence does not match snapshot") {
		t.Fatalf("read changed journal with retained generation: %v", err)
	}
}

// Regression test for agent-message-queue-8a6h4: an upgrade changed how the
// first sentence is cut, and each background sync then refused the board
// because a stored summary no longer matched its message.
func TestReadsReplaceDerivedTextOfAnOlderVersion(t *testing.T) {
	ctx := t.Context()
	store, _ := acquisitionTestStore(t)
	base, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	entry := thread.Entry{ID: "ask", Thread: "work", From: "worker", To: []string{"user"}, Subject: "Review", Body: "Close the helpers (e.g. the prompt). Then report.", Kind: "question"}
	blob, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.saveEvidence(ctx, [][]byte{blob}, nil); err != nil {
		t.Fatal(err)
	}
	msg := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, evidenceDigest(blob))
	msg.Body = ""
	msg.Derived = &MessageDerived{Summary: "Close the helpers (e.g."}
	base.Messages = map[string]Message{msg.Key: msg}
	base.Observations = map[string]MessageObservation{msg.Key: {FirstSeen: time.Unix(10, 0).UTC()}}
	raw, err := snapshotBytes(&base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, "snapshot.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	watch, err := store.ReadWatchState(ctx, Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	full, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.verifyMessages(ctx, &full, nil); err != nil {
		t.Fatal(err)
	}
	want := derivedFromEntry(entry).Summary
	if got := full.messageDerived(msg.Key).Summary; got != want {
		t.Errorf("full read gives summary %q, want %q", got, want)
	}
	loaded, err := watch.HistoryLoad(ctx, msg.Key)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.derivedFields().Summary; got != want {
		t.Errorf("watch read gives summary %q, want %q", got, want)
	}
}

// Regression test for agent-message-queue-2677:
// compact watchIndex rows preserve exact Created/FirstSeen/EvidenceHash
// round-trips, bytewise full-key order across differing prefixes, and stable
// namespace+ID review parent lookups across swap-delete in dropRows.
func TestWatchIndexCompactRoundTripAndSwapDeleteReviewParents(t *testing.T) {
	x := newWatchIndex()
	shaA := sha256.Sum256([]byte("a"))
	shaB := sha256.Sum256([]byte("b"))
	shaC := sha256.Sum256([]byte("c"))
	shaD := sha256.Sum256([]byte("d"))
	hexA := hex.EncodeToString(shaA[:])
	hexB := hex.EncodeToString(shaB[:])
	hexC := hex.EncodeToString(shaC[:])
	hexD := hex.EncodeToString(shaD[:])

	nsShort := "/root/a"
	nsLong := "/root/a/sub"
	fixedTZ := time.FixedZone("UTC+2", 2*3600)
	farFuture := time.Date(2300, 1, 2, 3, 4, 5, 0, time.UTC)

	req1 := Message{
		Key: nsShort + "#req-1", ID: "req-1", Namespace: nsShort, Root: nsShort,
		Thread: "p2p/a__b", From: "builder", Kind: format.KindReviewRequest,
		Created:      "2026-12-12T10:00:00.120000Z", // trailing zeros -> non-canonical RFC3339Nano
		EvidenceHash: hexA,
		Context:      map[string]any{"handoff": map[string]any{"commit": "1111111111111111111111111111111111111111", "pr": "owner/repo#1"}},
	}
	resp1 := Message{
		Key: nsShort + "#resp-1", ID: "resp-1", Namespace: nsShort, Root: nsShort,
		Thread: "p2p/a__b", From: "reviewer", Kind: format.KindReviewResponse,
		Created:      "2026-12-12T10:01:00.123456Z", // canonical RFC3339Nano
		EvidenceHash: hexB,
		Refs:         []string{"req-1"},
	}
	danglingResp := Message{
		Key: nsShort + "#resp-dangling", ID: "resp-dangling", Namespace: nsShort, Root: nsShort,
		Thread: "p2p/a__b", From: "reviewer", Kind: format.KindReviewResponse,
		Created:      "2026-12-12T10:02:00Z",
		EvidenceHash: "NonHexFallbackHash",
		Refs:         []string{"missing-parent"},
	}
	req2 := Message{
		Key: nsLong + "#req-2", ID: "req-2", Namespace: nsLong, Root: nsLong,
		Thread: "p2p/a__b", From: "builder", Kind: format.KindReviewRequest,
		Created:      "2026-12-12T10:03:00+02:00",
		EvidenceHash: hexC,
		Context:      map[string]any{"handoff": map[string]any{"commit": "2222222222222222222222222222222222222222", "pr": "owner/repo#2"}},
	}
	// Insert req-1 (slot 0), resp-1 (slot 1), danglingResp (slot 2), req-2 (slot 3).
	for _, m := range []Message{req1, resp1, danglingResp, req2} {
		x.putMessage(m)
	}
	x.putObservation(req1.Key, MessageObservation{FirstSeen: time.Time{}, Bootstrap: true})
	x.putObservation(resp1.Key, MessageObservation{FirstSeen: time.Unix(0, 0).UTC()})
	x.putObservation(danglingResp.Key, MessageObservation{FirstSeen: time.Date(2026, 12, 12, 12, 0, 0, 0, fixedTZ)})
	x.putObservation(req2.Key, MessageObservation{FirstSeen: farFuture, AttemptFingerprint: "fp-2"})
	x.finish()

	// Verify exact Created, EvidenceHash, and FirstSeen round-trips.
	if got := x.meta(x.byKey[watchRowKey{prefix: x.textIDs[nsShort+"#"], suffix: "req-1"}]); got.Created != req1.Created || got.EvidenceHash != hexA {
		t.Fatalf("req1 meta = %+v", got)
	}
	if got := x.meta(x.byKey[watchRowKey{prefix: x.textIDs[nsShort+"#"], suffix: "resp-dangling"}]); got.EvidenceHash != "NonHexFallbackHash" {
		t.Fatalf("fallback hash = %q", got.EvidenceHash)
	}
	if obs, ok := x.observation(req1.Key); !ok || !obs.FirstSeen.IsZero() || !obs.Bootstrap {
		t.Fatalf("zero FirstSeen = %+v, %t", obs, ok)
	}
	if obs, ok := x.observation(resp1.Key); !ok || obs.FirstSeen.IsZero() || !obs.FirstSeen.Equal(time.Unix(0, 0).UTC()) {
		t.Fatalf("epoch FirstSeen = %+v, %t", obs, ok)
	}
	if obs, ok := x.observation(danglingResp.Key); !ok || obs.FirstSeen.Location().String() != fixedTZ.String() {
		t.Fatalf("non-UTC FirstSeen = %+v, %t", obs, ok)
	}
	if obs, ok := x.observation(req2.Key); !ok || !obs.FirstSeen.Equal(farFuture) || obs.AttemptFingerprint != "fp-2" {
		t.Fatalf("far-future FirstSeen = %+v, %t", obs, ok)
	}

	// Verify lexical full-key order matches plain Go string sort across proper-prefix namespaces.
	var gotOrder []string
	for _, n := range x.ordered {
		gotOrder = append(gotOrder, x.rowKey(x.row(n)))
	}
	wantOrder := []string{req1.Key, resp1.Key, danglingResp.Key, req2.Key}
	slices.Sort(wantOrder)
	if !slices.Equal(gotOrder, wantOrder) {
		t.Fatalf("ordered keys = %v, want %v", gotOrder, wantOrder)
	}

	// Delete req-1 (slot 0) so req-2 (last slot) swaps into slot 0.
	// resp-1 referenced req-1 (now deleted) and must NOT match PR #2 via slot 0 reuse.
	x.dropRows(map[string]bool{req1.Key: true})
	snap := Snapshot{watch: x}
	prs := map[string]*openPRTarget{
		"owner/repo#2": {head: "2222222222222222222222222222222222222222"},
	}
	for key := range snap.reviewResponseKeys(prs, nil) {
		t.Fatalf("swap-deleted slot aliased another PR: matched %s", key)
	}

	// A parent arriving later resolves cleanly for danglingResp without rebuilding earlier responses.
	lateParent := Message{
		Key: nsShort + "#missing-parent", ID: "missing-parent", Namespace: nsShort, Root: nsShort,
		Thread: "p2p/a__b", From: "builder", Kind: format.KindReviewRequest,
		Created: "2026-12-12T10:04:00Z", EvidenceHash: hexD,
		Context: map[string]any{"handoff": map[string]any{"commit": "3333333333333333333333333333333333333333", "pr": "owner/repo#3"}},
	}
	x.publishRows(map[string]Message{lateParent.Key: lateParent}, nil)
	var matched []string
	for key := range snap.reviewResponseKeys(map[string]*openPRTarget{
		"owner/repo#3": {head: "3333333333333333333333333333333333333333"},
	}, nil) {
		matched = append(matched, key)
	}
	if !slices.Equal(matched, []string{danglingResp.Key}) {
		t.Fatalf("late parent match = %v, want [%s]", matched, danglingResp.Key)
	}
}

// A fresh watch read rebuilds the Snapshot and must keep the public label
// key, or the projection of a path-derived native container panics in
// keyedLabel and a later ProjectCheckWith diverges from a full read.
func TestReadWatchStateKeepsPublicLabelKey(t *testing.T) {
	ctx := t.Context()
	store, _ := acquisitionTestStore(t)
	base, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A codex-goals task whose alias namespace is a filesystem path (the codex
	// home) makes a card with a path-derived authority. Its public form needs
	// the label key: publicContainerReferences -> card.Authority ->
	// publicContainerAlias -> publicNativeNamespace -> publicContainerRef ->
	// keyedLabel panics when the key is missing.
	goalID := "119f0000-0000-4000-8000-000000000001"
	alias := "codex-goals:/home/alice/.codex:" + goalID
	item := Item{
		Namespace: "/home/alice/.codex", Source: "codex-goals",
		Ref:       Ref{Kind: "codex-goal", ID: goalID},
		Container: "019f0000-0000-7000-8000-000000000001",
		Title:     "goal", State: StateActive,
	}
	if base.Tasks == nil {
		base.Tasks = map[string]Task{}
	}
	if base.Facts == nil {
		base.Facts = map[string]AliasFact{}
	}
	if base.Anchors == nil {
		base.Anchors = map[string]string{}
	}
	if base.Aliases == nil {
		base.Aliases = map[string]string{}
	}
	base.Tasks["task-goal"] = Task{ID: "task-goal", Title: "goal", Fact: item, Authority: alias, Aliases: []string{alias}}
	base.Facts[alias] = AliasFact{Alias: alias, Fact: item, ObservedAt: base.PublishedAt}
	base.Anchors[alias] = "task-goal"
	base.Aliases[alias] = "task-goal"
	raw, err := snapshotBytes(&base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, "snapshot.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	watch, err := store.ReadWatchState(ctx, Snapshot{})
	if err != nil {
		t.Fatalf("ReadWatchState: %v", err)
	}
	full, err := store.ReadPublication(ctx, Snapshot{})
	if err != nil {
		t.Fatalf("ReadPublication: %v", err)
	}
	now := time.Unix(1700000000, 0).UTC()
	cfg := DefaultConfig()
	// The full read has the label key and produces the opaque public authority.
	fullModel := full.ProjectCheckWith(cfg, now, Freshness{}, nil)
	publicAuthority := cardAuthorityWithPrefix(fullModel, "codex-goals:")
	if publicAuthority == "" {
		t.Fatalf("full-read model has no codex-goals card authority: %+v", fullModel)
	}
	if strings.Contains(publicAuthority, "/home/alice") {
		t.Fatalf("full-read authority leaked the private namespace: %q", publicAuthority)
	}
	// The watch read must derive the same public authority instead of
	// panicking on the missing key.
	watchModel := watch.ProjectCheckWith(cfg, now, Freshness{}, nil)
	if got := cardAuthorityWithPrefix(watchModel, "codex-goals:"); got != publicAuthority {
		t.Fatalf("watch public authority = %q, full read = %q", got, publicAuthority)
	}
}

// cardAuthorityWithPrefix returns the first card authority or alias that starts
// with prefix across the projected columns, historical, and forge cards.
func cardAuthorityWithPrefix(m Model, prefix string) string {
	cards := append([]Card{}, m.Historical...)
	cards = append(cards, m.Forge...)
	for _, col := range m.Columns {
		cards = append(cards, col.Cards...)
	}
	for _, card := range cards {
		if strings.HasPrefix(card.Authority, prefix) {
			return card.Authority
		}
		for _, alias := range card.Aliases {
			if strings.HasPrefix(alias, prefix) {
				return alias
			}
		}
	}
	return ""
}
