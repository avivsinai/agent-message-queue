package board

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"unicode/utf8"
)

type snapshotFieldSpec struct {
	name  string
	index []int
}

var (
	snapshotExactFields  map[string]snapshotFieldSpec
	snapshotFoldedFields map[string][]snapshotFieldSpec
)

func init() {
	t := reflect.TypeOf(Snapshot{})
	snapshotExactFields = make(map[string]snapshotFieldSpec, t.NumField())
	snapshotFoldedFields = make(map[string][]snapshotFieldSpec, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Name
		}
		spec := snapshotFieldSpec{name: name, index: f.Index}
		snapshotExactFields[name] = spec
		fold := strings.ToLower(name)
		snapshotFoldedFields[fold] = append(snapshotFoldedFields[fold], spec)
	}
}

func lookupSnapshotField(key string) (snapshotFieldSpec, bool) {
	if spec, ok := snapshotExactFields[key]; ok {
		return spec, true
	}
	if specs := snapshotFoldedFields[strings.ToLower(key)]; len(specs) == 1 {
		return specs[0], true
	}
	return snapshotFieldSpec{}, false
}

// replayJournalSnapshot decodes base and replays records directly into a typed
// Snapshot without encoding the full replayed JSON document or decoding
// untouched large map entries twice. It preserves exact raw-JSON field-presence,
// path, delete, array, validity, and size-bound semantics.
//
// When base uses legacySnapshotSchema, legacyFallback is true and callers fall
// back to raw byte replay so migrateLegacy can read doc.data.
func replayJournalSnapshot(base []byte, records []journalRecord, sizeLimit int) (head publicationHeader, state Snapshot, legacyFallback bool, err error) {
	topFields := make(map[string]json.RawMessage, 40)
	topOrder := make([]string, 0, 40)
	if err := scanJSONObject(base, func(key string, val []byte) error {
		if prev, exists := topFields[key]; exists {
			if !json.Valid(prev) {
				return errors.New("invalid json in overwritten top-level field")
			}
		} else {
			topOrder = append(topOrder, key)
		}
		topFields[key] = val
		return nil
	}); err != nil {
		return publicationHeader{}, Snapshot{}, false, err
	}

	if err := decodePublicationHeader(topFields, &head); err != nil {
		return publicationHeader{}, Snapshot{}, false, err
	}
	if head.Schema == legacySnapshotSchema {
		return head, Snapshot{}, true, nil
	}

	// Validate record generations and classify which top-level keys and map
	// subkeys the journal touches.
	topWholeTouched := make(map[string]bool)
	mapKeyTouched := make(map[string]map[string]bool)
	topTouched := make(map[string]bool)
	var selectiveOps map[string][]journalOp
	var generalOps []journalOp

	for i, r := range records {
		if r.Generation != head.Generation+uint64(i)+1 {
			return publicationHeader{}, Snapshot{}, false, fmt.Errorf("board journal generation %d does not follow %d", r.Generation, head.Generation+uint64(i))
		}
		for _, op := range r.Ops {
			if len(op.Path) == 0 {
				return publicationHeader{}, Snapshot{}, false, errors.New("journal op has an empty path")
			}
			topKey := op.Path[0]
			topTouched[topKey] = true
			if len(op.Path) == 1 {
				topWholeTouched[topKey] = true
				continue
			}
			sub := mapKeyTouched[topKey]
			if sub == nil {
				sub = make(map[string]bool)
				mapKeyTouched[topKey] = sub
			}
			sub[op.Path[1]] = true
		}
	}

	// Check whether any top-level key collides case-insensitively with a
	// selective map key; if so, route that key through the general jnode path.
	selectiveEligible := map[string]bool{
		"messages":             false,
		"message_observations": false,
		"source_facts":         false,
		"tasks":                false,
	}
	foldCounts := make(map[string]int, len(topFields))
	for k := range topFields {
		foldCounts[strings.ToLower(k)]++
	}
	for k := range selectiveEligible {
		raw, ok := topFields[k]
		if ok && topTouched[k] && !topWholeTouched[k] && kind(raw) == '{' && foldCounts[k] == 1 {
			selectiveEligible[k] = true
		}
	}

	// Partition ops into per-selective-map slices and general top-level ops.
	for _, r := range records {
		for _, op := range r.Ops {
			if selectiveEligible[op.Path[0]] {
				if selectiveOps == nil {
					selectiveOps = make(map[string][]journalOp, 4)
				}
				selectiveOps[op.Path[0]] = append(selectiveOps[op.Path[0]], op)
			} else {
				generalOps = append(generalOps, op)
			}
		}
	}

	// Build a minimal jnode containing only non-selective touched top-level
	// keys so generalOps run with exact jnode semantics.
	generalRoot := &jnode{obj: make(map[string]*jnode)}
	for k, raw := range topFields {
		if topTouched[k] && !selectiveEligible[k] {
			generalRoot.obj[k] = &jnode{raw: raw}
		}
	}
	for _, op := range generalOps {
		if err := generalRoot.apply(op); err != nil {
			return publicationHeader{}, Snapshot{}, false, err
		}
	}

	// Compute replayed top-level JSON size and decode every surviving top-level
	// field directly into state.
	sv := reflect.ValueOf(&state).Elem()
	totalBytes := 2 // '{' + '}'
	topCount := 0
	var fieldBuf bytes.Buffer

	decodeField := func(key string, raw []byte) error {
		spec, ok := lookupSnapshotField(key)
		if !ok {
			if !json.Valid(raw) {
				return fmt.Errorf("invalid json in field %q", key)
			}
			return nil
		}
		// Match encoding/json precedence: an exact key overrides a case-folded one.
		if key != spec.name {
			if _, hasExact := topFields[spec.name]; hasExact && !topTouched[spec.name] {
				if !json.Valid(raw) {
					return fmt.Errorf("invalid json in field %q", key)
				}
				return nil
			}
			if _, hasExact := generalRoot.obj[spec.name]; hasExact {
				if !json.Valid(raw) {
					return fmt.Errorf("invalid json in field %q", key)
				}
				return nil
			}
		}
		return json.Unmarshal(raw, sv.FieldByIndex(spec.index).Addr().Interface())
	}

	// 1. Untouched top-level fields: decode once directly from base slice.
	for _, k := range topOrder {
		if topTouched[k] {
			continue
		}
		raw := topFields[k]
		if err := decodeField(k, raw); err != nil {
			return publicationHeader{}, Snapshot{}, false, err
		}
		totalBytes += encodedEntryLen(k, raw)
		topCount++
	}

	// 2. Selective large maps: single pass over base slice; untouched entries
	// decode once directly into the map, touched entries replay via jnode.
	for _, k := range topOrder {
		if !selectiveEligible[k] {
			continue
		}
		raw := topFields[k]
		var mapBytes int
		var derr error
		switch k {
		case "messages":
			mapBytes, derr = decodeSelectiveMap(raw, mapKeyTouched[k], selectiveOps[k], &state.Messages)
		case "message_observations":
			mapBytes, derr = decodeSelectiveMap(raw, mapKeyTouched[k], selectiveOps[k], &state.Observations)
		case "source_facts":
			mapBytes, derr = decodeSelectiveMap(raw, mapKeyTouched[k], selectiveOps[k], &state.Facts)
		case "tasks":
			mapBytes, derr = decodeSelectiveMap(raw, mapKeyTouched[k], selectiveOps[k], &state.Tasks)
		}
		if derr != nil {
			return publicationHeader{}, Snapshot{}, false, derr
		}
		totalBytes += encodedKeyLen(k) + 1 + mapBytes
		topCount++
	}

	// 3. General touched top-level fields (usage, input, scalars, newly added
	// keys, whole-replaced fields): encode each small subtree once and decode.
	for _, k := range sortedKeys(generalRoot.obj) {
		node := generalRoot.obj[k]
		var raw []byte
		if node.obj == nil && node.arr == nil {
			raw = node.raw
		} else {
			fieldBuf.Reset()
			if err := node.encode(&fieldBuf); err != nil {
				return publicationHeader{}, Snapshot{}, false, err
			}
			raw = fieldBuf.Bytes()
		}
		if err := decodeField(k, raw); err != nil {
			return publicationHeader{}, Snapshot{}, false, err
		}
		totalBytes += encodedEntryLen(k, raw)
		topCount++
	}
	if topCount > 1 {
		totalBytes += topCount - 1
	}
	if sizeLimit > 0 && totalBytes > sizeLimit {
		return publicationHeader{}, Snapshot{}, false, errors.New("board snapshot bound exceeded")
	}
	return head, state, false, nil
}

func decodePublicationHeader(top map[string]json.RawMessage, head *publicationHeader) error {
	decode := func(name string, dst any) error {
		if raw, ok := top[name]; ok {
			return json.Unmarshal(raw, dst)
		}
		for k, raw := range top {
			if strings.EqualFold(k, name) {
				return json.Unmarshal(raw, dst)
			}
		}
		return nil
	}
	if err := decode("schema", &head.Schema); err != nil {
		return err
	}
	if err := decode("base_root", &head.BaseRoot); err != nil {
		return err
	}
	if err := decode("base_root_id", &head.BaseRootID); err != nil {
		return err
	}
	if err := decode("host_id", &head.HostID); err != nil {
		return err
	}
	if err := decode("project_id", &head.ProjectID); err != nil {
		return err
	}
	return decode("generation", &head.Generation)
}

func decodeSelectiveMap[V any](raw json.RawMessage, touched map[string]bool, ops []journalOp, dst *map[string]V) (int, error) {
	hint := len(touched)
	if est := len(raw) / 1024; est > hint {
		hint = est
	}
	m := make(map[string]V, hint)
	partial := &jnode{obj: make(map[string]*jnode, len(touched))}
	var untouchedBytes int
	var dupUntouched map[string]int

	if err := scanJSONObject(raw, func(key string, val []byte) error {
		if touched[key] {
			if prev, exists := partial.obj[key]; exists && !json.Valid(prev.raw) {
				return errors.New("invalid json in overwritten map entry")
			}
			partial.obj[key] = &jnode{raw: val}
			return nil
		}
		var elem V
		if err := json.Unmarshal(val, &elem); err != nil {
			return err
		}
		entryLen := encodedEntryLen(key, val)
		if _, exists := m[key]; exists {
			if dupUntouched == nil {
				dupUntouched = map[string]int{}
			}
			if prevLen, ok := dupUntouched[key]; ok {
				untouchedBytes -= prevLen
			}
			dupUntouched[key] = entryLen
		}
		untouchedBytes += entryLen
		m[key] = elem
		return nil
	}); err != nil {
		return 0, err
	}

	// If duplicate untouched keys occurred, compute exact size without double
	// counting the first occurrence; ordinary snapshots never have duplicates.
	if dupUntouched != nil {
		untouchedBytes = 0
		seen := make(map[string]int, len(m))
		_ = scanJSONObject(raw, func(key string, val []byte) error {
			if !touched[key] {
				seen[key] = encodedEntryLen(key, val)
			}
			return nil
		})
		for _, n := range seen {
			untouchedBytes += n
		}
	}

	for _, op := range ops {
		if err := partial.apply(journalOp{Path: op.Path[1:], Value: op.Value, Delete: op.Delete}); err != nil {
			return 0, err
		}
	}

	var buf bytes.Buffer
	touchedBytes := 0
	for key, node := range partial.obj {
		var val []byte
		if node.obj == nil && node.arr == nil {
			val = node.raw
		} else {
			buf.Reset()
			if err := node.encode(&buf); err != nil {
				return 0, err
			}
			val = buf.Bytes()
		}
		var elem V
		if err := json.Unmarshal(val, &elem); err != nil {
			return 0, err
		}
		m[key] = elem
		touchedBytes += encodedEntryLen(key, val)
	}

	*dst = m
	total := 2 + untouchedBytes + touchedBytes
	if len(m) > 1 {
		total += len(m) - 1
	}
	return total, nil
}

// scanJSONObject walks top-level key/value pairs of a JSON object without
// copying value bytes. Value slices point directly into data.
func scanJSONObject(data []byte, fn func(key string, val []byte) error) error {
	i := skipJSONWS(data, 0)
	if i >= len(data) || data[i] != '{' {
		return errors.New("expected JSON object")
	}
	i = skipJSONWS(data, i+1)
	if i >= len(data) {
		return errors.New("unexpected end of JSON object")
	}
	if data[i] == '}' {
		if skipJSONWS(data, i+1) != len(data) {
			return errors.New("trailing data after JSON object")
		}
		return nil
	}
	for {
		key, next, err := readJSONString(data, i)
		if err != nil {
			return err
		}
		i = skipJSONWS(data, next)
		if i >= len(data) || data[i] != ':' {
			return errors.New("expected ':' after JSON object key")
		}
		vStart := skipJSONWS(data, i+1)
		vEnd, err := skipJSONValue(data, vStart)
		if err != nil {
			return err
		}
		if err := fn(key, data[vStart:vEnd]); err != nil {
			return err
		}
		i = skipJSONWS(data, vEnd)
		if i >= len(data) {
			return errors.New("unexpected end of JSON object")
		}
		if data[i] == ',' {
			i = skipJSONWS(data, i+1)
			continue
		}
		if data[i] == '}' {
			if skipJSONWS(data, i+1) != len(data) {
				return errors.New("trailing data after JSON object")
			}
			return nil
		}
		return errors.New("expected ',' or '}' in JSON object")
	}
}

// scanJSONArray walks top-level elements of a JSON array without copying bytes.
func scanJSONArray(data []byte, fn func(val []byte) error) error {
	i := skipJSONWS(data, 0)
	if i >= len(data) || data[i] != '[' {
		return errors.New("expected JSON array")
	}
	i = skipJSONWS(data, i+1)
	if i >= len(data) {
		return errors.New("unexpected end of JSON array")
	}
	if data[i] == ']' {
		if skipJSONWS(data, i+1) != len(data) {
			return errors.New("trailing data after JSON array")
		}
		return nil
	}
	for {
		vStart := i
		vEnd, err := skipJSONValue(data, vStart)
		if err != nil {
			return err
		}
		if err := fn(data[vStart:vEnd]); err != nil {
			return err
		}
		i = skipJSONWS(data, vEnd)
		if i >= len(data) {
			return errors.New("unexpected end of JSON array")
		}
		if data[i] == ',' {
			i = skipJSONWS(data, i+1)
			continue
		}
		if data[i] == ']' {
			if skipJSONWS(data, i+1) != len(data) {
				return errors.New("trailing data after JSON array")
			}
			return nil
		}
		return errors.New("expected ',' or ']' in JSON array")
	}
}

func skipJSONWS(data []byte, i int) int {
	for i < len(data) {
		switch data[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func scanJSONStringBounds(data []byte, i int) (end int, hasEscape bool, err error) {
	if i >= len(data) || data[i] != '"' {
		return 0, false, errors.New("expected JSON string")
	}
	i++
	for i < len(data) {
		c := data[i]
		if c == '"' {
			return i + 1, hasEscape, nil
		}
		if c == '\\' {
			hasEscape = true
			i += 2
			if i > len(data) {
				return 0, false, errors.New("unterminated JSON string escape")
			}
			continue
		}
		if c < 0x20 {
			return 0, false, errors.New("unescaped control byte in JSON string")
		}
		i++
	}
	return 0, false, errors.New("unterminated JSON string")
}

func readJSONString(data []byte, i int) (string, int, error) {
	end, hasEscape, err := scanJSONStringBounds(data, i)
	if err != nil {
		return "", 0, err
	}
	if !hasEscape && utf8.Valid(data[i+1:end-1]) {
		return string(data[i+1 : end-1]), end, nil
	}
	var s string
	if err := json.Unmarshal(data[i:end], &s); err != nil {
		return "", 0, err
	}
	return s, end, nil
}

func skipJSONValue(data []byte, i int) (int, error) {
	if i >= len(data) {
		return 0, errors.New("unexpected end of JSON value")
	}
	switch data[i] {
	case '"':
		end, _, err := scanJSONStringBounds(data, i)
		return end, err
	case '{', '[':
		var stackBuf [64]byte
		stack := append(stackBuf[:0], data[i])
		i++
		for i < len(data) && len(stack) > 0 {
			switch data[i] {
			case '"':
				end, _, err := scanJSONStringBounds(data, i)
				if err != nil {
					return 0, err
				}
				i = end
			case '{', '[':
				stack = append(stack, data[i])
				i++
			case '}':
				if stack[len(stack)-1] != '{' {
					return 0, errors.New("mismatched '}' in JSON value")
				}
				stack = stack[:len(stack)-1]
				i++
			case ']':
				if stack[len(stack)-1] != '[' {
					return 0, errors.New("mismatched ']' in JSON value")
				}
				stack = stack[:len(stack)-1]
				i++
			default:
				i++
			}
		}
		if len(stack) != 0 {
			return 0, errors.New("unterminated JSON container")
		}
		return i, nil
	default:
		start := i
		for i < len(data) {
			switch data[i] {
			case ' ', '\t', '\r', '\n', ',', '}', ']':
				if i == start {
					return 0, errors.New("empty JSON literal")
				}
				return i, nil
			}
			i++
		}
		if i == start {
			return 0, errors.New("empty JSON literal")
		}
		return i, nil
	}
}

func encodedKeyLen(k string) int {
	for i := range len(k) {
		c := k[i]
		if c < 0x20 || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' || c >= 0x80 {
			b, _ := json.Marshal(k)
			return len(b)
		}
	}
	return len(k) + 2
}

func encodedEntryLen(k string, val []byte) int {
	return encodedKeyLen(k) + 1 + len(val)
}

func writeJSONKey(b *bytes.Buffer, k string) error {
	for i := range len(k) {
		c := k[i]
		if c < 0x20 || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' || c >= 0x80 {
			key, err := json.Marshal(k)
			if err != nil {
				return err
			}
			b.Write(key)
			return nil
		}
	}
	b.WriteByte('"')
	b.WriteString(k)
	b.WriteByte('"')
	return nil
}
