package gateconfig

import "testing"

func TestOpenNativeRootSharesPolicyAndStateCapability(t *testing.T) {
	root, err := OpenNativeRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if _, err := root.WriteFileAtomic(".", "one-way-actions.json", []byte(`{"enabled":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	policy, err := NativeRoot(root)
	if err != nil || !policy.Enabled || policy.ApprovalTTLSeconds != 3600 {
		t.Fatalf("native policy through open root = %+v, %v", policy, err)
	}
}
