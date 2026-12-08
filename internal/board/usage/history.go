package usage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
}

// HistoryMerge is a machine-wide merged view of retained local records.
type HistoryMerge struct {
	Buckets []HistoryBucket
	Stats   HistoryMergeStats
}

// HistoryMerger caches the merged result by durable index revision and the
// model-family inputs used to resolve account-split bare aliases.
type HistoryMerger struct {
	store    edge.HistoryPersistence
	revision uint64
	families string
	buckets  []HistoryBucket
	rows     int
}

func NewHistoryMerger(store edge.HistoryPersistence) *HistoryMerger {
	return &HistoryMerger{store: store}
}

type historySelection struct {
	path, harness string
	strings       []string
	row           edge.HistoryRow
}

// Merge resolves one newest row per id before any hour is constructed. An
// equal-time tie goes to the greater path, independent of disk insertion order.
func (m *HistoryMerger) Merge(prices Prices) (HistoryMerge, error) {
	index, err := m.store.LoadIndex()
	if err != nil {
		return HistoryMerge{}, err
	}
	families, err := historyClassifiers(prices)
	if err != nil {
		return HistoryMerge{}, err
	}
	if m.buckets != nil && m.revision == index.Revision && m.families == families {
		return HistoryMerge{Buckets: m.buckets, Stats: HistoryMergeStats{CacheHit: true, Rows: m.rows}}, nil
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
			if !ok || row.At > previous.row.At || row.At == previous.row.At && path > previous.path {
				selected[row.Hash] = historySelection{path: path, harness: record.File.Harness, strings: record.Strings, row: row}
			}
		}
	}
	family := historyModelFamilies(prices, selected)
	groups := map[string]*HistoryBucket{}
	for _, row := range selected {
		session := resolveString(row.strings, row.row.Refs[0])
		cwd := resolveString(row.strings, row.row.Refs[1])
		model := resolveString(row.strings, row.row.Refs[2])
		harness := row.harness
		model = baseModelID(model, harness == "pi")
		fullySpecific := false
		if fallback, bare := prices.Families[model]; bare {
			model, fullySpecific = fallback, true
		}
		_, known := prices.lookup(model)
		if resolution, ok := family[historyFamilyKey(session, historyFamilyName(baseModelID(resolveString(row.strings, row.row.Refs[2]), harness == "pi"), prices))]; ok && (fullySpecific || !known) {
			harness, model = resolution.harness, resolution.model
		}
		counts, _ := prices.price(event{model: model, prompt: row.row.Prompt, Counts: countsFromHistoryRow(row.row)})
		at := time.Unix(0, row.row.At).UTC().Truncate(time.Hour)
		key := strings.Join([]string{at.Format(time.RFC3339Nano), model, cwd, session, harness, boolString(row.row.Subagent), counts.CostKind}, "\x00")
		bucket := groups[key]
		if bucket == nil {
			bucket = &HistoryBucket{Time: at, Model: model, Cwd: cwd, Session: session, Harness: harness, Subagent: row.row.Subagent, CostKind: counts.CostKind}
			groups[key] = bucket
		}
		bucket.Prompt += row.row.Prompt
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
		if !a.Time.Equal(b.Time) {
			return a.Time.Before(b.Time)
		}
		return fmt.Sprint(a.Model, a.Cwd, a.Session, a.Harness, a.Subagent, a.CostKind) < fmt.Sprint(b.Model, b.Cwd, b.Session, b.Harness, b.Subagent, b.CostKind)
	})
	m.revision, m.families, m.buckets, m.rows = index.Revision, families, buckets, len(selected)
	return HistoryMerge{Buckets: buckets, Stats: HistoryMergeStats{Elapsed: time.Since(start), Rows: len(selected)}}, nil
}

func resolveString(values []string, ref uint32) string {
	if int(ref) >= len(values) {
		return ""
	}
	return values[ref]
}

func countsFromHistoryRow(row edge.HistoryRow) Counts {
	return Counts{In: row.Counts[0], Out: row.Counts[1], CacheRead: row.Counts[2], CacheWrite: row.Counts[3] + row.Counts[4], CacheWrite1h: row.Counts[4], Cost: row.Cost, CostKind: historyCostKind(row.CostKind)}
}

func historyCostKind(kind uint8) string {
	if kind == 1 {
		return "catalog estimate"
	}
	if kind == 2 {
		return "provider-billed"
	}
	return ""
}

func boolString(value bool) string {
	if value {
		return "1"
	}
	return "0"
}

type historyModelFamily struct {
	harness, model string
}

func historyClassifiers(prices Prices) (string, error) {
	data, err := json.Marshal(prices)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// historyModelFamilies keeps the most recent priced full id for each
// session and family. A bare alias without such a row uses the table fallback.
func historyModelFamilies(prices Prices, selected map[uint64]historySelection) map[string]historyModelFamily {
	type candidate struct {
		model, path string
		at          int64
	}
	latest := map[string]candidate{}
	harnesses := map[string]string{}
	for _, selected := range selected {
		harness := selected.harness
		model := baseModelID(resolveString(selected.strings, selected.row.Refs[2]), harness == "pi")
		if _, bare := prices.Families[model]; bare {
			continue
		}
		family := historyFamilyName(model, prices)
		if _, known := prices.lookup(model); family == "" || !known {
			continue
		}
		session := resolveString(selected.strings, selected.row.Refs[0])
		key := historyFamilyKey(session, family)
		current := candidate{model: model, path: selected.path, at: selected.row.At}
		previous, ok := latest[key]
		if !ok || current.at > previous.at || current.at == previous.at && current.path > previous.path {
			latest[key] = current
			harnesses[key] = harness
		}
	}
	result := map[string]historyModelFamily{}
	for key, candidate := range latest {
		result[key] = historyModelFamily{harness: harnesses[key], model: candidate.model}
	}
	return result
}

func historyFamilyName(model string, prices Prices) string {
	if _, ok := prices.Families[model]; ok {
		return model
	}
	for bare := range prices.Families {
		if model != bare && strings.Contains("-"+model+"-", "-"+bare+"-") {
			return bare
		}
	}
	return ""
}

func historyFamilyKey(session, family string) string {
	if family == "" {
		return ""
	}
	return session + "\x00" + family
}
