package board

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// readWatchView returns a compact verified publication with a lazy evidence
// source bound to ctx. Watcher floor recovery (empty held or concurrent
// publication) stays on the compact index instead of reading a full Messages
// map, while preserving on-demand evidence verification and EvidenceError.
func (s Store) readWatchView(ctx context.Context, held Snapshot) (Snapshot, error) {
	state, err := s.ReadWatchState(ctx, held)
	if err != nil {
		return Snapshot{}, err
	}
	if state.bodyless || state.watch != nil {
		state.evidence = newMessageSource(ctx, s)
		state.evidence.publicKeys = publicMessageKeyIndex(state.Messages, s.labelKey)
	}
	return state, nil
}

// ReadWatchState returns one verified publication with its history in a
// compact index. A base is replaced by rename and a journal is append-only.
// Pin both descriptors and their published lengths during the same swap lock,
// then release the lock before replaying or opening any evidence.
func (s Store) ReadWatchState(ctx context.Context, held Snapshot) (Snapshot, error) {
	if err := s.validateIdentity(ctx); err != nil {
		if stopped := readContextError(ctx, "checking the board identity"); stopped != nil {
			return Snapshot{}, stopped
		}
		return Snapshot{}, err
	}
	if err := s.safeDirectory(); err != nil {
		return Snapshot{}, err
	}
	var base, journal *os.File
	var doc document
	reused := false
	err := lock.WithSharedFileLockUntil(filepath.Join(s.Dir, "writer.lock"), func() bool { return ctx.Err() != nil }, func() error {
		if err := s.validateIdentity(ctx); err != nil {
			return err
		}
		if held.watch != nil && held.evidence == nil {
			current, err := s.pendingContent()
			if err != nil {
				return err
			}
			if s.matchesPublication(held, current) {
				reused = true
				return nil
			}
		} else if err := s.checkPending(); err != nil {
			return err
		}
		var info os.FileInfo
		var err error
		base, info, err = fsq.OpenRegularNoFollowBounded(filepath.Join(s.Dir, "snapshot.json"), snapshotLimit)
		if err != nil {
			return fmt.Errorf("board snapshot recovery required: %w", err)
		}
		doc.baseBytes = info.Size()
		journal, info, err = fsq.OpenRegularNoFollowBounded(filepath.Join(s.Dir, journalName), snapshotLimit)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("board snapshot recovery required: %w", err)
		}
		doc.journalBytes = info.Size()
		return nil
	})
	if base != nil {
		defer func() { _ = base.Close() }()
	}
	if journal != nil {
		defer func() { _ = journal.Close() }()
	}
	if stopped := readContextError(ctx, "opening the published snapshot under the writer lock"); stopped != nil {
		return Snapshot{}, stopped
	}
	if err != nil {
		return Snapshot{}, err
	}
	if reused {
		held.Input.Results = append([]NamedResult(nil), held.Input.Results...)
		s.attachOwnerInstructions(&held)
		return held, nil
	}
	state, err := s.replayWatchState(ctx, base, journal, doc, held)
	if !errors.Is(err, errFallbackToRaw) {
		if err == nil {
			// The replay builds a fresh Snapshot and would otherwise drop the
			// public label key. Keep it so a later ProjectCheckWith derives the
			// same public names as a full read instead of panicking.
			state.labelKey = s.labelKey
			// Owner-only rows live beside the shared snapshot. Compact reads need
			// the same generation and revision checks as full reads.
			s.attachOwnerInstructions(&state)
		}
		return state, err
	}

	// Legacy migration, duplicate/aliased fields and whole history map
	// replacements use the same exact byte replay as a full verified read.
	state, err = s.ReadPublication(ctx, Snapshot{})
	if err != nil {
		return Snapshot{}, err
	}
	if err := state.indexVerifiedHistory(); err != nil {
		return Snapshot{}, err
	}
	if err := readContextError(ctx, "indexing the verified publication"); err != nil {
		return Snapshot{}, err
	}
	return state, nil
}

func (s *Snapshot) indexVerifiedHistory() error {
	x := newWatchIndex()
	for key, m := range s.Messages {
		if !validWatchMessageKey(key, m) {
			return errors.New("board message identity invalid; recovery required")
		}
		x.putMessage(m)
	}
	for key, obs := range s.Observations {
		x.putObservation(key, obs)
	}
	x.finish()
	s.Messages, s.Observations = nil, nil
	s.watch, s.bodyless = x, true
	return nil
}

// Compact rows recover their ID directly from the verified private key.
func validWatchMessageKey(key string, m Message) bool {
	return m.ID != "" && m.Root != "" && m.Key == key && key == m.Namespace+"#"+m.ID
}

// Only the fields outside history become a replay tree. For the two history
// maps, retain their byte ranges and journal edits, grouped by row. Each row
// can then be replayed, verified against evidence and released in one visit.
type watchReplay struct {
	hot     jnode
	history map[string]*watchHistoryMap
	inOrder []*watchHistoryMap
}

type watchHistoryMap struct {
	field      string
	start, end int64
	edits      map[string][]watchEdit
}

// The journal descriptor is the spool for row edits. Retain only a checked
// byte range until the base row is available, even for a bulk append.
type watchEdit struct {
	offset int64
	size   int
	digest [sha256.Size]byte
}

func (e watchEdit) apply(journal io.ReaderAt, parent *jnode) error {
	raw := make([]byte, e.size)
	if _, err := journal.ReadAt(raw, e.offset); err != nil {
		return err
	}
	if sha256.Sum256(raw) != e.digest {
		return errors.New("board journal changed during read; retry")
	}
	var op journalOp
	if err := json.Unmarshal(raw, &op); err != nil {
		return err
	}
	op.Path = op.Path[1:]
	return parent.apply(op)
}

func isWatchHistory(field string) bool {
	return field == "messages" || field == "message_observations"
}

func (s Store) replayWatchState(ctx context.Context, base, journal *os.File, doc document, held Snapshot) (Snapshot, error) {
	replay := watchReplay{hot: jnode{obj: make(map[string]*jnode)}, history: make(map[string]*watchHistoryMap)}
	baseHash := sha256.New()
	baseReader := io.NewSectionReader(base, 0, doc.baseBytes)
	d := json.NewDecoder(io.TeeReader(baseReader, baseHash))
	if err := replay.readBase(ctx, d, &doc); err != nil {
		return Snapshot{}, fmt.Errorf("board snapshot recovery required: %w", err)
	}
	baseHash.Sum(doc.content.base[:0])
	if err := s.validatePublicationBase(doc.base); err != nil {
		return Snapshot{}, err
	}
	if doc.base.Schema != SnapshotSchema {
		return Snapshot{}, errFallbackToRaw
	}
	if journal != nil {
		h := sha256.New()
		r := io.TeeReader(io.NewSectionReader(journal, 0, doc.journalBytes), h)
		if err := replay.readJournal(ctx, r, &doc); err != nil {
			return Snapshot{}, fmt.Errorf("board snapshot recovery required: %w", err)
		}
		h.Sum(doc.content.journal[:0])
	}
	var state Snapshot
	size, err := replay.decodeHot(&state)
	if err != nil {
		return Snapshot{}, fmt.Errorf("board snapshot recovery required: %w", err)
	}
	if state.Schema != SnapshotSchema {
		return Snapshot{}, errFallbackToRaw
	}
	if state.ProjectID == "" || state.Generation == 0 || state.Generation != doc.generation || replay.history["messages"] == nil {
		return Snapshot{}, errors.New("board identity or state invalid; recovery required")
	}
	if err := s.validatePublicationBase(publicationHeader{BaseRoot: state.BaseRoot, BaseRootID: state.BaseRootID, ProjectID: state.ProjectID, HostID: state.HostID}); err != nil {
		return Snapshot{}, err
	}
	if err := s.safeDirectory(); err != nil {
		return Snapshot{}, err
	}
	state.watch = newWatchIndex()
	state.bodyless = true
	// Reuse the held index only when it belongs to this exact store: same
	// directory, same base root, same persisted tree identity. This is the
	// same comparison matchesPublication uses; a held state from another
	// directory or generation lineage is never reused.
	var heldWatch *watchIndex
	if held.publication.directory == s.Dir && held.BaseRoot == s.BaseRoot && fsq.SamePersistedTreeIdentity(held.BaseRootID, s.BaseRootID) {
		heldWatch = held.watch
	}
	var checkedDirectory bool
	evidence := make([]byte, 0, 64<<10)
	var canonical bytes.Buffer
	var m Message
	var obs MessageObservation
	encoder := json.NewEncoder(&canonical)
	consume := func(field, key string, raw []byte, offset int64) error {
		if field == "message_observations" {
			obs = MessageObservation{}
			if err := json.Unmarshal(raw, &obs); err != nil {
				return fmt.Errorf("board snapshot recovery required: %w", err)
			}
			state.watch.putObservation(key, obs)
			return nil
		}
		m = Message{}
		if err := json.Unmarshal(raw, &m); err != nil {
			return fmt.Errorf("board snapshot recovery required: %w", err)
		}
		if !validWatchMessageKey(key, m) {
			return errors.New("board message identity invalid; recovery required")
		}

		// Reuse an already-verified held row when the exact bytes the replay
		// reads match the held row's verified canonical hash. Evidence is
		// immutable and hash-named, and the held row passed verifyEntry for
		// these same bytes, so the verified result is identical. Only the eager
		// evidence read is skipped; on any mismatch, missing, or legacy row the
		// full evidence read runs.
		rowSum := sha256.Sum256(raw)
		if heldWatch.matchRowHash(key, rowSum) {
			state.watch.putMessage(m)
			state.watch.setRowHash(key, rowSum)
			if offset >= 0 {
				state.watch.setBaseSpan(key, offset, int64(len(raw)))
			}
			return nil
		}
		if !checkedDirectory {
			info, err := os.Lstat(filepath.Join(s.Dir, "evidence"))
			if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return errors.New("board evidence directory missing or unsafe; recovery required")
			}
			checkedDirectory = true
		}
		verified, err := s.verifyWatchRow(ctx, m, &evidence)
		if err != nil {
			return err
		}
		state.watch.putMessage(verified)
		// Compaction can copy only the exact bodyless row a full writer would
		// emit. Verification can hydrate missing legacy metadata. Record the
		// verified canonical-byte hash for every row (base and journal), so a
		// later replay can reuse it without re-reading evidence; only the
		// baseSpan is specific to a base row's offset in this file.
		m = verified
		m.Body = ""
		canonical.Reset()
		if err := encoder.Encode(&m); err != nil {
			return err
		}
		if bytes.Equal(raw, bytes.TrimSuffix(canonical.Bytes(), []byte{'\n'})) {
			state.watch.setRowHash(key, rowSum)
			if offset >= 0 {
				state.watch.setBaseSpan(key, offset, int64(len(raw)))
			}
		}
		return nil
	}

	// Bind the second pass to the same exact bytes as the header and journal
	// replay. History maps are decoded; bytes between them only feed the hash.
	baseHash.Reset()
	source := io.TeeReader(io.NewSectionReader(base, 0, doc.baseBytes), baseHash)
	var pos int64
	for _, history := range replay.inOrder {
		if _, err := io.CopyN(io.Discard, source, history.start-pos); err != nil {
			return Snapshot{}, err
		}
		n, err := history.readRows(ctx, io.LimitReader(source, history.end-history.start), journal, consume)
		if err != nil {
			return Snapshot{}, err
		}
		size += encodedKeyLen(history.field) + 1 + n
		pos = history.end
	}
	if _, err := io.CopyN(io.Discard, source, doc.baseBytes-pos); err != nil {
		return Snapshot{}, err
	}
	info, err := base.Stat()
	if err != nil {
		return Snapshot{}, err
	}
	if info.Size() != doc.baseBytes || !bytes.Equal(baseHash.Sum(nil), doc.content.base[:]) {
		return Snapshot{}, errors.New("board snapshot changed during read; retry")
	}
	if doc.journalBytes > 0 {
		doc.encodedSize = size
	}
	if doc.encodedSize > snapshotLimit {
		return Snapshot{}, errors.New("board snapshot recovery required: board snapshot bound exceeded")
	}
	state.watch.finish()
	if err := s.validateWatchState(ctx, &state, doc); err != nil {
		return Snapshot{}, err
	}
	state.layout = watchLayout{base: doc.base, baseBytes: doc.baseBytes, journalBytes: doc.journalBytes, encodedSize: doc.encodedSize}
	return state, nil
}

// watchObject consumes one object and leaves the decoder just after its
// closing brace. Decode each value inside visit to bound the decoder buffer.
func watchObject(ctx context.Context, d *json.Decoder, visit func(string) error) (int64, error) {
	t, err := d.Token()
	if err != nil {
		return 0, err
	}
	if t != json.Delim('{') {
		return 0, errFallbackToRaw
	}
	start := d.InputOffset() - 1
	for d.More() {
		if err := readContextError(ctx, "decoding the published snapshot"); err != nil {
			return 0, err
		}
		t, err := d.Token()
		if err != nil {
			return 0, err
		}
		if err := visit(t.(string)); err != nil {
			return 0, err
		}
	}
	_, err = d.Token()
	return start, err
}

func (r *watchReplay) readBase(ctx context.Context, d *json.Decoder, doc *document) error {
	var row json.RawMessage
	seen := make(map[string]bool)
	start, err := watchObject(ctx, d, func(field string) error {
		if _, known := snapshotExactFields[field]; !known || seen[field] {
			return errFallbackToRaw
		}
		seen[field] = true
		if !isWatchHistory(field) {
			var raw json.RawMessage
			if err := d.Decode(&raw); err != nil {
				return err
			}
			r.hot.obj[field] = &jnode{raw: raw}
			return nil
		}
		var previous string
		first := true
		start, err := watchObject(ctx, d, func(key string) error {
			// The writer sorts these maps. A noncanonical order can contain
			// a duplicate that overwrites an earlier, unverifiable row.
			if !first && key <= previous {
				return errFallbackToRaw
			}
			previous, first = key, false
			return d.Decode(&row)
		})
		if err != nil {
			return err
		}
		m := &watchHistoryMap{field: field, start: start, end: d.InputOffset(), edits: make(map[string][]watchEdit)}
		r.inOrder = append(r.inOrder, m)
		r.history[field] = m
		return nil
	})
	if err != nil {
		return err
	}
	doc.encodedSize = int(d.InputOffset() - start)
	if err := d.Decode(&row); !errors.Is(err, io.EOF) {
		if err != nil {
			return err
		}
		return errors.New("trailing data after JSON object")
	}
	top := make(map[string]json.RawMessage, len(r.hot.obj))
	for k, n := range r.hot.obj {
		top[k] = n.raw
	}
	if err := decodePublicationHeader(top, &doc.base); err != nil {
		return err
	}
	doc.generation = doc.base.Generation
	return nil
}

func (r *watchReplay) readJournal(ctx context.Context, source io.Reader, doc *document) error {
	reader := bufio.NewReaderSize(source, 64<<10)
	var consumed int64
	for {
		line, err := reader.ReadBytes('\n')
		if err == io.EOF {
			if len(line) != 0 {
				return errors.New("board journal ends in a partial record")
			}
			if consumed != doc.journalBytes {
				return io.ErrUnexpectedEOF
			}
			return nil
		}
		if err != nil {
			return err
		}
		if err := readContextError(ctx, "replaying the publication journal"); err != nil {
			return err
		}
		if err := r.readRecord(ctx, line, consumed, doc); err != nil {
			return err
		}
		consumed += int64(len(line))
	}
}

// Walk raw operations one by one. In particular, a record with thousands
// of hot-field edits never needs a second in-memory table of decoded paths.
func (r *watchReplay) readRecord(ctx context.Context, line []byte, start int64, doc *document) error {
	var generation uint64
	var ops []byte
	var sawGeneration bool
	if !json.Valid(line) {
		var discard json.RawMessage
		return fmt.Errorf("board journal record unreadable: %w", json.Unmarshal(line, &discard))
	}
	if err := scanJSONObject(line, func(key string, val []byte) error {
		switch key {
		case "generation":
			if sawGeneration {
				return errFallbackToRaw
			}
			sawGeneration = true
			return json.Unmarshal(val, &generation)
		case "ops":
			if ops != nil {
				return errFallbackToRaw
			}
			ops = val
		default:
			return errFallbackToRaw
		}
		return nil
	}); err != nil {
		return err
	}
	if generation != doc.generation+1 {
		return fmt.Errorf("board journal generation %d does not follow %d", generation, doc.generation)
	}
	doc.generation = generation
	if ops == nil || bytes.Equal(ops, []byte("null")) {
		return nil
	}
	// scanJSONArray supplies literal slices of the record. Look up only the
	// history edits, advancing past each match. Equal literals are equivalent.
	next := 0
	var op journalOp
	return scanJSONArray(ops, func(raw []byte) error {
		if err := readContextError(ctx, "replaying the publication journal"); err != nil {
			return err
		}
		op = journalOp{}
		if err := json.Unmarshal(raw, &op); err != nil {
			return fmt.Errorf("board journal record unreadable: %w", err)
		}
		if len(op.Path) == 0 {
			return errors.New("journal op has an empty path")
		}
		field := op.Path[0]
		if _, ok := snapshotExactFields[field]; !ok {
			return errFallbackToRaw
		}
		if !isWatchHistory(field) {
			return r.hot.apply(op)
		}
		m := r.history[field]
		if len(op.Path) == 1 || m == nil {
			return errFallbackToRaw
		}
		at := bytes.Index(line[next:], raw)
		if at < 0 {
			return errors.New("board journal edit missing from its record")
		}
		at += next
		key := op.Path[1]
		m.edits[key] = append(m.edits[key], watchEdit{offset: start + int64(at), size: len(raw), digest: sha256.Sum256(raw)})
		next = at + len(raw)
		return nil
	})
}

// decodeHot accounts for top-level punctuation and the final wire sizes of
// all fields outside history. Drop their replay nodes before loading evidence.
func (r *watchReplay) decodeHot(state *Snapshot) (int, error) {
	size := 2 + max(0, len(r.hot.obj)+len(r.history)-1)
	fields := reflect.ValueOf(state).Elem()
	var buf bytes.Buffer
	for key, node := range r.hot.obj {
		raw, err := watchNodeBytes(node, &buf)
		if err != nil {
			return 0, err
		}
		target := fields.FieldByIndex(snapshotExactFields[key].index).Addr().Interface()
		if err := json.Unmarshal(raw, target); err != nil {
			return 0, err
		}
		size += encodedEntryLen(key, raw)
		delete(r.hot.obj, key)
	}
	return size, nil
}

func watchNodeBytes(node *jnode, buf *bytes.Buffer) ([]byte, error) {
	if node.raw != nil {
		return node.raw, nil
	}
	buf.Reset()
	if err := node.encode(buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (m *watchHistoryMap) readRows(ctx context.Context, source io.Reader, journal io.ReaderAt, consume func(field, key string, raw []byte, offset int64) error) (int, error) {
	var row json.RawMessage
	var buf bytes.Buffer
	touched := len(m.edits) > 0
	size, count := 2, 0
	visit := func(key string, raw []byte, offset int64) error {
		if ops := m.edits[key]; len(ops) > 0 {
			offset = -1
			// Keep the parent object, so delete, recreate, missing-key and
			// array operations all use the existing byte replay rules.
			parent := jnode{obj: make(map[string]*jnode, 1)}
			if raw != nil {
				parent.obj[key] = &jnode{raw: raw}
			}
			for _, op := range ops {
				if err := op.apply(journal, &parent); err != nil {
					return fmt.Errorf("board snapshot recovery required: %w", err)
				}
			}
			delete(m.edits, key)
			node := parent.obj[key]
			if node == nil {
				return nil
			}
			var err error
			raw, err = watchNodeBytes(node, &buf)
			if err != nil {
				return err
			}
		}
		if touched {
			count++
			size += encodedEntryLen(key, raw)
		}
		return consume(m.field, key, raw, offset)
	}
	d := json.NewDecoder(source)
	if _, err := watchObject(ctx, d, func(key string) error {
		if err := d.Decode(&row); err != nil {
			return err
		}
		return visit(key, row, m.start+d.InputOffset()-int64(len(row)))
	}); err != nil {
		return 0, err
	}
	for key := range m.edits {
		if err := readContextError(ctx, "replaying the publication journal"); err != nil {
			return 0, err
		}
		if err := visit(key, nil, -1); err != nil {
			return 0, err
		}
	}
	if !touched {
		return int(m.end - m.start), nil
	}
	return size + max(0, count-1), nil
}
