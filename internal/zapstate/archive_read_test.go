package zapstate

import (
	"bytes"
	"reflect"
	"testing"
)

// rosterArchive writes a minimal valid archive: one base root and a single
// roster entry. It returns the manifest, the roster bytes, and the archive.
func rosterArchive(t *testing.T) (*Manifest, []byte, []byte) {
	t.Helper()
	roster := []byte(`{"version":1,"created_utc":"2026-01-02T03:04:05Z","agents":["alice"]}`)
	entry, err := Classify(Root{Key: "base", Namespace: "ns", Mailboxes: []string{"alice"}}, "meta/config.json", roster)
	if err != nil {
		t.Fatal(err)
	}
	m := &Manifest{Schema: Schema, Env: "proj", Incarnation: "0123456789abcdef0123456789abcdef",
		Roots:   []Root{{Key: "base", Namespace: "ns", Mailboxes: []string{"alice"}}},
		Entries: []Entry{entry}}
	var buf bytes.Buffer
	if _, err := Write(&buf, m, func(e Entry) ([]byte, error) {
		if e.Path != "meta/config.json" {
			t.Fatalf("unexpected entry %q", e.Path)
		}
		return roster, nil
	}); err != nil {
		t.Fatal(err)
	}
	return m, roster, buf.Bytes()
}

func TestReadReturnsManifestDigestAndEntryBytes(t *testing.T) {
	want, roster, archive := rosterArchive(t)
	var visited []Entry
	got, digest, err := Read(bytes.NewReader(archive), func(e Entry, data []byte) error {
		visited = append(visited, e)
		if e.Path == "meta/config.json" && !bytes.Equal(data, roster) {
			t.Errorf("visit saw %d bytes, want the roster bytes", len(data))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("manifest mismatch:\n got %+v\nwant %+v", got, want)
	}
	if len(visited) != 1 || visited[0].Path != "meta/config.json" {
		t.Fatalf("visit called for %v, want the single roster entry", visited)
	}
	// A nil visitor must match Verify's digest.
	verifyDigest, err := Verify(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if digest != verifyDigest {
		t.Fatalf("read digest %q != verify digest %q", digest, verifyDigest)
	}
}

func TestReadDigestMismatchDiscardsVisited(t *testing.T) {
	_, _, archive := rosterArchive(t)
	// Corrupt one byte inside the blob region so a digest/classify check fails.
	corrupt := append([]byte(nil), archive...)
	corrupt[len(corrupt)-1] ^= 0xff
	visited := 0
	_, _, err := Read(bytes.NewReader(corrupt), func(Entry, []byte) error {
		visited++
		return nil
	})
	if err == nil {
		t.Fatal("corrupt archive must be refused")
	}
	// Whatever was visited is provisional; the caller discards it. This test
	// only asserts the refusal, which is the contract the destination relies on.
	t.Logf("visited %d provisional entries before refusal (discarded by caller)", visited)
}
