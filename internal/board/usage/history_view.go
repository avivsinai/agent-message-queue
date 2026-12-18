package usage

import (
	"bytes"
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
// replace them with project labels, seat labels, and opaque IDs.
type HistoryViewSnapshot struct {
	Schema     int               `json:"schema"`
	Merge      HistoryMerge      `json:"merge"`
	Pass       *edge.HistoryPass `json:"pass,omitempty"`
	SourceTime time.Time         `json:"source_time"`
	ErrorCodes []string          `json:"error_codes"`
}

// ValidateHistoryView rejects a partial or invalid view before it replaces a
// last-good file. It does not scan records or alter the index.
func ValidateHistoryView(view HistoryViewSnapshot) error {
	if view.Schema != HistoryViewSchema {
		return errors.New("history view: unknown schema")
	}
	if view.SourceTime.IsZero() {
		return errors.New("history view: missing source time")
	}
	if view.Merge.Stats.Rows < 0 || view.Merge.Stats.Rows > 0 && len(view.Merge.Buckets) == 0 {
		return errors.New("history view: invalid response count")
	}
	if view.Pass != nil {
		if err := view.Pass.Validate(); err != nil {
			return err
		}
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
	var view HistoryViewSnapshot
	if err := json.Unmarshal(data, &view); err != nil {
		return HistoryViewSnapshot{}, err
	}
	if err := ValidateHistoryView(view); err != nil {
		return HistoryViewSnapshot{}, err
	}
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
// key and session are decoded. The caller must verify old's bytes and schema.
// Any malformed input or inconsistent delta returns an error before publish.
// Delta and old bucket arrays must both use the full merge's sort order.
// The caller sets delta.PreviousBuckets to its last full view's bucket count.
func SpliceHistoryView(w io.Writer, old io.Reader, head HistoryViewSnapshot, delta HistoryMergeDelta) error {
	if head.Merge.Buckets != nil || head.Merge.Stats.Pending {
		return errors.New("history view: invalid splice head")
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
	dec := json.NewDecoder(old)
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
	written, oldIndex := 0, 0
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
				if err := json.Unmarshal(raw, &key); err != nil {
					return fmt.Errorf("history view: splice bucket key: %w", err)
				}
				oldIndex++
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
			if err := json.Unmarshal(raw, &key); err != nil {
				return fmt.Errorf("history view: splice bucket key: %w", err)
			}
			oldIndex++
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
	// Stats.Rows counts responses, not hour buckets. Verify the old bucket
	// count before allowing the atomic writer to replace the verified view.
	if oldIndex != delta.PreviousBuckets {
		return fmt.Errorf("history view: splice bucket count disagreement: old %d, expected %d", oldIndex, delta.PreviousBuckets)
	}
	if delta.WrittenBuckets != nil {
		*delta.WrittenBuckets = written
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
