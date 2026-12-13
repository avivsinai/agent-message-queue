package zapstate

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
)

// Write streams one bounded record at a time. The same encoder defines the
// canonical tar headers, padding and end marker checked on import.
func Write(out io.Writer, m *Manifest, read func(Entry) ([]byte, error)) (string, error) {
	blobs, roots, err := m.index()
	if err != nil {
		return "", err
	}
	meta, err := json.Marshal(m)
	if err != nil || len(meta) > MaxMetadata {
		return "", errors.New("manifest exceeds limit")
	}
	w := tar.NewWriter(out)
	add := func(name string, data []byte) error {
		if err := w.WriteHeader(&tar.Header{Name: name, Size: int64(len(data)), Mode: 0600, Typeflag: tar.TypeReg, Format: tar.FormatUSTAR}); err != nil {
			return err
		}
		_, err := w.Write(data)
		return err
	}
	if err := add("manifest.json", meta); err != nil {
		return "", err
	}
	for _, hash := range slices.Sorted(maps.Keys(blobs)) {
		entries := blobs[hash]
		data, err := read(entries[0])
		if err != nil {
			return "", err
		}
		if err := checkBlob(entries, roots, data); err != nil {
			return "", err
		}
		if err := add("blobs/"+hash, data); err != nil {
			return "", err
		}
	}
	return digest(meta), w.Close()
}

var ErrInvalid = errors.New("INVALID_ARCHIVE: use a complete, unmodified offline export")

// Read walks one canonical archive and hands each entry's verified bytes to
// visit. It returns the parsed manifest and the archive digest only after the
// final end marker and full-stream hash check pass. Bytes given to visit are
// provisional: on any later refusal Read returns ErrInvalid (or the wrapped
// cause) and the caller must discard whatever visit staged. Read never uses a
// member name as a filesystem path and never buffers the whole archive.
func Read(input io.Reader, visit func(Entry, []byte) error) (*Manifest, string, error) {
	actual, expected := sha256.New(), sha256.New()
	stream := io.TeeReader(input, actual)
	r := tar.NewReader(stream)
	next := func(name string) ([]byte, error) {
		h, err := r.Next()
		if err != nil || h.Typeflag != tar.TypeReg || h.Name != name || h.Size < 0 || h.Size > MaxMetadata {
			return nil, ErrInvalid
		}
		return io.ReadAll(r)
	}
	meta, err := next("manifest.json")
	if err != nil {
		return nil, "", ErrInvalid
	}
	var m Manifest
	if json.Unmarshal(meta, &m) != nil {
		return nil, "", ErrInvalid
	}
	canonical, err := json.Marshal(m)
	if err != nil || !bytes.Equal(meta, canonical) {
		return nil, "", ErrInvalid
	}
	// Group entries by blob so each entry sharing a blob is visited once with
	// the same verified bytes. index() performs the same validation Write does.
	blobs, _, err := m.index()
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	hash, err := Write(expected, &m, func(e Entry) ([]byte, error) {
		data, err := next("blobs/" + e.SHA256)
		if err != nil {
			return nil, err
		}
		if visit != nil {
			for _, shared := range blobs[e.SHA256] {
				if err := visit(shared, data); err != nil {
					return nil, err
				}
			}
		}
		return data, nil
	})
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if _, err = r.Next(); err != io.EOF {
		return nil, "", ErrInvalid
	}
	var end [1]byte
	if n, err := stream.Read(end[:]); n != 0 || err != io.EOF || !bytes.Equal(expected.Sum(nil), actual.Sum(nil)) {
		return nil, "", ErrInvalid
	}
	return &m, hash, nil
}

// Verify never uses a member name as a filesystem path. Comparing the full
// canonical stream also rejects hidden extended headers and trailing payloads.
func Verify(input io.Reader) (string, error) {
	_, hash, err := Read(input, nil)
	return hash, err
}
