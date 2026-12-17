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
func Write(out io.Writer, m *Manifest, read func(Entry) ([]byte, error), classifiers ...Classifier) (string, error) {
	classify, err := archiveClassifier(classifiers)
	if err != nil {
		return "", err
	}
	return encode(out, m, read, nil, classify)
}

func archiveClassifier(classifiers []Classifier) (Classifier, error) {
	if len(classifiers) > 1 || len(classifiers) == 1 && classifiers[0] == nil {
		return nil, errors.New("invalid archive classifier")
	}
	if len(classifiers) == 1 {
		return classifiers[0], nil
	}
	return Classify, nil
}

// visitError marks a failure returned by the caller's visitor so Read can
// return it unchanged instead of wrapping it as invalid input.
type visitError struct{ err error }

func (v visitError) Error() string { return v.err.Error() }
func (v visitError) Unwrap() error { return v.err }

// encode is the single canonical encoder. When visit is non-nil it is invoked
// for every entry AFTER checkBlob has verified the blob against each entry
// sharing it, so visit never sees unverified bytes. A visit error stops the
// walk and is wrapped in visitError so it stays distinguishable from invalid
// input.
func encode(out io.Writer, m *Manifest, read func(Entry) ([]byte, error), visit func(Entry, []byte) error, classify Classifier) (string, error) {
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
		if err := checkBlob(entries, roots, data, classify); err != nil {
			return "", err
		}
		if visit != nil {
			for _, entry := range entries {
				if err := visit(entry, data); err != nil {
					return "", visitError{err}
				}
			}
		}
		if err := add("blobs/"+hash, data); err != nil {
			return "", err
		}
	}
	return digest(meta), w.Close()
}

var ErrInvalid = errors.New("INVALID_ARCHIVE: use a complete, unmodified offline export")

// Read walks one canonical archive and hands each entry's verified bytes to
// visit. visit runs only after checkBlob has verified a blob against every
// entry sharing it, so it never sees unverified bytes; even so its output is
// provisional until Read returns, because a later refusal (a subsequent blob,
// the end marker, or the full-stream hash) still fails the archive and the
// caller must then discard whatever visit staged. Read returns the parsed
// manifest and the archive digest only after that final check. A visit error
// is returned unchanged, distinguishable from ErrInvalid. Read never uses a
// member name as a filesystem path and never buffers the whole archive.
func Read(input io.Reader, visit func(Entry, []byte) error, classifiers ...Classifier) (*Manifest, string, error) {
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
	classify, err := archiveClassifier(classifiers)
	if err != nil {
		return nil, "", err
	}
	hash, err := encode(expected, &m, func(e Entry) ([]byte, error) { return next("blobs/" + e.SHA256) }, visit, classify)
	if err != nil {
		var ve visitError
		if errors.As(err, &ve) {
			// A visitor failure is not invalid input; surface it unchanged.
			return nil, "", ve.err
		}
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
func Verify(input io.Reader, classifiers ...Classifier) (string, error) {
	_, hash, err := Read(input, nil, classifiers...)
	return hash, err
}
