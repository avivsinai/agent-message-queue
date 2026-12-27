//go:build darwin || linux

package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/followup"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/receipt"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
)

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func put(t *testing.T, name string, data []byte) {
	t.Helper()
	mustOK(t, os.MkdirAll(filepath.Dir(name), 0700))
	mustOK(t, os.WriteFile(name, data, 0600))
}
func encoded(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	mustOK(t, err)
	return data
}
func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	mustOK(t, filepath.WalkDir(root, func(name string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			files[name] = "/"
			return nil
		}
		b, err := os.ReadFile(name)
		files[name] = string(b)
		return err
	}))
	return files
}
func slot(t *testing.T, seed func(string)) (string, string) {
	t.Helper()
	base, control := t.TempDir(), filepath.Join(t.TempDir(), "control")
	mustOK(t, fsq.EnsureRootDirs(base))
	if seed != nil {
		seed(base)
	}
	mustOK(t, zapgate.SlotAdd(base, control, filepath.Base(base), "local"))
	mustOK(t, zapgate.Pause(base))
	return base, control
}
func sample(t *testing.T) (string, string) {
	t.Helper()
	base, _ := slot(t, func(b string) {
		mustOK(t, fsq.EnsureAgentDirs(b, "alice"))
		msg, err := (format.Message{Header: format.Header{ID: "x", From: "alice", To: []string{"bob"}, Thread: "test"}, Body: "inert"}).Marshal()
		mustOK(t, err)
		put(t, b+"/agents/alice/outbox/sent/x.md", msg)
	})
	file := t.TempDir() + "/snapshot.tar"
	res, err := offline("export", base, file, "")
	mustOK(t, err)
	return file, res.Digest
}

// Defect hunt #2606: owner evidence parked by a capture conflict blocked export.
func TestOfflineExportRetainsParkedOwnerCaptureConflict(t *testing.T) {
	t.Run("single", func(t *testing.T) {
		testOfflineExportRetainsParkedOwnerCaptureConflict(t, false)
	})
	t.Run("repeated", func(t *testing.T) {
		testOfflineExportRetainsParkedOwnerCaptureConflict(t, true)
	})
}

func testOfflineExportRetainsParkedOwnerCaptureConflict(t *testing.T, repeated bool) {
	var parkedPath string
	base, _ := slot(t, func(base string) {
		identity, err := fsq.SnapshotDeliveryRoot(base)
		mustOK(t, err)
		root, err := fsq.OpenDeliveryRoot(base, identity)
		mustOK(t, err)
		defer func() { _ = root.Close() }()
		mustOK(t, root.EnsureAgentDirs("user"))
		cfg := instruction.CaptureConfig{Schema: instruction.CaptureSchema, Enabled: true,
			Seat: "lead", RootNamespace: base, Harness: "claude", NativeSession: "session-1",
			TargetID: "cc-lead", Instance: "instance-1", MaxRecords: instruction.DefaultMaxRecords,
			MaxAgeSeconds: int64(instruction.DefaultMaxAge / time.Second)}
		mustOK(t, instruction.WriteCaptureConfig(root, cfg))
		cleanup, err := root.OpenLockFile("agents/user", fsq.OwnerEvidenceCleanupLock, 0o600)
		mustOK(t, err)
		defer func() { _ = cleanup.Close() }()
		locked, err := lock.TryLock(cleanup)
		mustOK(t, err)
		if !locked {
			t.Fatal("cleanup lock unexpectedly busy")
		}
		input := instruction.TerminalInput{Harness: "claude", NativeSession: "session-1", Seat: "lead",
			TargetID: "cc-lead", Instance: "instance-1", EventID: "staged-conflict-parked",
			Interactive: true, ObservedAt: time.Now().Add(-time.Minute), Words: "original owner words"}
		input.SourceBodySHA256 = instruction.Digest(input.Words)
		for i, words := range []string{input.Words, "conflicting staged owner words"} {
			input.ObservedAt = input.ObservedAt.Add(time.Duration(i) * time.Second)
			input.Words = words
			input.SourceBodySHA256 = instruction.Digest(words)
			result, err := instruction.CaptureTerminal(root, input)
			mustOK(t, err)
			if result.Reason != "capture_staged" {
				t.Fatalf("capture reason = %q, want staged", result.Reason)
			}
		}
		mustOK(t, lock.Unlock(cleanup))
		mustOK(t, instruction.WithOwnerEvidenceLock(root, func() error { return nil }))
		if count, err := instruction.CountPruneConflicts(root); err != nil || count != 1 {
			t.Fatalf("production parked conflicts = %d, %v", count, err)
		}
		entries, err := root.ReadDir("agents/user/outbox/sent")
		mustOK(t, err)
		for _, entry := range entries {
			if strings.Contains(entry.Name(), ".conflict-") {
				parkedPath = "agents/user/outbox/sent/" + entry.Name()
			}
		}
		if repeated {
			// The retention recovery conflict rename appends another suffix.
			nestedPath := parkedPath + ".conflict-0123456789abcdef"
			mustOK(t, root.RenameNoReplace(parkedPath, nestedPath))
			parkedPath = nestedPath
		}
	})
	archive := filepath.Join(t.TempDir(), "snapshot.tar")
	if _, err := offline("export", base, archive, ""); err != nil {
		t.Fatalf("export retained owner evidence: %v", err)
	}
	input, err := os.Open(archive)
	mustOK(t, err)
	defer func() { _ = input.Close() }()
	seen := false
	r := tar.NewReader(input)
	for {
		header, err := r.Next()
		if err == io.EOF {
			break
		}
		mustOK(t, err)
		data, err := io.ReadAll(r)
		mustOK(t, err)
		if header.Name == "manifest.json" {
			var manifest zapstate.Manifest
			mustOK(t, json.Unmarshal(data, &manifest))
			for _, entry := range manifest.Entries {
				if entry.Path == parkedPath {
					seen = entry.Origin != nil && entry.Origin.ID == "staged-conflict-parked"
				}
			}
		}
	}
	if parkedPath == "" || !seen {
		t.Fatalf("retained conflict missing or changed in archive: %q", parkedPath)
	}
}

func TestOfflineExport(t *testing.T) {
	msg, err := (format.Message{Header: format.Header{ID: "one", From: "alice", To: []string{"bob"}, Thread: "work/test", Context: map[string]any{"owner_input": map[string]any{"source": map[string]string{"root_namespace": "original"}}}}, Body: "untouched"}).Marshal()
	mustOK(t, err)
	timer, err := followup.New("one", "bob", "work/test", "", "todo", time.Unix(100, 0), time.Minute)
	mustOK(t, err)
	want := map[string][]byte{
		"meta/config.json":                                   []byte(`{"version":1,"created_utc":"2026-01-01T00:00:00Z","agents":["alice"]}`),
		"agents/alice/outbox/sent/one.md":                    msg,
		"agents/alice/follow-ups/one.json":                   encoded(t, timer),
		"child/agents/bob/inbox/cur/one.md":                  msg,
		"child/agents/bob/receipts/other__bob__drained.json": encoded(t, receipt.New("other", "work/test", "alice", "bob", "drained", "")),
		"child/agents/bob/dlq/new/dead.md":                   []byte("---\n" + `{"schema":"amq/dlq/v1","id":"dead","original_file":"bad.md","failure_reason":"invalid","failure_time":"2026-01-01T00:00:00Z","source_dir":"new"}` + "\n---\nbad"),
	}
	host, err := xferv3.ParseHost("local-peer")
	mustOK(t, err)
	peer, err := xferv3.NewPeer(host, nil, [32]byte{0xab})
	mustOK(t, err)
	base, control := slot(t, func(b string) {
		mustOK(t, xferv3.StorePeer(b, peer))
		// Release review found that an empty peer pair lock blocked export.
		put(t, b+"/bridge/exchange/local-peer.lock", nil)
		put(t, b+"/bridge/pairing/local-peer.lock", nil)
		mustOK(t, fsq.EnsureRootDirs(b+"/child"))
		mustOK(t, fsq.EnsureAgentDirs(b+"/child", "empty"))
		for name, data := range want {
			put(t, b+"/"+name, data)
		}
		put(t, b+"/agents/local/presence.json", []byte(`{"schema":1,"handle":"local","note":"SENTINEL"}`))
		put(t, b+"/agents/local/.presence.lock", nil)
		// AMQ Remote state belongs to this computer.
		put(t, b+"/extensions/remote/keys/session-1/body.key", []byte("SENTINEL"))
		put(t, b+"/child/extensions/remote/manifest.json", []byte("SENTINEL"))
		put(t, b+"/child/agents/bob/extensions/remote/replies/2026-12-24T07:49:18.535Z_reply_1.json", []byte(`{"data":"SENTINEL","sent":true}`))
		// #2448 review: the root reply lock is host-local and must not block export.
		put(t, b+"/meta/reply.lock", nil)
		// A real session creation left this empty lock and blocked checkpoint export.
		put(t, b+"/meta/launch/create-0123456789abcdef01234567.lock", nil)
	})
	// macOS CI exposes the physical /private/var temp directory through /var.
	physicalBase, err := filepath.EvalSymlinks(base)
	mustOK(t, err)
	before := tree(t, base)
	// Exercise the directory alias seen on macOS CI even on Linux.
	alias := filepath.Join(t.TempDir(), "alias")
	mustOK(t, os.Symlink(t.TempDir(), alias))
	file := filepath.Join(alias, "export.tar")
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() {
		<-ready
		f, err := os.Open(control + "/control.lock")
		if err == nil {
			defer func() { _ = f.Close() }()
			var acquired bool
			acquired, err = lock.TryLock(f)
			if acquired {
				err = zapgate.ErrClosed
			}
		}
		done <- err
	}()
	mustOK(t, zapgate.WithClosedFamily(base, func(b, c *fsq.DeliveryRoot, m zapgate.Marker, g zapgate.Gate, s *zapgate.Stage) error {
		close(ready)
		if err := <-done; err != nil {
			return err
		}
		manifest, err := familyManifest(b, m, false)
		if err != nil {
			return err
		}
		physical, err := outside(b, c, file)
		if err != nil {
			return err
		}
		_, err = exportRoot(b, c, m, manifest, physical)
		return err
	}))
	raw, err := os.ReadFile(file)
	mustOK(t, err)
	if bytes.Contains(raw, []byte("SENTINEL")) || bytes.Contains(raw, []byte("local-peer")) || !reflect.DeepEqual(tree(t, base), before) {
		t.Fatal("local state leaked or source changed")
	}
	r := tar.NewReader(bytes.NewReader(raw))
	_, err = r.Next()
	mustOK(t, err)
	var manifest zapstate.Manifest
	mustOK(t, json.NewDecoder(r).Decode(&manifest))
	if len(manifest.Entries) != len(want) || len(manifest.Roots) != 2 || strings.Join(manifest.Roots[0].Mailboxes, ",") != "alice" || strings.Join(manifest.Roots[1].Mailboxes, ",") != "bob,empty" {
		t.Fatalf("membership %+v", manifest.Roots)
	}
	blobs := map[string][]byte{}
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		mustOK(t, err)
		data, err := io.ReadAll(r)
		mustOK(t, err)
		blobs[h.Name] = data
	}
	for _, e := range manifest.Entries {
		if strings.HasPrefix(e.Path, "bridge/peers") {
			t.Fatalf("local peer pin exported: %+v", e)
		}
		name := e.Path
		if e.Root == "session/child" {
			name = "child/" + name
		}
		if !bytes.Equal(blobs["blobs/"+e.SHA256], want[name]) {
			t.Fatal(name)
		}
		if strings.HasSuffix(name, "one.md") && (e.Origin == nil || e.Origin.ID != "one" || e.Origin.From != "alice" || strings.Join(e.Origin.To, ",") != "bob" || e.Origin.Mailbox != strings.Split(e.Path, "/")[1] || e.Origin.Leaf != strings.Join(strings.Split(e.Path, "/")[2:4], "/") || e.Origin.Namespace != filepath.Join(physicalBase, strings.TrimSuffix(name, e.Path)) || e.Origin.CaptureNamespace != "original") {
			t.Errorf("origin %+v", e.Origin)
		}
		delete(want, name)
	}
	if len(want) != 0 {
		t.Fatal("missing", want)
	}
	mustOK(t, zapgate.Resume(base))
}

func TestOfflineImport(t *testing.T) {
	file, hash := sample(t)
	base, c := slot(t, nil)
	before := tree(t, base)
	raw, err := os.ReadFile(file)
	mustOK(t, err)
	corrupt := bytes.Replace(raw, []byte("inert"), []byte("other"), 1)
	put(t, file+".bad", corrupt)
	if _, err := offline("import", base, file+".bad", ""); err == nil {
		t.Fatal("corrupt blob accepted")
	}
	if _, err := os.Stat(c + "/offline.json"); !os.IsNotExist(err) {
		t.Fatal("corrupt stage")
	}
	for range 2 {
		result, err := offline("import", base, file, "")
		mustOK(t, err)
		if result.Digest != hash || result.State != "complete" {
			t.Fatal(result)
		}
	}
	g, m, err := zapgate.Status(base)
	mustOK(t, err)
	s, err := zapgate.ReadStage(m, g)
	mustOK(t, err)
	copy, err := os.ReadFile(c + "/offline.tar")
	mustOK(t, err)
	if g.Reason != "staged" || s == nil || s.Digest != hash || !bytes.Equal(raw, copy) || !reflect.DeepEqual(tree(t, base), before) || zapgate.Resume(base) == nil {
		t.Fatal("invalid offline state")
	}
}

func TestOfflineDiscardAndReplay(t *testing.T) {
	file, hash := sample(t)
	base, c := slot(t, nil)
	g, m, err := zapgate.Status(base)
	mustOK(t, err)
	s := zapgate.Stage{Env: m.Env, Incarnation: m.Incarnation, Digest: hash, State: zapgate.Importing}
	put(t, c+"/offline.json", encoded(t, s))
	if zapgate.Resume(base) == nil {
		t.Fatal("resumed during import")
	}
	_, err = offline("import", base, file, "")
	mustOK(t, err)
	before := tree(t, c)
	if _, err := offline("discard", base, "", strings.Repeat("0", 64)); err == nil || !reflect.DeepEqual(before, tree(t, c)) {
		t.Fatal("wrong digest")
	}
	_, err = offline("discard", base, "", hash)
	mustOK(t, err)
	if _, err := os.Stat(c + "/offline.tar"); !os.IsNotExist(err) {
		t.Fatal("stage remains")
	}
	s.State = zapgate.Discarding
	put(t, c+"/offline.json", encoded(t, s))
	g.Reason = zapgate.ReasonStaged
	mustOK(t, zapgate.WriteGate(c, g))
	_, err = offline("discard", base, "", hash)
	mustOK(t, err)
	mustOK(t, zapgate.Resume(base))
}

func TestOfflineRefusals(t *testing.T) {
	const lockCopy = "agents/alice/.wake.lock.quarantined.20261202T155128.170318000Z"
	const pendingCommand = "s1/extensions/remote/sender/local__11111111-1111-4111-8111-111111111111.json"
	// Regression: agent-message-queue-usb0. These refusals named no step, or
	// one that does not work for the wake of a terminal.
	remedies := map[string]string{
		"agents/alice/.wake.prepared": "restart the computer and move this file out of the queue folder; if not, open the seat again, exit it, then run amq doctor --root '",
		// Regression: agent-message-queue-e4g4. An earlier doctor left this file and no step was named.
		"agents/alice/.wake.repair-floor": "restart the computer and move this file out of the queue folder; if not, open the seat again, exit it, then run amq doctor --root '",
		lockCopy:                          "run amq cleanup --wake-quarantine-older-than 1s --root '",
		"agents/alice/.wake.dialog":       "run amq wake dialog --me alice --root '",
		"extensions/other-tool/x":         "move it out of the queue folder",
		"other-tool/x":                    "move it out of the queue folder",
		"notes.txt":                       "move it out of the queue folder",
		"s1/.DS_Store":                    "move it out of the queue folder",
		pendingCommand:                    "; then: this command was not sent to its session; run amq-remote up --root '",
	}
	for _, tc := range []struct{ name, content string }{
		{"meta/config.json", `{"agents":[],"one_way_actions":{}}`},
		{"meta/launch/journal.json", "{}"},
		{"meta/removing/x", "x"},
		{"extensions/dispatch/pull/x", "x"},
		{"extensions/amq-team/record", "x"},
		{"extensions/board/decisions/x", "x"},
		{"extensions/chat-watch/config.json", "{}"},
		{"agents/alice/remote-files/x", "x"},
		{"bridge/outbox/x", "x"},
		{"extensions/remote/requests/x", "x"},
		{pendingCommand, `{"state":"pending"}`},
		{"agents/alice/.wake.lock", "x"},
		{"agents/alice/receipts-pending/x", "x"},
		{"agents/alice/receipts/" + fsq.NotificationJournal, "{}"},
		{"agents/alice/inbox/tmp/x", "x"},
		{"agents/alice/dlq/new/bad.md", "x"},
		{"agents/alice/unknown", "x"},
		// Regression: agent-message-queue-usb0. The path must name the session.
		{"s1/agents/alice/extensions/other-tool/x", "x"},
		{"extensions/other-tool/x", "x"},
		{"other-tool/x", "x"},
		{"notes.txt", "x"},
		// Regression: agent-message-queue-xn04. This path named no step.
		{"s1/.DS_Store", "x"},
		{"agents/alice/.wake.prepared", `{"schema":1,"generation":"g1"}`},
		{"agents/alice/.wake.repair-floor", `{"schema":1}`},
		{lockCopy, `{"pid":`},
		{"agents/alice/.wake.dialog", `{"opened_at":"2026-12-23T15:00:00Z"}`},
		{"agents/alice/.git", "gitdir: elsewhere"},
		{"open", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, _ := slot(t, func(b string) {
				if strings.HasPrefix(tc.name, "s1/") {
					mustOK(t, fsq.EnsureAgentDirs(b+"/s1", "alice"))
				}
				if tc.name != "open" {
					put(t, b+"/"+tc.name, []byte(tc.content))
				}
			})
			if tc.name == "open" {
				mustOK(t, zapgate.Resume(b))
			}
			before := tree(t, b)
			file := t.TempDir() + "/out"
			_, err := offline("export", b, file, "")
			want := tc.name
			if tc.name == "open" {
				want = "pause the family"
			} else if strings.Contains(tc.name, "/decisions/") || strings.Contains(tc.name, "/requests/") || strings.Contains(tc.name, "other-tool/") {
				want = filepath.Dir(tc.name)
			} else if tc.name == "notes.txt" || tc.name == "s1/.DS_Store" {
				want = "/" + tc.name + "\"" // The complete path.
			}
			if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), remedies[tc.name]) || !reflect.DeepEqual(before, tree(t, b)) {
				t.Fatalf("export refusal: %v", err)
			}
			if _, err := os.Stat(file); !os.IsNotExist(err) {
				t.Fatal("published on refusal")
			}
		})
	}
}

// Regression: agent-message-queue-xn04. An apostrophe in the path was escaped
// twice, so the printed command failed, and the paused queue refused it anyway.
func TestOfflineRefusalPrintsUsableCommands(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	base := filepath.Join(dir, "it's mine")
	mustOK(t, fsq.EnsureRootDirs(base))
	put(t, base+"/agents/alice/.wake.lock", []byte("x"))
	mustOK(t, zapgate.SlotAdd(base, filepath.Join(t.TempDir(), "control"), "demo", "local"))
	mustOK(t, zapgate.Pause(base))
	_, err = offline("export", base, t.TempDir()+"/out", "")
	resume := "first run amq-zap resume --root " + hookfile.ShellQuote(base) + ";"
	doctor := "run amq doctor --root " + hookfile.ShellQuote(base) + " --fix-wake-locks"
	if err == nil || !strings.Contains(err.Error(), resume) || !strings.Contains(err.Error(), doctor) {
		t.Fatalf("export refusal: %v", err)
	}
}

// Review of #2413 found that aliases and conflicting metadata could let an
// export change the slot, and no-stage discard rejected ordinary source mail.
func TestOfflineReviewRefusals(t *testing.T) {
	t.Run("control alias", func(t *testing.T) {
		b, c := slot(t, nil)
		alias := filepath.Join(filepath.Dir(c), "CONTROL")
		if _, err := os.Stat(alias); os.IsNotExist(err) {
			t.Skip("case-sensitive volume")
		}
		name := filepath.Join(alias, zapgate.StageFile)
		if _, err := offline("export", b, name, ""); err == nil {
			t.Fatal("exported into control directory")
		}
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Fatal("stage created")
		}
	})
	t.Run("gate", func(t *testing.T) {
		b, c := slot(t, nil)
		gate := filepath.Join(c, zapgate.GateName)
		raw, err := os.ReadFile(gate)
		mustOK(t, err)
		put(t, gate, append([]byte(`{"reason":"transfer",`), raw[1:]...))
		if _, err := offline("export", b, t.TempDir()+"/out", ""); err == nil {
			t.Fatal("ambiguous gate accepted")
		}
	})
	t.Run("retry evidence", func(t *testing.T) {
		b, _ := slot(t, func(b string) {
			put(t, b+"/agents/a/dlq/new/x.md", []byte("---\n"+`{"schema":"amq/dlq/v1","id":"x","original_file":"bad.md","failure_reason":"invalid","failure_time":"2026-01-01T00:00:00Z","source_dir":"new","retry_count":1,"retry_pending":true,"retry_pending":false,"retry_state":"ready"}`+"\n---\nbad"))
		})
		if _, err := offline("export", b, t.TempDir()+"/out", ""); err == nil {
			t.Fatal("conflicting retry evidence accepted")
		}
	})
	t.Run("no stage on populated source", func(t *testing.T) {
		b, _ := slot(t, func(b string) {
			put(t, b+"/meta/config.json", []byte(`{"version":1,"created_utc":"2026-01-01T00:00:00Z","agents":["a"]}`))
		})
		before := tree(t, b)
		result, err := offline("discard", b, "", strings.Repeat("0", 64))
		mustOK(t, err)
		if result.State != "no-stage" || !reflect.DeepEqual(before, tree(t, b)) {
			t.Fatal("expected no change")
		}
	})
}
