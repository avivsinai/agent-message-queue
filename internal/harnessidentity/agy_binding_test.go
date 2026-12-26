package harnessidentity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestAgyPublishBindingRevocationNoReclaimAndStrictChecks(t *testing.T) {
	home := t.TempDir()
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	t.Setenv("HOME", home)

	appData := filepath.Join(home, "agy-data")
	root := filepath.Join(home, "repo", ".agent-mail", "session1")
	baseRoot := filepath.Join(home, "repo", ".agent-mail")
	conv1 := "11111111-1111-4111-8111-111111111111"
	conv2 := "22222222-2222-4222-8222-222222222222"

	for _, id := range []string{conv1, conv2} {
		p := AgyTranscriptPath(appData, id)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	rec1 := AgyBindingRecord{
		ConversationID: conv1,
		AppDataDir:     appData,
		SessionFile:    AgyTranscriptPath(appData, conv1),
		Root:           root,
		BaseRoot:       baseRoot,
		Session:        "session1",
		Me:             "agy",
		RootID:         "v1:test:1:1",
		BaseRootID:     "v1:test:1:0",
	}

	// Reject an arbitrary .jsonl path that does not match the canonical transcript path.
	badPathRec := rec1
	badPathRec.SessionFile = filepath.Join(home, "other.jsonl")
	if err := AgyPublishBinding(badPathRec); err == nil {
		t.Fatal("AgyPublishBinding accepted arbitrary non-canonical session_file")
	}

	if err := AgyPublishBinding(rec1); err != nil {
		t.Fatalf("AgyPublishBinding(rec1): %v", err)
	}
	if err := AgyPublishBinding(rec1); err != nil {
		t.Fatalf("AgyPublishBinding(rec1 repeat): %v", err)
	}

	rec2 := rec1
	rec2.ConversationID = conv2
	rec2.SessionFile = AgyTranscriptPath(appData, conv2)
	if err := AgyPublishBinding(rec2); err != nil {
		t.Fatalf("AgyPublishBinding(rec2): %v", err)
	}
	current, ok, err := CurrentBinding(root, rec2.RootID, rec2.Me, conv2)
	if err != nil || !ok || current.ConversationID != conv2 {
		t.Fatalf("direct current binding = %+v, current = %v, %v", current, ok, err)
	}
	if runtime.GOOS != "windows" {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
		linkedRoot := filepath.Join(home, "linked-root")
		if err := os.Symlink(root, linkedRoot); err != nil {
			t.Fatal(err)
		}
		current, ok, err = CurrentBinding(linkedRoot, rec2.RootID, rec2.Me, conv2)
		if err != nil || !ok || current.ConversationID != conv2 {
			t.Fatalf("symlinked-root current binding = %+v, current = %v, %v", current, ok, err)
		}
	}
	if _, ok, err := CurrentBinding(root, rec1.RootID, rec1.Me, conv1); err != nil || ok {
		t.Fatalf("superseded conversation is current = %v, %v", ok, err)
	}
	if _, ok, err := CurrentBinding(root, "v1:test:2:1", rec2.Me, conv2); err != nil || !ok {
		t.Fatalf("device change hid the current binding = %v, %v", ok, err)
	}

	// An ordinary command in the older superseded conversation must not reclaim current.
	if err := AgyPublishBinding(rec1); err != nil {
		t.Fatalf("AgyPublishBinding(rec1 after rec2): %v", err)
	}

	bindings, err := AgyBindings()
	if err != nil {
		t.Fatalf("AgyBindings: %v", err)
	}
	if len(bindings) != 2 {
		t.Fatalf("len(AgyBindings) = %d, want 2: %+v", len(bindings), bindings)
	}
	byID := map[string]AgyBinding{}
	for _, b := range bindings {
		byID[b.ConversationID] = b
	}
	if b := byID[conv2]; !b.Revoked.IsZero() || b.Uncertain || b.SessionFile != rec2.SessionFile {
		t.Fatalf("current binding = %+v, want ready with session_file %q", b, rec2.SessionFile)
	}
	if b := byID[conv1]; b.Revoked.IsZero() || b.Uncertain {
		t.Fatalf("superseded binding = %+v, want revoked", b)
	}

	// Corrupt/unreadable current marker must preserve uncertain state for conv2
	// rather than turning it into a definite revocation, and refuse new publishes.
	curPath := filepath.Join(home, ".amq", agyLayout.name, "current", currentMarkerKey(root, rec2.RootID, rec2.Me)+".json")
	if err := os.WriteFile(curPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	bindings, err = AgyBindings()
	if err != nil {
		t.Fatalf("AgyBindings with corrupt current: %v", err)
	}
	byID = map[string]AgyBinding{}
	for _, b := range bindings {
		byID[b.ConversationID] = b
	}
	if b := byID[conv2]; !b.Uncertain || !b.Revoked.IsZero() {
		t.Fatalf("conv2 with unreadable current = %+v, want Uncertain=true Revoked=zero", b)
	}
	rec3 := rec1
	rec3.ConversationID = "33333333-3333-4333-8333-333333333333"
	rec3.SessionFile = ""
	if err := AgyPublishBinding(rec3); err == nil {
		t.Fatal("AgyPublishBinding overwrote an unreadable current marker")
	}
}

// Review finding: without a conversation store in the home, a store below the
// working directory proved a binding.
func TestAgyCurrentBindingIgnoresAStoreInTheWorkingDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	record := AgyBindingRecord{
		ConversationID: "11111111-1111-4111-8111-111111111111", AppDataDir: filepath.Join(home, "agy-data"),
		Root: filepath.Join(home, "queue"), BaseRoot: filepath.Join(home, "queue"),
		Me: "agy", RootID: "v1:test:1:1", BaseRootID: "v1:test:1:1",
	}
	if err := AgyPublishBinding(record); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(home, ".amq", agyLayout.name))
	empty := t.TempDir()
	t.Setenv("HOME", empty)
	t.Setenv("USERPROFILE", empty)
	if got, current, err := CurrentBinding(record.Root, record.RootID, record.Me, record.ConversationID); err != nil || current {
		t.Fatalf("binding without a store = %+v, current = %v, %v", got, current, err)
	}
}

// Review finding: interrupted publication between record/current/transition
// writes must recover on retry without conflating unfinished publication with
// supersession; transition replay must isolate roots by canonical path as well
// as file ID; and store validation must check every sibling directory for
// private 0700 permissions even when an earlier sibling is absent.
func TestAgyPublishBindingRecoveryRootIsolationAndStoreValidation(t *testing.T) {
	t.Run("retry after record commit", func(t *testing.T) {
		home := t.TempDir()
		if real, err := filepath.EvalSymlinks(home); err == nil {
			home = real
		}
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)

		r := AgyBindingRecord{
			Schema:         1,
			ConversationID: "33333333-3333-4333-8333-333333333333",
			AppDataDir:     filepath.Join(home, "data"),
			Root:           filepath.Join(home, "base", "s"),
			BaseRoot:       filepath.Join(home, "base"),
			Session:        "s",
			Me:             "agy",
			RootID:         "v1:test:1:1",
			BaseRootID:     "v1:test:1:0",
		}
		store, err := openStoreDir(agyLayout, true)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(store, "conversations", r.ConversationID+".json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := AgyPublishBinding(r); err != nil {
			t.Fatalf("AgyPublishBinding retry after record commit: %v", err)
		}
		bs, err := AgyBindings()
		if err != nil {
			t.Fatal(err)
		}
		if len(bs) != 1 || bs[0].Uncertain || bs[0].Bound.IsZero() || !bs[0].Revoked.IsZero() {
			t.Fatalf("retry returned success but binding is not ready with transition: %+v", bs)
		}
	})

	t.Run("retry after current marker without transition event", func(t *testing.T) {
		home := t.TempDir()
		if real, err := filepath.EvalSymlinks(home); err == nil {
			home = real
		}
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)

		r := AgyBindingRecord{
			Schema:         1,
			ConversationID: "44444444-4444-4444-8444-444444444444",
			AppDataDir:     filepath.Join(home, "data"),
			Root:           filepath.Join(home, "base", "s"),
			BaseRoot:       filepath.Join(home, "base"),
			Session:        "s",
			Me:             "agy",
			RootID:         "v1:test:1:1",
			BaseRootID:     "v1:test:1:0",
		}
		store, err := openStoreDir(agyLayout, true)
		if err != nil {
			t.Fatal(err)
		}
		recRaw, _ := json.Marshal(r)
		curRaw, _ := json.Marshal(agyCurrentBinding{Schema: 1, ConversationID: r.ConversationID})
		if err := os.WriteFile(filepath.Join(store, "conversations", r.ConversationID+".json"), recRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(store, "current", currentMarkerKey(r.Root, r.RootID, r.Me)+".json"), curRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := AgyPublishBinding(r); err != nil {
			t.Fatalf("AgyPublishBinding retry after current marker: %v", err)
		}
		bs, err := AgyBindings()
		if err != nil {
			t.Fatal(err)
		}
		if len(bs) != 1 || bs[0].Uncertain || bs[0].Bound.IsZero() {
			t.Fatalf("identical-current fast path failed to repair missing transition: %+v", bs)
		}
	})

	t.Run("cross-volume same file ID stays isolated by canonical root", func(t *testing.T) {
		home := t.TempDir()
		if real, err := filepath.EvalSymlinks(home); err == nil {
			home = real
		}
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)

		recA := AgyBindingRecord{
			ConversationID: "55555555-5555-4555-8555-555555555555",
			AppDataDir:     filepath.Join(home, "data"),
			Root:           filepath.Join(home, "volA", "s"),
			BaseRoot:       filepath.Join(home, "volA"),
			Session:        "s",
			Me:             "agy",
			RootID:         "v1:test:a:99",
			BaseRootID:     "v1:test:a:10",
		}
		recB := recA
		recB.ConversationID = "66666666-6666-4666-8666-666666666666"
		recB.Root = filepath.Join(home, "volB", "s")
		recB.BaseRoot = filepath.Join(home, "volB")
		recB.RootID = "v1:test:b:99" // same file ID 99 on a different device
		recB.BaseRootID = "v1:test:b:10"

		if err := AgyPublishBinding(recA); err != nil {
			t.Fatalf("AgyPublishBinding(recA): %v", err)
		}
		if err := AgyPublishBinding(recB); err != nil {
			t.Fatalf("AgyPublishBinding(recB): %v", err)
		}
		bs, err := AgyBindings()
		if err != nil {
			t.Fatal(err)
		}
		if len(bs) != 2 {
			t.Fatalf("len(AgyBindings) = %d, want 2", len(bs))
		}
		for _, b := range bs {
			if !b.Revoked.IsZero() || b.Uncertain {
				t.Fatalf("cross-volume binding wrongly revoked or uncertain: %+v", b)
			}
		}
	})

	t.Run("store validation checks later siblings when earlier absent and enforces 0700", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("unix directory permissions")
		}
		home := t.TempDir()
		if real, err := filepath.EvalSymlinks(home); err == nil {
			home = real
		}
		t.Setenv("HOME", home)

		store := filepath.Join(home, ".amq", agyLayout.name)
		if err := os.MkdirAll(filepath.Join(store, "bindings"), 0o700); err != nil {
			t.Fatal(err)
		}
		// Ensure .amq and store are 0700 while conversations/ is intentionally absent.
		if err := os.Chmod(filepath.Join(home, ".amq"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(store, 0o700); err != nil {
			t.Fatal(err)
		}
		// Make bindings/ world-readable (0755); validation must still inspect it
		// even though earlier sibling conversations/ does not exist.
		if err := os.Chmod(filepath.Join(store, "bindings"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := AgyBindings(); err == nil {
			t.Fatal("AgyBindings accepted non-0700 bindings/ directory when earlier sibling was absent")
		}
	})

	t.Run("corrupt transition event fails closed and preserves current", func(t *testing.T) {
		home := t.TempDir()
		if real, err := filepath.EvalSymlinks(home); err == nil {
			home = real
		}
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)

		recA := AgyBindingRecord{
			ConversationID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
			AppDataDir:     filepath.Join(home, "data"),
			Root:           filepath.Join(home, "base", "s"),
			BaseRoot:       filepath.Join(home, "base"),
			Session:        "s",
			Me:             "agy",
			RootID:         "v1:test:1:1",
			BaseRootID:     "v1:test:1:0",
		}
		recB := recA
		recB.ConversationID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

		if err := AgyPublishBinding(recA); err != nil {
			t.Fatalf("AgyPublishBinding(recA): %v", err)
		}
		if err := AgyPublishBinding(recB); err != nil {
			t.Fatalf("AgyPublishBinding(recB): %v", err)
		}

		bindingsDir := filepath.Join(home, ".amq", agyLayout.name, "bindings")
		entries, err := os.ReadDir(bindingsDir)
		if err != nil {
			t.Fatal(err)
		}
		corrupted := false
		for _, entry := range entries {
			if filepath.Ext(entry.Name()) == ".json" && entry.Name() != "" && len(entry.Name()) > len(recA.ConversationID) &&
				entry.Name()[len(entry.Name())-len(recA.ConversationID)-5:] == recA.ConversationID+".json" {
				if err := os.WriteFile(filepath.Join(bindingsDir, entry.Name()), []byte("{corrupt"), 0o600); err != nil {
					t.Fatal(err)
				}
				corrupted = true
			}
		}
		if !corrupted {
			t.Fatal("did not find A transition event to corrupt")
		}

		// Observing A again must surface the read error and preserve B as current.
		if err := AgyPublishBinding(recA); err == nil {
			t.Fatal("AgyPublishBinding(recA) succeeded despite corrupt A transition event")
		}
		var cur agyCurrentBinding
		if err := readAgyCurrentBinding(filepath.Join(home, ".amq", agyLayout.name), recB.Root, recB.RootID, recB.Me, &cur); err != nil || cur.ConversationID != recB.ConversationID {
			t.Fatalf("current marker = %+v (err=%v), want %s preserved", cur, err, recB.ConversationID)
		}
	})

	t.Run("unfinished A record after B completes does not replace B", func(t *testing.T) {
		home := t.TempDir()
		if real, err := filepath.EvalSymlinks(home); err == nil {
			home = real
		}
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)

		recA := AgyBindingRecord{
			Schema:         1,
			ConversationID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc",
			AppDataDir:     filepath.Join(home, "data"),
			Root:           filepath.Join(home, "base", "s"),
			BaseRoot:       filepath.Join(home, "base"),
			Session:        "s",
			Me:             "agy",
			RootID:         "v1:test:1:1",
			BaseRootID:     "v1:test:1:0",
		}
		recB := recA
		recB.ConversationID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"

		store, err := openStoreDir(agyLayout, true)
		if err != nil {
			t.Fatal(err)
		}
		rawA, err := json.Marshal(recA)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(store, "conversations", recA.ConversationID+".json"), rawA, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := AgyPublishBinding(recB); err != nil {
			t.Fatalf("AgyPublishBinding(recB): %v", err)
		}
		if err := AgyPublishBinding(recA); err != nil {
			t.Fatalf("AgyPublishBinding(recA after B): %v", err)
		}
		var cur agyCurrentBinding
		if err := readAgyCurrentBinding(store, recB.Root, recB.RootID, recB.Me, &cur); err != nil || cur.ConversationID != recB.ConversationID {
			t.Fatalf("current marker = %+v (err=%v), want %s preserved", cur, err, recB.ConversationID)
		}
		bs, err := AgyBindings()
		if err != nil {
			t.Fatal(err)
		}
		byID := map[string]AgyBinding{}
		for _, b := range bs {
			byID[b.ConversationID] = b
		}
		if b := byID[recB.ConversationID]; b.Uncertain || !b.Revoked.IsZero() || b.Bound.IsZero() {
			t.Fatalf("B binding = %+v, want ready", b)
		}
		if a := byID[recA.ConversationID]; !a.Uncertain || !a.Bound.IsZero() {
			t.Fatalf("unfinished A binding = %+v, want Uncertain=true Bound=zero", a)
		}
	})

	t.Run("interrupted rotation from A to B recovers on B retry", func(t *testing.T) {
		home := t.TempDir()
		if real, err := filepath.EvalSymlinks(home); err == nil {
			home = real
		}
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)

		old := AgyBindingRecord{
			ConversationID: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee",
			AppDataDir:     filepath.Join(home, "data"),
			Root:           filepath.Join(home, "base", "s"),
			BaseRoot:       filepath.Join(home, "base"),
			Session:        "s",
			Me:             "agy",
			RootID:         "v1:test:1:1",
			BaseRootID:     "v1:test:1:0",
		}
		next := old
		next.ConversationID = "ffffffff-ffff-4fff-8fff-ffffffffffff"

		if err := AgyPublishBinding(old); err != nil {
			t.Fatalf("AgyPublishBinding(old): %v", err)
		}
		store, err := openStoreDir(agyLayout, false)
		if err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(store, "current", currentMarkerKey(old.Root, old.RootID, old.Me)+".json")
		oldMarker, err := os.ReadFile(marker)
		if err != nil {
			t.Fatal(err)
		}
		if err := AgyPublishBinding(next); err != nil {
			t.Fatalf("AgyPublishBinding(next): %v", err)
		}
		// Reconstruct the committed prefix right after next's record write.
		matches, err := filepath.Glob(filepath.Join(store, "bindings", "*-"+next.ConversationID+".json"))
		if err != nil || len(matches) != 1 {
			t.Fatalf("events %v, err %v", matches, err)
		}
		if err := os.Remove(matches[0]); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(marker, oldMarker, 0o600); err != nil {
			t.Fatal(err)
		}

		if err := AgyPublishBinding(next); err != nil {
			t.Fatalf("AgyPublishBinding(next retry): %v", err)
		}
		var got agyCurrentBinding
		if err := readAgyCurrentBinding(store, next.Root, next.RootID, next.Me, &got); err != nil {
			t.Fatal(err)
		}
		if got.ConversationID != next.ConversationID || got.EventFile == "" {
			t.Fatalf("current after rotation retry = %+v, want %s with event_file", got, next.ConversationID)
		}
		bs, err := AgyBindings()
		if err != nil {
			t.Fatal(err)
		}
		byID := map[string]AgyBinding{}
		for _, b := range bs {
			byID[b.ConversationID] = b
		}
		if b := byID[next.ConversationID]; b.Uncertain || b.Bound.IsZero() || !b.Revoked.IsZero() {
			t.Fatalf("recovered next binding = %+v, want ready", b)
		}
		if a := byID[old.ConversationID]; a.Uncertain || a.Revoked.IsZero() {
			t.Fatalf("superseded old binding = %+v, want revoked", a)
		}
	})
}
