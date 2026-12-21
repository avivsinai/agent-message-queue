package usage

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

const (
	HistoryViewSchema = 1
	// HistoryPublishInterval is the idle watch's history publication cadence.
	HistoryPublishInterval = 10 * time.Minute
)

// HistoryViewSnapshot is the derived local document shared by watch and
// serve processes. It is not a project snapshot or plan-facts payload.
// Cwd and Session stay inside the private history store; board projections
// replace them with project labels, seat labels, and opaque IDs. Pass is
// journal-owned and joined by the consumer; it is never persisted in a view.
type HistoryViewSnapshot struct {
	Schema        int               `json:"schema"`
	Merge         HistoryMerge      `json:"merge"`
	Pass          *edge.HistoryPass `json:"-"`
	HasLegacyPass bool              `json:"-"`
	SourceTime    time.Time         `json:"source_time"`
	ErrorCodes    []string          `json:"error_codes"`
}

// ValidateHistoryView rejects a partial or invalid view before it replaces a
// last-good file. It does not scan records or alter the index.
func ValidateHistoryView(view HistoryViewSnapshot) error {
	if view.Pass != nil {
		return errors.New("history view: pass belongs in the journal")
	}
	if view.Schema != HistoryViewSchema {
		return errors.New("history view: unknown schema")
	}
	if view.SourceTime.IsZero() {
		return errors.New("history view: missing source time")
	}
	if view.Merge.Stats.Rows < 0 || view.Merge.Stats.Rows > 0 && len(view.Merge.Buckets) == 0 {
		return errors.New("history view: invalid response count")
	}
	for _, code := range view.ErrorCodes {
		switch code {
		case "cache_read", "cache_write", "collection_error", "unsupported_version", "malformed", "history_recovered", "history_pending", "history_full", "merge_error":
		default:
			return errors.New("history view: invalid error code")
		}
	}
	for _, bucket := range view.Merge.Buckets {
		counts := bucket.Counts
		if counts.In < 0 || counts.Out < 0 || counts.CacheRead < 0 || counts.CacheWrite < 0 ||
			counts.CacheWrite1h < 0 || counts.CacheWrite1h > counts.CacheWrite || counts.Unpriced < 0 {
			return errors.New("history view: invalid token count")
		}
		if counts.Cost != nil && (math.IsNaN(*counts.Cost) || math.IsInf(*counts.Cost, 0)) {
			return errors.New("history view: non-finite cost")
		}
		if bucket.CostKind != "" && bucket.CostKind != ListPrice {
			return errors.New("history view: incompatible cost basis")
		}
		if counts.CostKind != bucket.CostKind || counts.Cost != nil && bucket.CostKind != ListPrice {
			return errors.New("history view: ambiguous cost basis")
		}
	}
	return nil
}

// DecodeHistoryView refuses an invalid cached view. Callers must keep a
// last-good model rather than treating this failure as an empty history.
func DecodeHistoryView(data []byte) (HistoryViewSnapshot, error) {
	var wire struct {
		HistoryViewSnapshot
		LegacyPass json.RawMessage `json:"pass"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return HistoryViewSnapshot{}, err
	}
	view := wire.HistoryViewSnapshot
	if err := ValidateHistoryView(view); err != nil {
		return HistoryViewSnapshot{}, err
	}
	// Mark legacy views that still embed a pass field so publication upgrades
	// them once and never uses them as an incremental splice source.
	view.HasLegacyPass = len(wire.LegacyPass) > 0
	view.SourceTime = view.SourceTime.UTC()
	for i := range view.Merge.Buckets {
		view.Merge.Buckets[i].Time = view.Merge.Buckets[i].Time.UTC()
	}
	return view, nil
}

func historyViewFrame(view HistoryViewSnapshot) (before, after []byte, err error) {
	view.Merge.Buckets = nil
	view.Merge.Delta = nil
	var frame bytes.Buffer
	if err := json.NewEncoder(&frame).Encode(view); err != nil {
		return nil, nil, err
	}
	// Buckets is the first member of the merge, so its first null is the cut.
	before, after, ok := bytes.Cut(frame.Bytes(), []byte(`"Buckets":null`))
	if !ok {
		return nil, nil, errors.New("history view: missing buckets field")
	}
	return before, after, nil
}

// WriteHistoryView validates and writes a compact JSON view (with trailing
// newline) to w. It writes the same bytes as json.Encoder.Encode of view, but
// encodes one bucket at a time instead of buffering the whole document.
func WriteHistoryView(w io.Writer, view HistoryViewSnapshot) error {
	if err := ValidateHistoryView(view); err != nil {
		return err
	}
	buckets := view.Merge.Buckets
	if len(buckets) == 0 {
		return json.NewEncoder(w).Encode(view)
	}
	before, after, err := historyViewFrame(view)
	if err != nil {
		return err
	}
	if _, err := w.Write(before); err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.WriteString(`"Buckets":[`)
	enc := json.NewEncoder(&buf)
	for i := range buckets {
		if i > 0 {
			buf.WriteByte(',')
		}
		if err := enc.Encode(&buckets[i]); err != nil {
			return err
		}
		buf.Truncate(buf.Len() - 1)
		if buf.Len() >= 32<<10 {
			if _, err := buf.WriteTo(w); err != nil {
				return err
			}
		}
	}
	buf.WriteByte(']')
	buf.Write(after)
	_, err = buf.WriteTo(w)
	return err
}

// SpliceHistoryView writes head with delta's buckets merged into old's
// verified bucket array. Kept bucket JSON is copied verbatim; only its sort
// key and session are decoded. Any malformed input, source whose trimmed
// SHA-256 differs from delta.PreviousRawHash, or inconsistent delta returns
// an error before publish. Delta and old bucket arrays must both use the full
// merge's sort order. The old bucket count is derived from the verified
// source, so a publisher never trusts a persisted count.
func SpliceHistoryView(w io.Writer, old io.Reader, head HistoryViewSnapshot, delta HistoryMergeDelta) error {
	// Validate the delta head's metadata (schema, source time, stats,
	// error codes) and each delta bucket with the same rules a full write
	// applies. The full-view Rows/Buckets coupling does not apply here: a
	// delta head carries only the changed sessions' buckets, so validate the
	// head with no buckets and the delta buckets independently. The output
	// Rows/Buckets coupling is enforced after splicing.
	if head.Merge.Buckets != nil || head.Merge.Stats.Pending {
		return errors.New("history view: invalid splice head")
	}
	headOnly := head
	headOnly.Merge.Buckets = nil
	headOnly.Merge.Delta = nil
	headOnly.Merge.Stats.Rows = 0
	if err := ValidateHistoryView(headOnly); err != nil {
		return fmt.Errorf("history view: splice head: %w", err)
	}
	bucketsOnly := head
	bucketsOnly.Merge.Buckets = delta.Buckets
	bucketsOnly.Merge.Delta = nil
	bucketsOnly.Merge.Stats.Rows = 0
	if err := ValidateHistoryView(bucketsOnly); err != nil {
		return fmt.Errorf("history view: splice buckets: %w", err)
	}
	for i, bucket := range delta.Buckets {
		if _, ok := delta.Replaced[SessionRef{Harness: bucket.Harness, ID: bucket.Session}]; !ok {
			return errors.New("history view: delta bucket outside replaced sessions")
		}
		if i > 0 && compareHistoryBuckets(delta.Buckets[i-1], bucket) >= 0 {
			return errors.New("history view: unsorted delta buckets")
		}
	}
	before, after, err := historyViewFrame(head)
	if err != nil {
		return err
	}
	// Hash the exact reopened source bytes while decoding them. A tee feeds
	// the same trimmed stream into SHA-256 so the spliced source is the file
	// the publisher verified, without buffering the old view.
	hash := sha256.New()
	tw := edge.NewTrimmedJSONHashWriter(hash)
	dec := json.NewDecoder(io.TeeReader(old, tw))
	for {
		token, err := dec.Token()
		if err != nil {
			return fmt.Errorf("history view: splice header: %w", err)
		}
		if token == json.Delim('{') {
			continue
		}
		key, ok := token.(string)
		if !ok {
			return errors.New("history view: invalid splice object")
		}
		if key == "pass" {
			return errors.New("history view: legacy view cannot be spliced")
		}
		if key == "merge" {
			break
		}
		var discard json.RawMessage
		if err := dec.Decode(&discard); err != nil {
			return fmt.Errorf("history view: splice header: %w", err)
		}
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return errors.New("history view: missing old merge object")
	}
	for {
		token, err := dec.Token()
		if err != nil {
			return fmt.Errorf("history view: splice merge: %w", err)
		}
		key, ok := token.(string)
		if !ok {
			return errors.New("history view: invalid splice merge")
		}
		if key == "Buckets" {
			break
		}
		var discard json.RawMessage
		if err := dec.Decode(&discard); err != nil {
			return fmt.Errorf("history view: splice merge: %w", err)
		}
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('[') {
		return errors.New("history view: missing old bucket array")
	}
	if _, err := w.Write(before); err != nil {
		return err
	}
	if _, err := io.WriteString(w, `"Buckets":[`); err != nil {
		return err
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	written := 0
	var lastKey *HistoryBucket
	writeBucket := func(bucket HistoryBucket, raw json.RawMessage) error {
		if lastKey != nil && compareHistoryBuckets(*lastKey, bucket) >= 0 {
			return errors.New("history view: splice bucket order or key collision")
		}
		if written > 0 {
			buf.WriteByte(',')
		}
		if raw != nil {
			buf.Write(raw)
		} else if err := encoder.Encode(&bucket); err != nil {
			return err
		} else {
			buf.Truncate(buf.Len() - 1)
		}
		key := bucket
		lastKey = &key
		written++
		if buf.Len() >= 32<<10 {
			_, err := buf.WriteTo(w)
			return err
		}
		return nil
	}
	var pending json.RawMessage
	var pendingKey HistoryBucket
	decodeKey := func(raw json.RawMessage) (HistoryBucket, error) {
		// Decode only the sort key and session, not the whole old bucket's
		// counts and cost structures.
		var k struct {
			Time     time.Time
			Model    string
			Cwd      string
			Session  string
			Harness  string
			Subagent bool
			CostKind string
		}
		if err := json.Unmarshal(raw, &k); err != nil {
			return HistoryBucket{}, fmt.Errorf("history view: splice bucket key: %w", err)
		}
		return HistoryBucket{Time: k.Time, Model: k.Model, Cwd: k.Cwd, Session: k.Session, Harness: k.Harness, Subagent: k.Subagent, CostKind: k.CostKind}, nil
	}
	for i := range delta.Buckets {
		for pending != nil || dec.More() {
			var raw json.RawMessage
			var key HistoryBucket
			if pending != nil {
				raw, key = pending, pendingKey
				pending = nil
			} else {
				if err := dec.Decode(&raw); err != nil {
					return fmt.Errorf("history view: splice bucket: %w", err)
				}
				var err error
				key, err = decodeKey(raw)
				if err != nil {
					return err
				}
			}
			order := compareHistoryBuckets(key, delta.Buckets[i])
			if order > 0 {
				pending, pendingKey = raw, key
				break
			}
			if _, replaced := delta.Replaced[SessionRef{Harness: key.Harness, ID: key.Session}]; replaced {
				continue
			}
			if order == 0 {
				return errors.New("history view: old bucket key collision")
			}
			if err := writeBucket(key, raw); err != nil {
				return err
			}
		}
		if err := writeBucket(delta.Buckets[i], nil); err != nil {
			return err
		}
	}
	for pending != nil || dec.More() {
		var raw json.RawMessage
		var key HistoryBucket
		if pending != nil {
			raw, key = pending, pendingKey
			pending = nil
		} else {
			if err := dec.Decode(&raw); err != nil {
				return fmt.Errorf("history view: splice bucket: %w", err)
			}
			var err error
			key, err = decodeKey(raw)
			if err != nil {
				return err
			}
		}
		if _, replaced := delta.Replaced[SessionRef{Harness: key.Harness, ID: key.Session}]; replaced {
			continue
		}
		if err := writeBucket(key, raw); err != nil {
			return err
		}
	}
	if token, err := dec.Token(); err != nil || token != json.Delim(']') {
		return errors.New("history view: unterminated old bucket array")
	}
	// Drain the rest of the merge object and root object so the tee hashes
	// every source byte, reject any legacy top-level pass field, and confirm
	// the reopened source is the file the publisher verified.
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return fmt.Errorf("history view: splice merge trailer: %w", err)
		}
		if _, ok := token.(string); !ok {
			return errors.New("history view: invalid splice merge trailer")
		}
		var discard json.RawMessage
		if err := dec.Decode(&discard); err != nil {
			return fmt.Errorf("history view: splice merge trailer: %w", err)
		}
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return errors.New("history view: unterminated old merge object")
	}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return fmt.Errorf("history view: splice trailer: %w", err)
		}
		key, ok := token.(string)
		if !ok {
			return errors.New("history view: invalid splice trailer")
		}
		if key == "pass" {
			return errors.New("history view: legacy view cannot be spliced")
		}
		var discard json.RawMessage
		if err := dec.Decode(&discard); err != nil {
			return fmt.Errorf("history view: splice trailer: %w", err)
		}
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return errors.New("history view: unterminated splice object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("history view: trailing splice data")
	}
	var gotHash [32]byte
	hash.Sum(gotHash[:0])
	if gotHash != delta.PreviousRawHash {
		return errors.New("history view: splice source digest mismatch")
	}
	// Match the full write's fail-closed rule: a view that reports responses
	// but yields no buckets is invalid and must not be published.
	if head.Merge.Stats.Rows > 0 && written == 0 {
		return errors.New("history view: invalid response count")
	}
	buf.WriteByte(']')
	buf.Write(after)
	if _, err := buf.WriteTo(w); err != nil {
		return err
	}
	return nil
}

// EncodeHistoryView validates a view before its atomic local write.
func EncodeHistoryView(view HistoryViewSnapshot) ([]byte, error) {
	if err := ValidateHistoryView(view); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if n := len(view.Merge.Buckets); n > 0 {
		buf.Grow(n*460 + 1024)
	}
	if err := json.NewEncoder(&buf).Encode(view); err != nil {
		return nil, err
	}
	raw := buf.Bytes()
	if len(raw) > 0 && raw[len(raw)-1] == '\n' {
		raw = raw[:len(raw)-1]
	}
	return raw, nil
}
