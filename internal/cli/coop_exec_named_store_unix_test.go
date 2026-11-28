//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCursorNamedStoreReaderFiltersCWDAndWindow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CURSOR_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	createdAt := strconv.FormatInt(start.UnixMilli(), 10)
	metaPath := filepath.Join(home, ".cursor", "chats", "workspace", "chat", "meta.json")
	if err := os.MkdirAll(filepath.Dir(metaPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metaPath, []byte(`{"title":"","createdAtMs":`+createdAt+`,"cwd":"`+cwd+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	candidate, err := (cursorNamedStoreReader{}).locate(cwd, start)
	if err != nil {
		t.Fatalf("locate Cursor candidate: %v", err)
	}
	if candidate.storePath != metaPath || candidate.name != "" {
		t.Fatalf("candidate = %#v", candidate)
	}
	if got, err := (cursorNamedStoreReader{}).readName(candidate); err != nil || got != "" {
		t.Fatalf("Cursor readback = %q, %v", got, err)
	}

	other := filepath.Join(home, ".cursor", "chats", "workspace", "other", "meta.json")
	if err := os.MkdirAll(filepath.Dir(other), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte(`{"title":"other","createdAtMs":`+createdAt+`,"cwd":"`+cwd+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (cursorNamedStoreReader{}).locate(cwd, start); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("multiple Cursor candidates error = %v", err)
	}
}

type fakeCoopNamedStoreReader struct {
	candidate coopNamedStoreCandidate
	locateErr error
	names     []string
	readCalls int
}

func (r *fakeCoopNamedStoreReader) locate(string, time.Time) (coopNamedStoreCandidate, error) {
	if r.locateErr != nil {
		return coopNamedStoreCandidate{}, r.locateErr
	}
	return r.candidate, nil
}

func (r *fakeCoopNamedStoreReader) readName(coopNamedStoreCandidate) (string, error) {
	r.readCalls++
	if len(r.names) == 0 {
		return "", nil
	}
	index := r.readCalls - 1
	if index >= len(r.names) {
		index = len(r.names) - 1
	}
	return r.names[index], nil
}

func TestRunCoopNamedTUISkipsNamedStoreAndConfirmsReadback(t *testing.T) {
	oldInject := coopNamedTTYInject
	oldTimeout := coopNamedTUIReadbackTimeout
	oldSleep := coopNamedReadbackSleep
	t.Cleanup(func() {
		coopNamedTTYInject = oldInject
		coopNamedTUIReadbackTimeout = oldTimeout
		coopNamedReadbackSleep = oldSleep
	})

	reader := &fakeCoopNamedStoreReader{candidate: coopNamedStoreCandidate{name: "existing"}}
	injections := 0
	coopNamedTTYInject = func(string, string, func() bool) error {
		injections++
		return nil
	}
	_, stderr, err := captureEnvOutput(t, func() error {
		return runCoopNamedTUI(reader, "feature/codex", "codex", "codex", "/tmp/project", time.Now(), nil, "")
	})
	if err != nil || injections != 0 || stderr != "" {
		t.Fatalf("named store skip: err=%v injections=%d stderr=%q", err, injections, stderr)
	}

	reader = &fakeCoopNamedStoreReader{candidate: coopNamedStoreCandidate{}, names: []string{"", "feature/codex"}}
	coopNamedTUIReadbackTimeout = time.Second
	coopNamedReadbackSleep = func(time.Duration) {}
	_, stderr, err = captureEnvOutput(t, func() error {
		return runCoopNamedTUI(reader, "feature/codex", "codex", "codex", "/tmp/project", time.Now(), nil, "")
	})
	if err != nil || injections != 1 || !strings.Contains(stderr, "named feature/codex") {
		t.Fatalf("readback success: err=%v injections=%d stderr=%q", err, injections, stderr)
	}
}

// W1 review (Pro finding 5): the Cursor namer checked the dialog marker
// once, then typed its command and, after the paste delay, Enter, which a
// dialog opened meanwhile would take. Each write and the Enter check again.
func TestCoopNamedSlashCommandStopsWhenADialogOpens(t *testing.T) {
	oldReady, oldInject := coopNamedTTYReady, tiocstiInject
	t.Cleanup(func() { coopNamedTTYReady, tiocstiInject = oldReady, oldInject })
	stubRawInjectSleep(t)
	coopNamedTTYReady = func() bool { return true }
	var written []string
	tiocstiInject = func(text string) error {
		written = append(written, text)
		return nil
	}
	checks := 0
	inputFree := func() bool {
		checks++
		return checks == 1
	}
	err := injectCoopNamedSlashCommand("s1/cur", "cursor", inputFree)
	if err == nil || len(written) != 1 || written[0] != "/rename s1/cur" {
		t.Fatalf("err = %v, written = %q; want the command typed and no Enter after the dialog opened", err, written)
	}
}

// One corrupt meta.json for another chat must not stop Cursor naming for this
// cwd's chat (audit 2026-11-10).
func TestCursorNamedStoreReaderSkipsCorruptMeta(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CURSOR_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	good := filepath.Join(home, ".cursor", "chats", "workspace", "good", "meta.json")
	bad := filepath.Join(home, ".cursor", "chats", "workspace", "bad", "meta.json")
	for path, body := range map[string]string{
		good: `{"title":"t","createdAtMs":` + strconv.FormatInt(start.UnixMilli(), 10) + `,"cwd":"` + cwd + `"}`,
		bad:  `{"title":`,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	candidate, err := (cursorNamedStoreReader{}).locate(cwd, start)
	if err != nil || candidate.storePath != good {
		t.Fatalf("locate = %#v, %v; want the valid chat", candidate, err)
	}
}

func TestCursorNamedStoreReaderUsesCursorConfigPrecedence(t *testing.T) {
	home, config, xdg := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	cwd, start := t.TempDir(), time.Now()
	homeChat := writeNamedStoreMeta(t, filepath.Join(home, ".cursor"), "home", cwd, "home", start)
	configChat := writeNamedStoreMeta(t, config, "override", cwd, "override", start)
	xdgChat := homeChat
	if runtime.GOOS == "linux" {
		xdgChat = writeNamedStoreMeta(t, filepath.Join(xdg, "cursor"), "xdg", cwd, "xdg", start)
	}
	for _, tc := range []struct{ name, config, xdg, want string }{
		{name: "explicit", config: config, xdg: xdg, want: configChat},
		{name: "missing explicit store does not fall back", config: filepath.Join(config, "absent"), xdg: xdg},
		{name: "xdg on Linux only", config: " ", xdg: xdg, want: xdgChat},
		{name: "home", want: homeChat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CURSOR_CONFIG_DIR", tc.config)
			t.Setenv("XDG_CONFIG_HOME", tc.xdg)
			got, err := (cursorNamedStoreReader{}).locate(cwd, start)
			if tc.want == "" {
				if err == nil || got.storePath != "" {
					t.Fatalf("locate = %q, %v; want missing store, not a candidate from another root", got.storePath, err)
				}
			} else if err != nil || got.storePath != tc.want {
				t.Fatalf("locate = %q, %v; want %q", got.storePath, err, tc.want)
			}
		})
	}
}

func writeNamedStoreMeta(t *testing.T, config, id, cwd, title string, createdAt time.Time) string {
	t.Helper()
	path := filepath.Join(config, "chats", "workspace", id, "meta.json")
	body, err := json.Marshal(map[string]any{
		"schemaVersion": 1, "createdAtMs": createdAt.UnixMilli(), "cwd": cwd,
		"title": title, "hasConversation": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type cursorNamedStoreAfterFirstLookup struct {
	cursorNamedStoreReader
	lookups int
	after   func()
}

func (r *cursorNamedStoreAfterFirstLookup) locate(cwd string, start time.Time) (coopNamedStoreCandidate, error) {
	candidate, err := r.cursorNamedStoreReader.locate(cwd, start)
	r.lookups++
	if r.lookups == 1 {
		r.after()
	}
	return candidate, err
}

func TestRunCoopNamedTUIDoesNotAdoptLateConcurrentCursorChat(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CURSOR_CONFIG_DIR", config)
	cwd, start := t.TempDir(), time.Now()
	writeNamedStoreMeta(t, config, "old", cwd, "", start.Add(-time.Minute))
	reader := &cursorNamedStoreAfterFirstLookup{after: func() {
		// A different Cursor process in this workspace writes its metadata
		// first. A retry must not claim its chat as the one we launched.
		writeNamedStoreMeta(t, config, "foreign", cwd, "", start)
	}}
	oldInject := coopNamedTTYInject
	t.Cleanup(func() { coopNamedTTYInject = oldInject })
	coopNamedTTYInject = func(string, string, func() bool) error {
		t.Fatal("typed after an unbound concurrent chat appeared")
		return nil
	}
	_, stderr, err := captureEnvOutput(t, func() error {
		return runCoopNamedTUI(reader, "session1/cursor", "cursor-agent", "cursor", cwd, start, nil, "")
	})
	if err != nil || reader.lookups != 1 || !strings.Contains(stderr, "no new Cursor chat store candidate") {
		t.Fatalf("named lookup: err=%v lookups=%d stderr=%q; want one scan and a manual reminder", err, reader.lookups, stderr)
	}
}

func TestRunCoopNamedTUIRefusesConcurrentCursorChatsInConfiguredStore(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CURSOR_CONFIG_DIR", config)
	cwd, start := t.TempDir(), time.Now()
	writeNamedStoreMeta(t, config, "foreign", cwd, "", start)
	writeNamedStoreMeta(t, config, "ours", cwd, "", start)
	oldInject := coopNamedTTYInject
	t.Cleanup(func() { coopNamedTTYInject = oldInject })
	coopNamedTTYInject = func(string, string, func() bool) error {
		t.Fatal("typed with two equally possible Cursor chats")
		return nil
	}
	_, stderr, err := captureEnvOutput(t, func() error {
		return runCoopNamedTUI(cursorNamedStoreReader{}, "session1/cursor", "cursor-agent", "cursor", cwd, start, nil, "")
	})
	if err != nil || !strings.Contains(stderr, "2 new Cursor chat store candidates are ambiguous") {
		t.Fatalf("named lookup: err=%v stderr=%q; want ambiguity and a manual reminder", err, stderr)
	}
}

// The observed defect (umee): a Cursor chat record can appear after the
// sidecar's single scan, so a seat launched with no candidate was never
// named. When coop exec created the chat itself, the CLI's own --resume
// writes the record for that exact id on a later poll, and the name is
// typed onto that file.
func TestRunCoopNamedTUIWithCreatedChatIDWaitsForTheRecordToAppear(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CURSOR_CONFIG_DIR", config)
	id := "b1dec7c2-b20d-47e7-81ee-5ae3142b62ee"
	path := filepath.Join(config, "chats", "workspace", id, "meta.json")

	oldInject, oldSleep, oldPolls, oldTimeout := coopNamedTTYInject, coopNamedReadbackSleep, cursorCreatedChatWaitPolls, coopNamedTUIReadbackTimeout
	t.Cleanup(func() {
		coopNamedTTYInject, coopNamedReadbackSleep, cursorCreatedChatWaitPolls, coopNamedTUIReadbackTimeout = oldInject, oldSleep, oldPolls, oldTimeout
	})
	coopNamedReadbackSleep = func(time.Duration) {}
	coopNamedTUIReadbackTimeout = time.Second
	cursorCreatedChatWaitPolls = 10
	injected := false
	coopNamedTTYInject = func(string, string, func() bool) error {
		injected = true
		return nil
	}
	// The record appears on the third poll, as the CLI's own startup writes it.
	polls := 0
	coopNamedReadbackSleep = func(time.Duration) {
		polls++
		if polls == 2 {
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Error(err)
				return
			}
			if err := os.WriteFile(path, []byte(`{"schemaVersion":1,"hasConversation":false,"title":"session1/cursor"}`), 0o600); err != nil {
				t.Error(err)
			}
		}
	}

	reader := &fakeCoopNamedStoreReader{names: []string{"", "session1/cursor"}}
	reader.locateErr = errors.New("the scan path must not run when an id is held")
	_, stderr, err := captureEnvOutput(t, func() error {
		return runCoopNamedTUI(reader, "session1/cursor", "cursor-agent", "cursor", "/tmp/project", time.Now(), nil, id)
	})
	if err != nil || !injected || !strings.Contains(stderr, "named session1/cursor") {
		t.Fatalf("created-chat wait: err=%v injected=%v stderr=%q", err, injected, stderr)
	}
}

func TestRunCoopNamedTUIWithCreatedChatIDWarnsWhenTheRecordNeverAppears(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CURSOR_CONFIG_DIR", config)
	id := "ea097e7b-a45a-4cc1-b6f6-3c6417234b7a"

	oldInject, oldSleep, oldPolls := coopNamedTTYInject, coopNamedReadbackSleep, cursorCreatedChatWaitPolls
	t.Cleanup(func() {
		coopNamedTTYInject, coopNamedReadbackSleep, cursorCreatedChatWaitPolls = oldInject, oldSleep, oldPolls
	})
	coopNamedReadbackSleep = func(time.Duration) {}
	cursorCreatedChatWaitPolls = 3
	coopNamedTTYInject = func(string, string, func() bool) error {
		t.Fatal("typed although the chat record never appeared")
		return nil
	}

	_, stderr, err := captureEnvOutput(t, func() error {
		return runCoopNamedTUI(&fakeCoopNamedStoreReader{}, "session1/cursor", "cursor-agent", "cursor", "/tmp/project", time.Now(), nil, id)
	})
	if err != nil || !strings.Contains(stderr, "Cursor did not open chat "+id+" (is a workspace trust prompt open?)") {
		t.Fatalf("never-appears: err=%v stderr=%q", err, stderr)
	}
}

// Regression (review of the first umee round, 2026-11-28): two directories
// carrying the same chat id ended the wait with the trust-prompt warning,
// the wrong reason. Nothing is typed and the warning names the ambiguity.
func TestRunCoopNamedTUIWithCreatedChatIDNamesTwoRecordsCarryingTheID(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CURSOR_CONFIG_DIR", config)
	id := "c3d4e5f6-a7b8-4c2d-9e1f-0a1b2c3d4e5f"
	for _, hash := range []string{"hash-one", "hash-two"} {
		path := filepath.Join(config, "chats", hash, id, "meta.json")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"schemaVersion":1,"hasConversation":false}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	oldInject, oldSleep, oldPolls := coopNamedTTYInject, coopNamedReadbackSleep, cursorCreatedChatWaitPolls
	t.Cleanup(func() {
		coopNamedTTYInject, coopNamedReadbackSleep, cursorCreatedChatWaitPolls = oldInject, oldSleep, oldPolls
	})
	coopNamedReadbackSleep = func(time.Duration) {}
	cursorCreatedChatWaitPolls = 2
	coopNamedTTYInject = func(string, string, func() bool) error {
		t.Fatal("typed although two chat records carry the id")
		return nil
	}

	_, stderr, err := captureEnvOutput(t, func() error {
		return runCoopNamedTUI(&fakeCoopNamedStoreReader{}, "session1/cursor", "cursor-agent", "cursor", "/tmp/project", time.Now(), nil, id)
	})
	if err != nil || !strings.Contains(stderr, "two Cursor chat records carry id "+id) {
		t.Fatalf("ambiguous id: err=%v stderr=%q", err, stderr)
	}
}

// The id path keeps the scan path's rule: a record that already carries a
// title is not typed over.
func TestRunCoopNamedTUIWithCreatedChatIDKeepsAnAlreadyTitledChat(t *testing.T) {
	config := t.TempDir()
	t.Setenv("CURSOR_CONFIG_DIR", config)
	id := "d4e5f6a7-b8c9-4d2e-8f1a-2b3c4d5e6f70"
	path := filepath.Join(config, "chats", "workspace", id, "meta.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schemaVersion":1,"hasConversation":false,"title":"my own title"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	oldInject, oldSleep := coopNamedTTYInject, coopNamedReadbackSleep
	t.Cleanup(func() { coopNamedTTYInject, coopNamedReadbackSleep = oldInject, oldSleep })
	coopNamedReadbackSleep = func(time.Duration) {}
	coopNamedTTYInject = func(string, string, func() bool) error {
		t.Fatal("typed although the chat record already has a title")
		return nil
	}

	_, stderr, err := captureEnvOutput(t, func() error {
		return runCoopNamedTUI(cursorNamedStoreReader{}, "session1/cursor", "cursor-agent", "cursor", "/tmp/project", time.Now(), nil, id)
	})
	if err != nil || stderr != "" {
		t.Fatalf("already-titled: err=%v stderr=%q; want a quiet return", err, stderr)
	}
}
