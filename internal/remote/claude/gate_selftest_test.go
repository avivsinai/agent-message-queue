package claude

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func gateSelfTestTree(t *testing.T, root string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			tree[rel] = "dir"
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		tree[rel] = string(data)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestGateHookSelfTestDoesNotWriteApprovalState(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	before := gateSelfTestTree(t, home)
	var output bytes.Buffer
	if code := RunGateHookSelfTest(home, strings.NewReader(gatePayload(cwd, "gh pr merge 42")), &output); code != 0 {
		t.Fatalf("self-test exit = %d", code)
	}
	event, decision, _ := gateResponse(t, output.String())
	if event != gateHookType || decision != "ask" {
		t.Fatalf("self-test response = %q, %q", event, decision)
	}
	if after := gateSelfTestTree(t, home); !reflect.DeepEqual(after, before) {
		t.Fatalf("self-test changed HOME: before=%v after=%v", before, after)
	}
	if requests := pendingGateRequests(t, home); len(requests) != 0 {
		t.Fatalf("self-test wrote approval requests: %+v", requests)
	}
}

func TestInstalledGateHookBinary(t *testing.T) {
	home := t.TempDir()
	if _, err := InstalledGateHookBinary(home); err == nil {
		t.Fatal("missing hook was not reported")
	}
	bin := filepath.Join(home, "amq-remote")
	if _, err := OptInGateHook(home, SettingsPath(home), bin); err != nil {
		t.Fatal(err)
	}
	got, err := InstalledGateHookBinary(home)
	if err != nil || got != bin {
		t.Fatalf("installed binary = %q, %v; want %q", got, err, bin)
	}
}
