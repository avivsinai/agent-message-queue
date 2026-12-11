package usage

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// HistoryBucket is one deduplicated response group. Time is the UTC hour.
type HistoryBucket struct {
	Time     time.Time
	Model    string
	Cwd      string
	Session  string
	Harness  string
	Subagent bool
	Prompt   int64
	Counts   Counts
	CostKind string
}

// HistoryMergeStats makes a merge's cache and memory cost observable.
type HistoryMergeStats struct {
	Elapsed  time.Duration
	CacheHit bool
	Rows     int
	// Pending means the index is not ready. Show the last good buckets when
	// CacheHit is true, otherwise show collecting instead of an empty total.
	Pending bool
	// Revision and More describe the durable index behind this result,
	// including a pending index whose buckets are the last good merge.
	Revision uint64
	More     bool
	// Full marks a readable capacity-limited subset, never a complete zero.
	Full           bool
	UnindexedFiles int
}

// HistoryMerge is a machine-wide merged view of retained local records.
type HistoryMerge struct {
	Buckets []HistoryBucket
	// Responses is the same deduplicated evidence before hour bucketing.
	// The compact index has no response or request IDs, so those fields stay
	// empty. Native session IDs stay in memory and never enter persisted JSON.
	Responses map[SessionRef][]edge.HistoryLine `json:"-"`
	Stats     HistoryMergeStats
}

// HistoryMerger caches the merged result by durable index revision and the
// complete effective price configuration. Calls on one merger must be
// serialized, and returned buckets must be treated as read-only.
type HistoryMerger struct {
	store      edge.HistoryPersistence
	revision   uint64
	priceHash  string
	buckets    []HistoryBucket
	responses  map[SessionRef][]edge.HistoryLine
	listPrices bool
	rows       int
	more       bool
	full       bool
	unindexed  int
}

func NewHistoryMerger(store edge.HistoryPersistence) *HistoryMerger {
	return &HistoryMerger{store: store}
}

type historySelection struct {
	path, harness  string
	strings        [3]string // session, cwd, model
	at, prompt     int64
	counts         [5]int64
	subagent       bool
	unknownVersion bool
	cost           float64
	hasCost        bool
	costKind       uint8
}

// Merge resolves one newest row per id before any hour is constructed. An
// equal-time tie goes to the greater path, independent of disk insertion order.
func (m *HistoryMerger) Merge(prices Prices) (HistoryMerge, error) {
	return m.merge(prices, false)
}

// MergeListPrices prices every deduplicated response from the effective
// table. Recorded provider costs and their cost kinds never enter this view.
func (m *HistoryMerger) MergeListPrices(prices Prices) (HistoryMerge, error) {
	return m.merge(prices, true)
}

func (m *HistoryMerger) merge(prices Prices, listPrices bool) (HistoryMerge, error) {
	index, err := m.store.LoadIndex()
	if errors.Is(err, edge.ErrHistoryPending) {
		cached := m.buckets != nil && m.listPrices == listPrices
		out := HistoryMerge{Stats: HistoryMergeStats{Pending: true, Revision: index.Revision, More: index.More, Full: index.Full, UnindexedFiles: index.UnindexedFiles}}
		if cached {
			out.Buckets, out.Responses, out.Stats.Rows, out.Stats.CacheHit = m.buckets, m.responses, m.rows, true
		}
		return out, nil
	}
	if err != nil {
		return HistoryMerge{}, err
	}
	priceHash, err := historyPriceHash(prices)
	if err != nil {
		return HistoryMerge{}, err
	}
	if m.buckets != nil && m.listPrices == listPrices && m.revision == index.Revision && m.priceHash == priceHash {
		return HistoryMerge{Buckets: m.buckets, Responses: m.responses, Stats: HistoryMergeStats{CacheHit: true, Rows: m.rows, Revision: m.revision, More: m.more, Full: m.full, UnindexedFiles: m.unindexed}}, nil
	}
	start := time.Now()
	paths := make([]string, 0, len(index.Files))
	for path := range index.Files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	selected := map[uint64]historySelection{}
	for _, path := range paths {
		file := index.Files[path]
		record, found, err := m.store.LoadRecord(path)
		if err != nil {
			return HistoryMerge{}, fmt.Errorf("history record: %w", err)
		}
		if !found {
			if file.Missing {
				continue
			}
			return HistoryMerge{}, fmt.Errorf("history record missing")
		}
		for _, row := range record.Rows {
			previous, ok := selected[row.Hash]
			if !ok || row.At > previous.at || row.At == previous.at && path > previous.path {
				selection := historySelection{path: path, harness: record.File.Harness,
					strings: [3]string{resolveString(record.Strings, row.Refs[0]), resolveString(record.Strings, row.Refs[1]), resolveString(record.Strings, row.Refs[2])},
					at:      row.At, prompt: row.Prompt, counts: row.Counts, subagent: row.Subagent, unknownVersion: row.UnknownVersion, costKind: row.CostKind}
				if row.Cost != nil {
					selection.hasCost, selection.cost = true, *row.Cost
				}
				selected[row.Hash] = selection
			}
		}
	}
	family := historyModelFamilies(prices, selected)
	groups := map[string]*HistoryBucket{}
	var responses map[SessionRef][]edge.HistoryLine
	if !listPrices {
		responses = map[SessionRef][]edge.HistoryLine{}
	}
	for _, row := range selected {
		session, cwd, model := row.strings[0], row.strings[1], row.strings[2]
		harness := row.harness
		model = baseModelID(model, harness == "pi")
		wasAlias := false
		if fallback, bare := prices.Families[model]; bare {
			model, wasAlias = fallback, true
		}
		// A response keeps its harness; aliases resolve only within that harness.
		if resolved, ok := family[historyFamilyKey(harness, session, historyFamilyName(baseModelID(row.strings[2], harness == "pi"), prices))]; ok && wasAlias {
			model = resolved
		}
		counts := historyRowCounts(row.counts)
		if row.unknownVersion {
			// Keep the same unpriced-token accounting as the live reader.
			counts.Unpriced = counts.In + counts.CacheRead + counts.CacheWrite + counts.Out
		} else {
			if row.hasCost && !listPrices {
				cost := row.cost
				counts.Cost = &cost
				switch row.costKind {
				case 1:
					counts.CostKind = "catalog estimate"
				case 2:
					counts.CostKind = "provider-billed"
				}
			}
			historyCosts := counts
			if listPrices {
				historyCosts.Cost, historyCosts.CostKind = nil, ""
			}
			counts, _ = prices.price(event{model: model, prompt: row.prompt, Counts: historyCosts})
		}
		at := time.Unix(0, row.at).UTC()
		if !listPrices {
			ref := SessionRef{Harness: harness, ID: session}
			responses[ref] = append(responses[ref], edge.HistoryLine{Session: session, At: at, Model: model,
				Counts: historyCounts(counts), UnknownVersion: row.unknownVersion})
		}
		at = at.Truncate(time.Hour)
		key := strings.Join([]string{at.Format(time.RFC3339Nano), model, cwd, session, harness, boolString(row.subagent), counts.CostKind}, "\x00")
		bucket := groups[key]
		if bucket == nil {
			bucket = &HistoryBucket{Time: at, Model: model, Cwd: cwd, Session: session, Harness: harness, Subagent: row.subagent, CostKind: counts.CostKind}
			bucket.Counts.CostKind = counts.CostKind
			groups[key] = bucket
		}
		bucket.Prompt += row.prompt
		bucket.Counts.In += counts.In
		bucket.Counts.Out += counts.Out
		bucket.Counts.CacheRead += counts.CacheRead
		bucket.Counts.CacheWrite += counts.CacheWrite
		bucket.Counts.CacheWrite1h += counts.CacheWrite1h
		bucket.Counts.Unpriced += counts.Unpriced
		if counts.Cost != nil {
			if bucket.Counts.Cost == nil {
				zero := 0.0
				bucket.Counts.Cost = &zero
			}
			*bucket.Counts.Cost += *counts.Cost
		}
	}
	buckets := make([]HistoryBucket, 0, len(groups))
	for _, group := range groups {
		buckets = append(buckets, *group)
	}
	sort.Slice(buckets, func(i, j int) bool {
		a, b := buckets[i], buckets[j]
		if order := a.Time.Compare(b.Time); order != 0 {
			return order < 0
		}
		for _, pair := range [][2]string{{a.Model, b.Model}, {a.Cwd, b.Cwd}, {a.Session, b.Session}, {a.Harness, b.Harness}, {a.CostKind, b.CostKind}} {
			if order := cmp.Compare(pair[0], pair[1]); order != 0 {
				return order < 0
			}
		}
		if a.Subagent != b.Subagent {
			return !a.Subagent
		}
		return false
	})
	m.revision, m.priceHash, m.buckets, m.responses, m.rows, m.listPrices = index.Revision, priceHash, buckets, responses, len(selected), listPrices
	m.more, m.full, m.unindexed = index.More, index.Full, index.UnindexedFiles
	return HistoryMerge{Buckets: buckets, Responses: responses, Stats: HistoryMergeStats{Elapsed: time.Since(start), Rows: len(selected), Revision: index.Revision, More: index.More, Full: index.Full, UnindexedFiles: index.UnindexedFiles}}, nil
}

func resolveString(values []string, ref uint32) string {
	if int(ref) >= len(values) {
		return ""
	}
	return values[ref]
}

func historyRowCounts(row [5]int64) Counts {
	return Counts{In: row[0], Out: row[1], CacheRead: row[2], CacheWrite: row[3] + row[4], CacheWrite1h: row[4]}
}

func boolString(value bool) string {
	if value {
		return "1"
	}
	return "0"
}

func historyPriceHash(prices Prices) (string, error) {
	data, err := json.Marshal(prices)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// historyModelFamilies keeps the most recent priced full id for each
// harness, session and family. A bare alias without such a row uses the table fallback.
func historyModelFamilies(prices Prices, selected map[uint64]historySelection) map[string]string {
	type candidate struct {
		model, path string
		at          int64
	}
	latest := map[string]candidate{}
	for _, selected := range selected {
		harness := selected.harness
		model := baseModelID(selected.strings[2], harness == "pi")
		if _, bare := prices.Families[model]; bare {
			continue
		}
		family := historyFamilyName(model, prices)
		if _, known := prices.lookup(model); family == "" || !known {
			continue
		}
		session := selected.strings[0]
		key := historyFamilyKey(harness, session, family)
		current := candidate{model: model, path: selected.path, at: selected.at}
		previous, ok := latest[key]
		if !ok || current.at > previous.at || current.at == previous.at && current.path > previous.path {
			latest[key] = current
		}
	}
	result := map[string]string{}
	for key, candidate := range latest {
		result[key] = candidate.model
	}
	return result
}

func historyFamilyName(model string, prices Prices) string {
	if _, ok := prices.Families[model]; ok {
		return model
	}
	best := ""
	for bare := range prices.Families {
		if model != bare && strings.Contains("-"+model+"-", "-"+bare+"-") &&
			(len(bare) > len(best) || len(bare) == len(best) && bare < best) {
			best = bare
		}
	}
	return best
}

func historyFamilyKey(harness, session, family string) string {
	if family == "" {
		return ""
	}
	return harness + "\x00" + session + "\x00" + family
}
