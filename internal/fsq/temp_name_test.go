package fsq

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// Field failure on 24 December 2026: two chats started at the same moment and
// one "amq-remote pi bridge-path" failed with "file exists" on the other's
// staging file, because the name held only the clock. The bubble's clock
// stands still, so the other writer's file and each write share one instant.
func TestAtomicWritersAtTheSameInstantDoNotCollide(t *testing.T) {
	const name = "state.json"
	data := []byte("data")
	for writer, write := range map[string]func(r *DeliveryRoot, dir string) error{
		"WriteFileAtomicStream": func(r *DeliveryRoot, _ string) error {
			_, err := r.WriteFileAtomicStream(".", name, 0o600, func(w io.Writer) error {
				if _, err := r.WriteFileAtomic(".", name, []byte("second writer"), 0o600); err != nil {
					return fmt.Errorf("second writer: %w", err)
				}
				_, err := w.Write(data)
				return err
			})
			return err
		},
		"WriteFileAtomicFollowLinks": func(_ *DeliveryRoot, dir string) error {
			_, err := WriteFileAtomicFollowLinks(dir, name, data, 0o600)
			return err
		},
		"WriteStateFiles": func(_ *DeliveryRoot, dir string) error {
			return WriteStateFiles(dir, []StateFile{{Name: name, Data: data, Perm: 0o600}})
		},
		"WriteHeartbeatFile": func(r *DeliveryRoot, _ string) error {
			return r.WriteHeartbeatFile(".", name, data, 0o600)
		},
		"WriteFileWholeExclusive": func(r *DeliveryRoot, _ string) error {
			return r.WriteFileWholeExclusive(".", name, data, 0o600)
		},
	} {
		t.Run(writer, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			root := openDeliveryRootForTest(t, dir)
			synctest.Test(t, func(t *testing.T) {
				other := filepath.Join(dir, fmt.Sprintf(".%s.tmp-%d", name, time.Now().UnixNano()))
				if err := os.WriteFile(other, []byte("other writer"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := write(root, dir); err != nil {
					t.Fatalf("write beside another writer's staging file: %v", err)
				}
			})
			if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != string(data) {
				t.Fatalf("%s = %q, %v; want %q", name, got, err, data)
			}
		})
	}
}

// A longer staging name must not lower the length a final name can have: 230
// bytes is the longest that the clock-only staging name left room for.
func TestAtomicWriteOfALongFileName(t *testing.T) {
	name := strings.Repeat("n", 230)
	dir := t.TempDir()
	if _, err := WriteStateFile(dir, name, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if temp, err := AtomicTempName(name); err != nil || !IsAtomicWriteTempName(temp, name) {
		t.Fatalf("staging name %q of a long file name is not recognized (%v)", temp, err)
	}
}
