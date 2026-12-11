package board

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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

// acquisitionJournal compares the normal wire representation of the board
// apart from its two history maps. A source acquisition can add messages or
// update their copy lists. An observation can also change on first bootstrap.
// Compaction and pruning use the full document writer.
func acquisitionJournal(before, after Snapshot) ([]byte, int, error) {
	ops, change, err := diffHotFields(before, after)
	if err != nil {
		return nil, 0, err
	}
	size := before.layout.encodedSize + change
	// Both old maps are nonempty. A new member therefore costs its quoted
	// key, colon, value and comma. Updates change only the value's size.
	member := func(field, key string, oldOK bool, oldValue, newValue any) error {
		path := []string{field, key}
		b, err := json.Marshal(newValue)
		if err != nil {
			return err
		}
		if !oldOK {
			k, _ := json.Marshal(key)
			size += len(k) + 2 + len(b)
			ops = append(ops, journalOp{Path: path, Value: b})
			return nil
		}
		a, err := json.Marshal(oldValue)
		if err != nil {
			return err
		}
		size += len(b) - len(a)
		ops, err = diffRaw(a, b, path, ops)
		return err
	}
	for _, key := range sortedKeys(after.changedMessages) {
		old, ok := before.Messages[key]
		next := after.Messages[key]
		old.Body, next.Body = "", ""
		if err := member("messages", key, ok, old, next); err != nil {
			return nil, 0, err
		}
	}
	var changed []string
	for key, next := range after.Observations {
		if old, ok := before.Observations[key]; !ok || old != next {
			changed = append(changed, key)
		}
	}
	sort.Strings(changed)
	for _, key := range changed {
		old, ok := before.Observations[key]
		if err := member("message_observations", key, ok, old, after.Observations[key]); err != nil {
			return nil, 0, err
		}
	}
	// diffRaw emits removed top-level fields first and then visits each
	// surviving field by key. Keep its existing order within each field.
	sort.SliceStable(ops, func(i, j int) bool {
		a, b := ops[i], ops[j]
		ad, bd := a.Delete && len(a.Path) == 1, b.Delete && len(b.Path) == 1
		if ad != bd {
			return ad
		}
		return a.Path[0] < b.Path[0]
	})
	record, err := json.Marshal(journalRecord{Generation: after.Generation, Ops: ops})
	return append(record, '\n'), size, err
}
