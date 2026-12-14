package gateconfig

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
)

func TestRootAndNativeLoadEnabledPolicy(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, filepath.Join(root, "meta", "config.json"), `{"one_way_actions":{"enabled":true,"protected_branches":["main"]}}`)
	handle := openRoot(t, root)
	defer func() { _ = handle.Close() }()
	policy, err := Root(handle)
	if err != nil || !policy.Enabled || policy.UseDefaultRules != nil || len(policy.ProtectedBranches) != 1 {
		t.Fatalf("root policy = %+v, %v", policy, err)
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	writeConfig(t, filepath.Join(home, ".amq", "one-way-actions.json"), `{"enabled":true,"owned_push_urls":["https://example.invalid/seat/project.git"]}`)
	policy, err = Native()
	if err != nil || !policy.Enabled || len(policy.OwnedPushURLs) != 1 {
		t.Fatalf("native policy = %+v, %v", policy, err)
	}
}

func TestAbsentPolicyIsOff(t *testing.T) {
	root := t.TempDir()
	handle := openRoot(t, root)
	defer func() { _ = handle.Close() }()
	for _, policy := range []gate.Policy{mustRoot(t, handle), mustNative(t)} {
		if policy.Enabled {
			t.Fatal("missing policy enabled the gate")
		}
	}
}

func TestCorruptPolicyFailsRead(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, filepath.Join(root, "meta", "config.json"), "{bad json")
	handle := openRoot(t, root)
	defer func() { _ = handle.Close() }()
	if _, err := Root(handle); err == nil {
		t.Fatal("corrupt root policy was accepted")
	}
}

func openRoot(t *testing.T, path string) *fsq.DeliveryRoot {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	return handle
}

func writeConfig(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustRoot(t *testing.T, root *fsq.DeliveryRoot) gate.Policy {
	t.Helper()
	policy, err := Root(root)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func mustNative(t *testing.T) gate.Policy {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	policy, err := Native()
	if err != nil {
		t.Fatal(err)
	}
	return policy
}
