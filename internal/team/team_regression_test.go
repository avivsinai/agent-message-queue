package team

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadAllValidatesEveryRecordField(t *testing.T) {
	// Each row protects an invariant a board consumer relies on. A failure
	// names the field in the report instead of silently dropping the record.
	tests := []struct {
		name   string
		mutate func(*Record)
		want   string
	}{
		{"schema", func(r *Record) { r.Schema++ }, "unsupported schema"},
		{"session", func(r *Record) { r.Session = "other" }, "session"},
		{"state", func(r *Record) { r.State = "starting" }, "state"},
		{"created format", func(r *Record) { r.CreatedUTC = "not-a-time" }, "creation time"},
		{"created offset", func(r *Record) { r.CreatedUTC = "2026-12-09T20:00:00+00:00" }, "canonical UTC"},
		{"created fraction", func(r *Record) { r.CreatedUTC = "2026-12-09T20:00:00.1Z" }, "canonical UTC"},
		{"digest missing", func(r *Record) { r.SubjectDigest = "" }, "launch subject"},
		{"digest shape", func(r *Record) { r.SubjectDigest = "sha256:wrong" }, "launch subject"},
		{"repo", func(r *Record) { r.Repo = "relative" }, "repo"},
		{"lead", func(r *Record) { r.Lead.Program = "" }, "seat 0"},
		{"coder", func(r *Record) { r.Coders = []Seat{{Handle: "alpha-1", Program: "pi", Worktree: r.Repo}} }, "seat 1"},
		{"program control", func(r *Record) { r.Lead.Program = "claude\x00" }, "seat 0"},
		{"path control", func(r *Record) { r.Lead.Worktree += "\n" }, "seat 0"},
		{"closed time missing", func(r *Record) { r.State = "closed" }, "closure time"},
		{"closed time offset", func(r *Record) {
			r.State = "closed"
			r.ClosedUTC = "2026-12-09T20:00:01+00:00"
		}, "canonical UTC"},
		{"open closure time", func(r *Record) { r.ClosedUTC = "2026-12-09T20:00:01Z" }, "closure time"},
		{"closure before creation", func(r *Record) {
			r.State, r.ClosedUTC = "closed", "2026-12-09T19:00:00Z"
		}, "precedes"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := initializedRoot(t)
			record := testRecord(root, "alpha")
			tc.mutate(&record)
			data, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(root, layerDir, "teams")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "alpha.json"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			listing, err := ReadAll(root)
			if err != nil || len(listing.Teams) != 0 || len(listing.Skipped) != 1 {
				t.Fatalf("ReadAll = %#v, %v", listing, err)
			}
			if !strings.Contains(listing.Skipped[0].Reason, tc.want) {
				t.Fatalf("skipped reason = %q, want %q", listing.Skipped[0].Reason, tc.want)
			}
		})
	}
}

func TestEnsureRecordPreservesInvalidExistingBytes(t *testing.T) {
	root := initializedRoot(t)
	dir := filepath.Join(root, layerDir, "teams")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "alpha.json")
	original := []byte("not JSON\n")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	record := testRecord(root, "alpha")
	if err := EnsureRecord(root, record); !errors.Is(err, ErrRecordUnreadable) {
		t.Fatalf("EnsureRecord error = %v, want ErrRecordUnreadable", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, original) {
		t.Fatalf("record = %q, %v", after, err)
	}
	record.CreatedUTC = "2026-12-09T20:00:01Z"
	if err := EnsureRecord(root, record); !errors.Is(err, ErrRecordUnreadable) {
		t.Fatalf("changed input error = %v, want ErrRecordUnreadable", err)
	}
}

func TestLayerSymlinksCannotReachMailbox(t *testing.T) {
	for _, level := range []struct{ name, target string }{
		{"extensions", "agents/bob"},
		{"extensions/amq-team", "../agents/bob"},
		{"extensions/amq-team/teams", "../../agents/bob"},
	} {
		t.Run(level.name, func(t *testing.T) {
			root := initializedRoot(t)
			mailbox := filepath.Join(root, "agents", "bob")
			if err := os.MkdirAll(mailbox, 0o700); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(root, filepath.FromSlash(level.name))
			if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.FromSlash(level.target), link); err != nil {
				t.Fatal(err)
			}
			if err := EnsureRecord(root, testRecord(root, "alpha")); err == nil {
				t.Fatal("EnsureRecord followed a symlink")
			}
			if _, err := ReadAll(root); err == nil {
				t.Fatal("ReadAll followed a symlink")
			}
			for _, name := range []string{"manifest.json", "lifecycle.lock", "alpha.json"} {
				if _, err := os.Lstat(filepath.Join(mailbox, name)); !os.IsNotExist(err) {
					t.Fatalf("untrusted target contains %s: %v", name, err)
				}
			}
		})
	}
}

func TestReadAllChecksFilenameAndBound(t *testing.T) {
	for _, tc := range []struct {
		name, filename string
		data           []byte
		want           string
	}{
		{"name mismatch", "wrong.json", nil, "file name"},
		{"oversized", "alpha.json", bytes.Repeat([]byte(" "), maxRecordBytes+1), "exceeds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := initializedRoot(t)
			dir := filepath.Join(root, layerDir, "teams")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			data := tc.data
			if data == nil {
				data, _ = json.Marshal(testRecord(root, "alpha"))
			}
			if err := os.WriteFile(filepath.Join(dir, tc.filename), data, 0o600); err != nil {
				t.Fatal(err)
			}
			listing, err := ReadAll(root)
			if err != nil || len(listing.Teams) != 0 || len(listing.Skipped) != 1 {
				t.Fatalf("listing = %#v, %v", listing, err)
			}
			if !strings.Contains(listing.Skipped[0].Reason, tc.want) {
				t.Fatalf("skipped = %#v, want %q", listing.Skipped, tc.want)
			}
			if len(tc.data) > maxRecordBytes {
				err := EnsureRecord(root, testRecord(root, "alpha"))
				if !errors.Is(err, ErrRecordUnreadable) {
					t.Fatalf("oversized existing record error = %v, want ErrRecordUnreadable", err)
				}
			}
		})
	}
}

func TestEnsureRecordPreservesPermissionErrors(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("permission checks require a non-root user")
	}
	root := initializedRoot(t)
	dir := filepath.Join(root, layerDir, "teams")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "alpha.json")
	data, err := json.Marshal(testRecord(root, "alpha"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
	err = EnsureRecord(root, testRecord(root, "alpha"))
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("error = %v, want fs.ErrPermission preserved", err)
	}
	if errors.Is(err, ErrRecordUnreadable) {
		t.Fatalf("permission failure was mislabeled as corrupt content: %v", err)
	}
}

func TestReadAllOnNewRootCreatesNothing(t *testing.T) {
	root := initializedRoot(t)
	listing, err := ReadAll(root)
	if err != nil || len(listing.Teams) != 0 || len(listing.Skipped) != 0 {
		t.Fatalf("listing = %#v, %v", listing, err)
	}
	if _, err := os.Lstat(filepath.Join(root, "extensions")); !os.IsNotExist(err) {
		t.Fatalf("read created extension directory: %v", err)
	}
}

func TestEnsureRecordRefusesSessionRoot(t *testing.T) {
	root := initializedRoot(t)
	session := filepath.Join(root, "alpha")
	if err := os.Mkdir(session, 0o700); err != nil {
		t.Fatal(err)
	}
	err := EnsureRecord(session, testRecord(root, "alpha"))
	if err == nil || !strings.Contains(err.Error(), session+" must be a base root, not a session root under "+root) {
		t.Fatalf("session-root error = %v", err)
	}
}

func TestEnsureRecordBoundBeforeDirectoryCreation(t *testing.T) {
	root := initializedRoot(t)
	record := testRecord(root, "alpha")
	record.Lead.Model = strings.Repeat("m", maxRecordBytes)
	if err := EnsureRecord(root, record); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("large record error = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "extensions")); !os.IsNotExist(err) {
		t.Fatalf("invalid input created directory: %v", err)
	}
}
