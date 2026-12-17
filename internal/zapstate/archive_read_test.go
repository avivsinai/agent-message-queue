package zapstate

import (
	"bytes"
	"errors"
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
	}, Classify); err != nil {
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
	}, Classify)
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
	verifyDigest, err := Verify(bytes.NewReader(archive), Classify)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if digest != verifyDigest {
		t.Fatalf("read digest %q != verify digest %q", digest, verifyDigest)
	}
}

func TestReadCorruptBlobIsNotVisited(t *testing.T) {
	_, roster, archive := rosterArchive(t)
	// Flip a byte inside the roster blob so checkBlob's digest/classify fails.
	at := bytes.Index(archive, roster)
	if at < 0 {
		t.Fatal("roster bytes not found in archive")
	}
	corrupt := append([]byte(nil), archive...)
	corrupt[at] ^= 0xff
	visited := 0
	_, _, err := Read(bytes.NewReader(corrupt), func(Entry, []byte) error {
		visited++
		return nil
	}, Classify)
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("corrupt blob: got %v, want ErrInvalid", err)
	}
	if visited != 0 {
		t.Fatalf("visit ran %d times on a corrupt blob; must run only after checkBlob", visited)
	}
}

func TestReadVisitorErrorIsNotInvalid(t *testing.T) {
	_, _, archive := rosterArchive(t)
	sentinel := errors.New("stage full")
	_, _, err := Read(bytes.NewReader(archive), func(Entry, []byte) error { return sentinel }, Classify)
	if !errors.Is(err, sentinel) {
		t.Fatalf("visitor error: got %v, want the sentinel unchanged", err)
	}
	if errors.Is(err, ErrInvalid) {
		t.Fatal("visitor error must not be wrapped as ErrInvalid")
	}
}
