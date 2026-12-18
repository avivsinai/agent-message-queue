package usage

import (
	"bytes"
	"encoding/json"
	"errors"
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
	view.Merge.Buckets = nil
	var frame bytes.Buffer
	if err := json.NewEncoder(&frame).Encode(view); err != nil {
		return err
	}
	// Buckets is the first member of the merge, so its first null is the cut.
	before, after, ok := bytes.Cut(frame.Bytes(), []byte(`"Buckets":null`))
	if !ok {
		return errors.New("history view: missing buckets field")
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
	_, err := buf.WriteTo(w)
	return err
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
