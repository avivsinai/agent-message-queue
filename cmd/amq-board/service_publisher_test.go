package main

// Staff regression ttue item 6: service status reads the installed watch's
// publisher evidence from its own store, then shares one capability-aware
// notice with the ordinary text view. The test route is entirely synthetic;
// no real HOME, login unit or mailbox is used.

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/loginservice"
)

func TestServiceStatusShowsPublisherCapabilityNotice(t *testing.T) {
	dir := evalSymlinksFatal(t, t.TempDir())
	root := filepath.Join(dir, ".agent-mail")
	ctx := context.Background()
	// HOME is isolated before any amqhome identity file is created.
	previousDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previousDir) })
	t.Setenv("HOME", dir)
	t.Setenv("TMPDIR", filepath.Join(dir, "tmp"))
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("PATH", dir)
	t.Setenv("AMQ_NO_SELF_UPGRADE", "1")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	host, err := boardHostID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(root, identity, host)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.CommitState(ctx, board.Acquisition{ProjectID: initial.ProjectID, Input: board.Input{
		Now: initial.Input.Now, Version: "0.225.0", SelfRefresh: true,
		Results: []board.NamedResult{{Name: "amq", Result: board.Result{Status: board.StatusOK}}},
	}})
	if err != nil {
		t.Fatal(err)
	}

	exe := filepath.Join(dir, "amq-board")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\necho 0.226.0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldExe, oldRun, oldOut, oldVersion := serviceExecutable, loginservice.Run, loginservice.RunOutput, version
	t.Cleanup(func() {
		serviceExecutable, loginservice.Run, loginservice.RunOutput, version = oldExe, oldRun, oldOut, oldVersion
	})
	version = "0.226.0"
	serviceExecutable = func() (string, error) { return exe, nil }
	loginservice.RunOutput = func(string, ...string) (string, error) { return "\tstate = running\n\tpid = 73\n", nil }
	loginservice.Run = func(string, ...string) error { return nil }
	unit := boardServiceUnit(storeDigest(store.Dir))
	configureWatch(&unit, dir, exe, "sample", "", "", filepath.Join(store.Dir, "watch.log"))
	content, err := unit.Content()
	if err != nil {
		t.Fatal(err)
	}
	path, err := unit.Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}

	// The sole fixture command is the route record the installed session
	// would return. Service status must refuse a store mismatch, so this
	// precise pin is what lets its production resolver recover the store.
	route := boardContext{Root: root, RootID: identity, BaseRoot: root, BaseRootID: identity, Session: "sample", Project: dir, Me: "owner"}
	rawRoute, err := json.Marshal(route)
	if err != nil {
		t.Fatal(err)
	}
	amq := filepath.Join(dir, "amq")
	script := "#!/bin/sh\nif [ \"$1\" = env ] && [ \"$2\" = --json ]; then printf '%s\\n' '" + string(rawRoute) + "'; fi\n"
	if err := os.WriteFile(amq, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, jsonOut := range []bool{false, true} {
		if err := os.Chdir(dir); err != nil {
			t.Fatal(err)
		}
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout := os.Stdout
		os.Stdout = write
		code := runServiceStatus(jsonOut)
		os.Stdout = stdout
		_ = write.Close()
		output, err := io.ReadAll(read)
		_ = read.Close()
		if err != nil || code != 0 {
			t.Fatalf("status code=%d output err=%v: %s", code, err, output)
		}
		text := string(output)
		for _, part := range []string{"0.226.0", "0.225.0", "published by amq-board", "AMQ_NO_SELF_UPGRADE", "amq-board service install"} {
			if !strings.Contains(text, part) {
				t.Errorf("json=%v status omits %q: %s", jsonOut, part, text)
			}
		}
		wantNotice := "published by amq-board 0.225.0; installed is 0.226.0; self-refresh is off (AMQ_NO_SELF_UPGRADE); run amq-board service install to move to 0.226.0"
		if !strings.Contains(text, wantNotice) {
			t.Errorf("json=%v missing exact publisher notice %q: %s", jsonOut, wantNotice, text)
		}
		if !strings.Contains(text, "current") {
			t.Errorf("lost service state: %s", text)
		}
	}
}

func evalSymlinksFatal(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}
