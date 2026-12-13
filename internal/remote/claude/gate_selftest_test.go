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

func TestGateHookSelfTestRejectsCompletionEventsWithoutWrites(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	var reservation bytes.Buffer
	if code := RunGateHook(home, strings.NewReader(gatePayload(cwd, "gh pr merge 42")), &reservation); code != 0 {
		t.Fatalf("reserve call: exit %d", code)
	}
	before := gateSelfTestTree(t, home)
	for _, event := range []string{gatePostHookType, gateFailureHookType} {
		t.Run(event, func(t *testing.T) {
			var output bytes.Buffer
			payload := gateCallPayload(cwd, "toolu_fixture", event, "gh pr merge 42")
			if code := RunGateHookSelfTest(home, strings.NewReader(payload), &output); code != 0 {
				t.Fatalf("self-test exit = %d", code)
			}
			if after := gateSelfTestTree(t, home); !reflect.DeepEqual(after, before) {
				t.Fatalf("completion self-test changed HOME: before=%v after=%v", before, after)
			}
			if _, decision, _ := gateResponse(t, output.String()); decision != "deny" {
				t.Fatalf("completion self-test = %q; want deny", output.String())
			}
		})
	}
}

func TestGateHookSelfTestRootPolicyRequiresQueueScope(t *testing.T) {
	home, root, cwd := t.TempDir(), t.TempDir(), t.TempDir()
	enableGateForTest(t, home)
	if err := os.Remove(filepath.Join(home, ".amq", "one-way-actions.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"one_way_actions":{"enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_ME", "")
	homeBefore, rootBefore := gateSelfTestTree(t, home), gateSelfTestTree(t, root)
	var output bytes.Buffer
	if code := RunGateHookSelfTest(home, strings.NewReader(gatePayload(cwd, "gh pr merge 42")), &output); code != 0 {
		t.Fatalf("self-test exit = %d", code)
	}
	if _, decision, _ := gateResponse(t, output.String()); decision != "deny" {
		t.Fatalf("root policy without queue scope = %q; want deny", output.String())
	}
	if after := gateSelfTestTree(t, home); !reflect.DeepEqual(after, homeBefore) {
		t.Fatalf("self-test changed HOME: before=%v after=%v", homeBefore, after)
	}
	if after := gateSelfTestTree(t, root); !reflect.DeepEqual(after, rootBefore) {
		t.Fatalf("self-test changed queue root: before=%v after=%v", rootBefore, after)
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
