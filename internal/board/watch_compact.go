package board

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// watchBaseFile stages the same file as a full v3 publication. The returned
// size and hash include the terminating newline. The caller owns the staged
// file and must revalidate the previous publication before replacing the base.
func (s Store) watchBaseFile(ctx context.Context, state *Snapshot) (path string, contentHash [32]byte, size int64, err error) {
	if err = ctx.Err(); err != nil {
		return
	}
	if state == nil || state.watch == nil {
		return "", contentHash, 0, errors.New("missing compact board state")
	}
	if err = s.safeDirectory(); err != nil {
		return
	}
	dir, err := compactTempRoot(s.Dir)
	if err != nil {
		return
	}
	defer func() { _ = dir.Close() }()
	name, err := randomID(".snapshot.json.tmp-")
	if err != nil {
		return
	}
	file, err := dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer func() {
		if err != nil {
			_ = file.Close()
			_ = dir.Remove(name)
		}
	}()
	hash := sha256.New()
	w := compactBaseEncoder{
		ctx:   ctx,
		buf:   bufio.NewWriterSize(io.MultiWriter(file, hash), 64<<10),
		spans: make(map[string]watchSpan, len(state.watch.byKey)+len(state.Messages)),
	}
	w.encoder = json.NewEncoder(&w.value)
	source := compactBaseSource{path: filepath.Join(s.Dir, "snapshot.json")}
	defer source.close()
	w.writeBase(state, &source)
	if err = w.err; err != nil {
		return
	}
	if w.size > snapshotLimit {
		size = w.size
		err = errSnapshotBound
		return
	}
	if err = w.buf.Flush(); err != nil {
		return
	}
	if err = file.Sync(); err != nil {
		return
	}
	if err = file.Close(); err != nil {
		return
	}
	if err = ctx.Err(); err != nil {
		return
	}
	state.compactSpans = w.spans
	hash.Sum(contentHash[:0])
	return filepath.Join(s.Dir, name), contentHash, w.size, nil
}

// Bind temp creation and removal to the opened store directory, even if
// another process replaces its pathname while the file is being written.
func compactTempRoot(path string) (*os.Root, error) {
	parent, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = parent.Close() }()
	name := filepath.Base(path)
	seen, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !seen.IsDir() {
		return nil, errors.New("board directory missing or unsafe; recovery required")
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	info, err := dir.Stat(".")
	if err != nil || !os.SameFile(info, seen) {
		_ = dir.Close()
		if err != nil {
			return nil, err
		}
		return nil, errPublishedConcurrently
	}
	return dir, nil
}

// installWatchBase authenticates the staged bytes in the directory used for
// the rename. Sync the new base before removing the journal it replaces.
func (s Store) installWatchBase(prev document) error {
	dir, err := compactTempRoot(s.Dir)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	name := filepath.Base(prev.baseFile)
	info, err := dir.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != int64(prev.encodedSize)+1 {
		return errPublishedConcurrently
	}
	f, err := dir.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(opened, info) {
		return errPublishedConcurrently
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, snapshotLimit+1))
	if err != nil {
		return err
	}
	var content [sha256.Size]byte
	h.Sum(content[:0])
	current, err := dir.Lstat(name)
	if err != nil {
		return err
	}
	if !os.SameFile(current, opened) || n != info.Size() || content != prev.baseHash {
		return errPublishedConcurrently
	}
	if err := dir.Rename(name, "snapshot.json"); err != nil {
		return err
	}
	return fsq.SyncDir(s.Dir)
}

// Encode each hot field with its original struct tag. This leaves field order,
// omitempty, omitzero and custom marshalers under the same encoding/json
// contract as snapshotBytes without putting either history map in its buffer.
type compactField struct {
	index   int
	name    string
	wrapper reflect.Type
}

var compactFields = func() []compactField {
	t := reflect.TypeFor[Snapshot]()
	var fields []compactField
	for i := range t.NumField() {
		field := t.Field(i)
		if !field.IsExported() || field.Tag.Get("json") == "-" {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" {
			name = field.Name
		}
		fields = append(fields, compactField{i, name, reflect.StructOf([]reflect.StructField{field})})
	}
	return fields
}()

type compactBaseEncoder struct {
	ctx     context.Context
	buf     *bufio.Writer
	size    int64
	err     error
	spans   map[string]watchSpan
	encoder *json.Encoder
	value   bytes.Buffer
	key     []byte
}

func (w *compactBaseEncoder) ready() bool {
	if w.err == nil {
		w.err = w.ctx.Err()
	}
	return w.err == nil
}

func (w *compactBaseEncoder) write(b []byte) {
	if w.err != nil {
		return
	}
	w.size += int64(len(b))
	if w.size <= snapshotLimit {
		_, w.err = w.buf.Write(b)
	}
}

// Encode supplies a trailing LF; only the complete document carries it to disk.
// Returned bytes remain valid until the next encode.
func (w *compactBaseEncoder) encode(v any) []byte {
	if w.err != nil {
		return nil
	}
	w.value.Reset()
	if w.err = w.encoder.Encode(v); w.err != nil {
		return nil
	}
	return w.value.Bytes()[:w.value.Len()-1]
}

func (w *compactBaseEncoder) member(key string, first *bool) {
	w.key = w.key[:0]
	if !*first {
		w.key = append(w.key, ',')
	}
	*first = false
	w.key = append(appendJSONString(w.key, key), ':')
	w.write(w.key)
}

func (w *compactBaseEncoder) writeBase(state *Snapshot, source *compactBaseSource) {
	w.write([]byte{'{'})
	fields := reflect.ValueOf(state).Elem()
	first := true
	for _, field := range compactFields {
		if !w.ready() {
			return
		}
		value := fields.Field(field.index)
		switch {
		case field.name == "message_observations":
			w.observations(state, &first)
		case field.name == "messages":
			w.member(field.name, &first)
			w.write([]byte{'{'})
			w.messages(state, source)
			w.write([]byte{'}'})
		case value.Kind() == reflect.Map && value.Len() > 0 && value.Type().Name() == "" && value.Type().Key() == reflect.TypeFor[string]():
			w.member(field.name, &first)
			w.writeMap(value)
		default:
			wrapped := reflect.New(field.wrapper).Elem()
			wrapped.Field(0).Set(value)
			raw := w.encode(wrapped.Interface())
			// An omitted field encodes as an empty wrapper object.
			if len(raw) <= 2 {
				continue
			}
			if !first {
				w.write([]byte{','})
			}
			first = false
			w.write(raw[1 : len(raw)-1])
		}
	}
	w.write([]byte("}\n"))
}

// A large hot map contributes only its sorted keys and one value at a time.
func (w *compactBaseEncoder) writeMap(m reflect.Value) {
	w.write([]byte{'{'})
	keys := m.MapKeys()
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
	first := true
	for _, k := range keys {
		if !w.ready() {
			return
		}
		w.member(k.String(), &first)
		w.write(w.encode(m.MapIndex(k).Interface()))
	}
	w.write([]byte{'}'})
}

func (w *compactBaseEncoder) observations(state *Snapshot, firstField *bool) {
	keys := sortedKeys(state.Observations)
	first := true
	var last MessageObservation
	var raw []byte
	write := func(key string, o MessageObservation) bool {
		if !w.ready() {
			return false
		}
		if first {
			w.member("message_observations", firstField)
			w.write([]byte{'{'})
		}
		w.member(key, &first)
		// Messages first seen in the same pass often share this exact value.
		if raw == nil || o != last {
			last = o
			raw = w.encode(&last)
		}
		w.write(raw)
		return w.err == nil
	}
	state.watch.rangeObservations(func(key string, o MessageObservation) bool {
		if state.droppedMessages[key] {
			return true
		}
		for len(keys) > 0 && keys[0] < key {
			if !write(keys[0], state.Observations[keys[0]]) {
				return false
			}
			keys = keys[1:]
		}
		if len(keys) > 0 && keys[0] == key {
			o = state.Observations[key]
			keys = keys[1:]
		}
		return write(key, o)
	})
	for _, key := range keys {
		if !write(key, state.Observations[key]) {
			return
		}
	}
	if !first {
		w.write([]byte{'}'})
	}
}

// The base writer sorts message keys. Verified spans in HistoryRange order
// therefore advance through one immutable descriptor. Hash the skipped bytes
// too: a replacement or an in-place change cannot donate bytes to a new base.
type compactBaseSource struct {
	path      string
	file      *os.File
	hash      hash.Hash
	reader    *bufio.Reader
	pos, size int64
}

func (s *compactBaseSource) close() {
	if s.file != nil {
		_ = s.file.Close()
	}
}

func (s *compactBaseSource) copyRow(ctx context.Context, dst *compactBaseEncoder, off, length int64) error {
	if s.file == nil {
		f, info, err := fsq.OpenRegularNoFollowBounded(s.path, snapshotLimit)
		if err != nil {
			return err
		}
		s.file, s.size, s.hash = f, info.Size(), sha256.New()
		s.reader = bufio.NewReaderSize(io.TeeReader(io.NewSectionReader(f, 0, s.size), s.hash), 64<<10)
	}
	if off < s.pos || off > s.size || length <= 0 || length > s.size-off {
		return errPublishedConcurrently
	}
	if err := s.advance(ctx, nil, off); err != nil {
		return err
	}
	return s.advance(ctx, dst, off+length)
}

func (s *compactBaseSource) advance(ctx context.Context, dst *compactBaseEncoder, end int64) error {
	for s.pos < end {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := int(min(end-s.pos, int64(s.reader.Size())))
		p, err := s.reader.Peek(n)
		if err != nil {
			return err
		}
		if dst != nil {
			dst.write(p)
			if dst.err != nil {
				return dst.err
			}
		}
		_, _ = s.reader.Discard(n)
		s.pos += int64(n)
	}
	return nil
}

func (s *compactBaseSource) verify(ctx context.Context, want [32]byte) error {
	if s.file == nil {
		return nil
	}
	if err := s.advance(ctx, nil, s.size); err != nil {
		return err
	}
	var got [32]byte
	s.hash.Sum(got[:0])
	if got != want {
		return errPublishedConcurrently
	}
	return nil
}

func (w *compactBaseEncoder) messages(state *Snapshot, source *compactBaseSource) {
	first := true
	state.HistoryRange(func(meta Message) bool {
		if !w.ready() {
			return false
		}
		w.member(meta.Key, &first)
		if w.err != nil {
			return false
		}
		start := w.size
		_, changed := state.Messages[meta.Key]
		span := state.watch.baseLocation(meta.Key)
		if !changed && span.length > 0 {
			w.err = source.copyRow(w.ctx, w, int64(span.off), int64(span.length))
		} else {
			full := state.Messages[meta.Key]
			if !changed {
				full, w.err = state.HistoryLoad(w.ctx, meta.Key)
				if w.err != nil {
					return false
				}
			}
			full.Body = ""
			w.write(w.encode(&full))
		}
		if w.err != nil {
			return false
		}
		if w.size <= snapshotLimit {
			w.spans[meta.Key] = watchSpan{off: int32(start), length: int32(w.size - start)}
		}
		return true
	})
	if w.err == nil {
		w.err = source.verify(w.ctx, state.publication.content.base)
	}
}
