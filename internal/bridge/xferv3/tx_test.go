package xferv3

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyAndConsumeBindsReceiptToItem(t *testing.T) {
	seed := bytes.Repeat([]byte{0x71}, 32)
	key := ed25519.NewKeyFromSeed(seed)
	receiver := mustHost(t, "box")
	sender := mustHost(t, "mac")
	var want ID
	var other ID
	copy(want.sum[:], bytes.Repeat([]byte{0x21}, 32))
	copy(other.sum[:], bytes.Repeat([]byte{0x22}, 32))
	dir := t.TempDir()
	path := filepath.Join(dir, want.String())
	if err := os.WriteFile(path, []byte("owed"), 0o600); err != nil {
		t.Fatal(err)
	}
	wrong, err := NewReceipt(receiver, sender, other)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := SignReceipt(key, wrong)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyAndConsume(path, key.Public().(ed25519.PublicKey), signed, receiver, sender, want); !errors.Is(err, ErrBadID) {
		t.Fatalf("mismatched receipt id: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("consumed on a mismatched receipt: %v", err)
	}
	right, err := NewReceipt(receiver, sender, want)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := SignReceipt(key, right)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyAndConsume(path, key.Public().(ed25519.PublicKey), ok, receiver, sender, want); err != nil {
		t.Fatalf("matching receipt: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("path remains: %v", err)
	}
}

func TestInspectionRejectsMalformedPendingEvidence(t *testing.T) {
	local, remote := newPeerHost(t, "local", "alice", bytes.Repeat([]byte{1}, 32)), newPeerHost(t, "remote", "bob", bytes.Repeat([]byte{2}, 32))
	pinPeers(t, &local, &remote)
	pinPeers(t, &remote, &local)
	writeOwed(t, local, remote, "malformed", "payload")
	items, err := ListTx(local.root, remote.host)
	if err != nil || len(items) != 1 {
		t.Fatalf("ListTx: %v, %+v", err, items)
	}
	path := items[0].Path
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), ".tmp-12345"), []byte("staging"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{".tmp-12345", ".tmp-1798117420615930000-96982-928cd35dbf13"} {
		if err := os.WriteFile(filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+suffix), []byte("staging"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ListTxMetadataForInspection(local.root, remote.host); err != nil {
		t.Fatalf("writer staging file blocked inspection: %v", err)
	}
	if _, _, err := readBundle(filepath.Join(filepath.Dir(path), "vanished")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("vanished bundle error = %v, want ENOENT", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func()
	}{
		{"malformed bundle", func() {
			if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"oversized bundle", func() {
			if err := os.Truncate(path, maxBundleBytes+1); err != nil {
				t.Fatal(err)
			}
		}},
		{"nonregular bundle", func() {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("missing", path); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.mutate()
			if _, err := ListTxMetadataForInspection(local.root, remote.host); err == nil {
				t.Fatal("malformed pending evidence was ignored")
			}
		})
	}
}
