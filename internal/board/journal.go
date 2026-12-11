package board

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"sort"
	"strconv"
)

// journalRecord is one publication after the base snapshot: the leaf changes
// that turn the previous generation's document into this one.
type journalRecord struct {
	Generation uint64      `json:"generation"`
	Ops        []journalOp `json:"ops"`
}

// journalOp sets or deletes one value. Path holds object keys and, inside an
// array, a decimal index; an index op only replaces an existing element.
type journalOp struct {
	Path   []string        `json:"p"`
	Value  json.RawMessage `json:"v,omitempty"`
	Delete bool            `json:"d,omitempty"`
}

// diffRaw appends the ops that turn old into new. Objects recurse by key and
// arrays by index when both have the same length; any other change replaces
// the value at its path.
func diffRaw(old, new json.RawMessage, path []string, ops []journalOp) ([]journalOp, error) {
	if bytes.Equal(old, new) {
		return ops, nil
	}
	set := func() []journalOp {
		return append(ops, journalOp{Path: append([]string(nil), path...), Value: append(json.RawMessage(nil), new...)})
	}
	switch kind(old) {
	case '{':
		if kind(new) != '{' {
			return set(), nil
		}
		var a, b map[string]json.RawMessage
		if err := json.Unmarshal(old, &a); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(new, &b); err != nil {
			return nil, err
		}
		for _, key := range sortedKeys(a) {
			if _, ok := b[key]; !ok {
				ops = append(ops, journalOp{Path: append(append([]string(nil), path...), key), Delete: true})
			}
		}
		var err error
		for _, key := range sortedKeys(b) {
			child := append(append([]string(nil), path...), key)
			if prev, ok := a[key]; ok {
				if ops, err = diffRaw(prev, b[key], child, ops); err != nil {
					return nil, err
				}
				continue
			}
			ops = append(ops, journalOp{Path: child, Value: b[key]})
		}
		return ops, nil
	case '[':
		if kind(new) != '[' {
			return set(), nil
		}
		var a, b []json.RawMessage
		if err := json.Unmarshal(old, &a); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(new, &b); err != nil {
			return nil, err
		}
		if len(a) != len(b) {
			return set(), nil
		}
		var err error
		for i := range b {
			if ops, err = diffRaw(a[i], b[i], append(append([]string(nil), path...), strconv.Itoa(i)), ops); err != nil {
				return nil, err
			}
		}
		return ops, nil
	}
	return set(), nil
}

// kind is the first byte of a JSON value: '{', '[' or another value's start.
func kind(raw json.RawMessage) byte {
	for _, c := range raw {
		switch c {
		case ' ', '\t', '\r', '\n':
			continue
		}
		return c
	}
	return 0
}

// jnode is a JSON value decoded only as deep as ops reach: an untouched
// subtree keeps its raw bytes, so a replay decodes and encodes each touched
// container once however many records touch it.
type jnode struct {
	raw json.RawMessage
	obj map[string]*jnode
	arr []*jnode
}

func (n *jnode) decode() error {
	if n.obj != nil || n.arr != nil {
		return nil
	}
	switch kind(n.raw) {
	case '{':
		obj := map[string]*jnode{}
		if err := scanJSONObject(n.raw, func(k string, v []byte) error {
			if prev, exists := obj[k]; exists && !json.Valid(prev.raw) {
				return errors.New("invalid json in overwritten object key")
			}
			obj[k] = &jnode{raw: v}
			return nil
		}); err != nil {
			return err
		}
		n.obj = obj
	case '[':
		arr := []*jnode{}
		if err := scanJSONArray(n.raw, func(v []byte) error {
			arr = append(arr, &jnode{raw: v})
			return nil
		}); err != nil {
			return err
		}
		n.arr = arr
	default:
		return errors.New("journal path crosses a scalar")
	}
	n.raw = nil
	return nil
}

func (n *jnode) validRaw() bool {
	if n.raw != nil {
		return json.Valid(n.raw)
	}
	for _, c := range n.obj {
		if !c.validRaw() {
			return false
		}
	}
	for _, c := range n.arr {
		if !c.validRaw() {
			return false
		}
	}
	return true
}

func (n *jnode) apply(op journalOp) error {
	if len(op.Path) == 0 {
		return errors.New("journal op has an empty path")
	}
	if !op.Delete && len(op.Value) == 0 {
		return errors.New("journal op has an empty value")
	}
	for _, key := range op.Path[:len(op.Path)-1] {
		if err := n.decode(); err != nil {
			return err
		}
		next, err := n.child(key)
		if err != nil {
			return err
		}
		n = next
	}
	if err := n.decode(); err != nil {
		return err
	}
	last := op.Path[len(op.Path)-1]
	if n.obj != nil {
		if op.Delete {
			prev, ok := n.obj[last]
			if !ok {
				return fmt.Errorf("journal deletes missing key %q", last)
			}
			if !prev.validRaw() {
				return fmt.Errorf("journal deletes invalid json at %q", last)
			}
			delete(n.obj, last)
			return nil
		}
		if prev, ok := n.obj[last]; ok && !prev.validRaw() {
			return fmt.Errorf("journal replaces invalid json at %q", last)
		}
		n.obj[last] = &jnode{raw: op.Value}
		return nil
	}
	i, err := strconv.Atoi(last)
	if err != nil || i < 0 || i >= len(n.arr) || op.Delete {
		return fmt.Errorf("journal op on array index %q is invalid", last)
	}
	if prev := n.arr[i]; !prev.validRaw() {
		return fmt.Errorf("journal replaces invalid json at index %q", last)
	}
	n.arr[i] = &jnode{raw: op.Value}
	return nil
}

func (n *jnode) child(key string) (*jnode, error) {
	if n.obj != nil {
		if c, ok := n.obj[key]; ok {
			return c, nil
		}
		return nil, fmt.Errorf("journal path names missing key %q", key)
	}
	i, err := strconv.Atoi(key)
	if err != nil || i < 0 || i >= len(n.arr) {
		return nil, fmt.Errorf("journal path names missing index %q", key)
	}
	return n.arr[i], nil
}

func (n *jnode) encode(b *bytes.Buffer) error {
	switch {
	case n.obj != nil:
		b.WriteByte('{')
		for i, k := range sortedKeys(n.obj) {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := writeJSONKey(b, k); err != nil {
				return err
			}
			b.WriteByte(':')
			if err := n.obj[k].encode(b); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	case n.arr != nil:
		b.WriteByte('[')
		for i, c := range n.arr {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := c.encode(b); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	default:
		b.Write(n.raw)
	}
	return nil
}

// replayJournal applies records to base. Records must continue base's
// generation one by one; any gap, repeat or op that does not fit the document
// means the store needs recovery.
func replayJournal(base json.RawMessage, baseGeneration uint64, records []journalRecord) (json.RawMessage, error) {
	if len(records) == 0 {
		return base, nil
	}
	root := &jnode{raw: base}
	for i, r := range records {
		if r.Generation != baseGeneration+uint64(i)+1 {
			return nil, fmt.Errorf("board journal generation %d does not follow %d", r.Generation, baseGeneration+uint64(i))
		}
		for _, op := range r.Ops {
			if err := root.apply(op); err != nil {
				return nil, err
			}
		}
	}
	var b bytes.Buffer
	b.Grow(len(base))
	if err := root.encode(&b); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Each field uses its Snapshot tag, including omission and custom encoders.
// A member added to or removed from the hot object also changes one comma.
func diffHotFields(before, after Snapshot) (ops []journalOp, delta int, err error) {
	a, b := reflect.ValueOf(&before).Elem(), reflect.ValueOf(&after).Elem()
	for _, field := range compactFields {
		if field.name == "messages" || field.name == "message_observations" {
			continue
		}
		x, y := a.Field(field.index), b.Field(field.index)
		if reflect.DeepEqual(x.Interface(), y.Interface()) {
			continue
		}
		encode := func(v reflect.Value) ([]byte, error) {
			wrapper := reflect.New(field.wrapper).Elem()
			wrapper.Field(0).Set(v)
			return json.Marshal(wrapper.Interface())
		}
		oldBytes, err := encode(x)
		if err != nil {
			return nil, 0, err
		}
		newBytes, err := encode(y)
		if err != nil {
			return nil, 0, err
		}
		if bytes.Equal(oldBytes, newBytes) {
			continue
		}
		delta += len(newBytes) - len(oldBytes)
		if len(oldBytes) == 2 {
			delta++
		}
		if len(newBytes) == 2 {
			delta--
		}
		ops, err = diffRaw(oldBytes, newBytes, nil, ops)
		if err != nil {
			return nil, 0, err
		}
	}
	return ops, delta, nil
}

// stageAcquisition keeps a single private descriptor for hashing and appending.
// The publish lock still revalidates the old base and journal before the swap.
func (s Store) stageAcquisition(ctx context.Context, before, after Snapshot, doc *document) (func(), error) {
	dir, err := compactTempRoot(s.Dir)
	if err != nil {
		return nil, err
	}
	name, err := randomID(".journal.jsonl.tmp-")
	if err != nil {
		_ = dir.Close()
		return nil, err
	}
	f, err := dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		_ = dir.Close()
		return nil, err
	}
	// Unlink the open file where supported. Else remove it after close.
	unlinked := dir.Remove(name) == nil
	release := func() {
		_ = f.Close()
		if !unlinked {
			_ = dir.Remove(name)
		}
		_ = dir.Close()
	}
	size, err := writeAcquisitionJournal(ctx, f, before, after)
	if err != nil {
		release()
		return nil, err
	}
	length, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		release()
		return nil, err
	}
	doc.record = io.NewSectionReader(f, 0, length)
	doc.encodedSize = size
	return release, nil
}

// writeAcquisitionJournal emits hot fields and changed history members in the
// same order as diffRaw. Only one history member's encoded values are live.
func writeAcquisitionJournal(ctx context.Context, dst io.Writer, before, after Snapshot) (int, error) {
	ops, delta, err := diffHotFields(before, after)
	if err != nil {
		return 0, err
	}
	for _, key := range sortedKeys(after.changedMessages) {
		ops = append(ops, journalOp{Path: []string{"messages", key}})
	}
	var changed []string
	for key, next := range after.Observations {
		if old, ok := before.Observations[key]; !ok || old != next {
			changed = append(changed, key)
		}
	}
	sort.Strings(changed)
	for _, key := range changed {
		ops = append(ops, journalOp{Path: []string{"message_observations", key}})
	}
	sort.SliceStable(ops, func(i, j int) bool {
		a, b := ops[i], ops[j]
		ad, bd := a.Delete && len(a.Path) == 1, b.Delete && len(b.Path) == 1
		if ad != bd {
			return ad
		}
		return a.Path[0] < b.Path[0]
	})

	out := bufio.NewWriter(dst)
	_, _ = fmt.Fprintf(out, `{"generation":%d,"ops":`, after.Generation)
	size := before.layout.encodedSize + delta
	first := true
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	writeOp := func(op journalOp) error {
		buf.Reset()
		if err := enc.Encode(op); err != nil {
			return err
		}
		if first {
			_ = out.WriteByte('[')
			first = false
		} else {
			_ = out.WriteByte(',')
		}
		_, err := out.Write(bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}))
		return err
	}
	for _, op := range ops {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		var oldValue, newValue any
		var exists bool
		switch op.Path[0] {
		case "messages":
			key := op.Path[1]
			old, ok := before.Messages[key]
			next := after.Messages[key]
			old.Body, next.Body = "", ""
			oldValue, newValue, exists = old, next, ok
		case "message_observations":
			key := op.Path[1]
			old, ok := before.Observations[key]
			oldValue, newValue, exists = old, after.Observations[key], ok
		default:
			if err := writeOp(op); err != nil {
				return 0, err
			}
			continue
		}
		raw, err := json.Marshal(newValue)
		if err != nil {
			return 0, err
		}
		if !exists {
			// Both old maps are nonempty. Count the new member's comma and colon.
			size += len(appendJSONString(nil, op.Path[1])) + 2 + len(raw)
			op.Value = raw
			if err := writeOp(op); err != nil {
				return 0, err
			}
			continue
		}
		old, err := json.Marshal(oldValue)
		if err != nil {
			return 0, err
		}
		size += len(raw) - len(old)
		changes, err := diffRaw(old, raw, op.Path, nil)
		if err != nil {
			return 0, err
		}
		for _, change := range changes {
			if err := writeOp(change); err != nil {
				return 0, err
			}
		}
	}
	if first {
		_, _ = out.WriteString("null")
	} else {
		_ = out.WriteByte(']')
	}
	_, _ = out.WriteString("}\n")
	return size, out.Flush()
}
