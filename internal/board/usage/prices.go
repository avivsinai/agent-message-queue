package usage

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// ListPrice is the cost kind of a figure computed from the price table: the
// list-price equivalent in US dollars, a measure for comparison, not a bill.
const ListPrice = "list-price equivalent"

// maxRate bounds a price in dollars per million tokens: no list price is
// near it, and a sum of rates below it stays finite.
const maxRate = 1_000_000

// Rates are the list prices of each token class, in US dollars per million
// tokens. CacheWrite1h prices the cache writes a harness recorded as 1-hour
// writes; the rest of the writes are priced at CacheWrite.
type Rates struct {
	Input, CacheRead, CacheWrite, CacheWrite1h, Output float64
}

// Price is the list price selected by Match. List rows keep the old prefix
// rule; public-API-equivalent rows also accept hosted organization prefixes.
// Dated accepts only the exact id or an eight-digit date suffix. A request
// whose prompt (input, cache reads and cache writes) is over OverPromptTokens
// is priced whole at Over.
type Price struct {
	Match string
	Rates
	OverPromptTokens int64
	Over             *Rates
	Source, Note     string
	Kind, Checked    string
	Dated            bool
	Suffixes         []string
}

// Prices is the price table. The longest Match accepted by a row prices a
// model id; a model no entry matches has no price.
type Prices struct {
	AsOf     string
	Models   []Price
	Families map[string]string
}

//go:embed prices.json
var shippedJSON []byte

// shipped is the table built into the binary: entries read from the
// vendors' own pricing pages, each with its source.
var shipped = mustPrices(shippedJSON)

func mustPrices(data []byte) Prices {
	var file struct {
		AsOf     string            `json:"as_of"`
		Families map[string]string `json:"families"`
		Models   []json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		panic("usage: prices.json: " + err.Error())
	}
	p := Prices{AsOf: file.AsOf, Families: file.Families}
	for i, raw := range file.Models {
		e, err := parsePrice(raw)
		if err != nil {
			panic(fmt.Sprintf("usage: prices.json: entry %d: %v", i, err))
		}
		p.Models = append(p.Models, e)
	}
	return p
}

type rawRates struct {
	Input        *float64 `json:"input"`
	CacheRead    *float64 `json:"cache_read"`
	CacheWrite   *float64 `json:"cache_write"`
	CacheWrite1h *float64 `json:"cache_write_1h"`
	Output       *float64 `json:"output"`
}

// rates checks each class: every class but cache_write_1h needs a price
// from 0 to maxRate, since a missing class would read as free; a missing
// cache_write_1h prices 1-hour writes at cache_write.
func (r rawRates) rates(prefix string) (Rates, error) {
	if r.CacheWrite1h == nil {
		r.CacheWrite1h = r.CacheWrite
	}
	for _, c := range []struct {
		name string
		v    *float64
	}{{"input", r.Input}, {"cache_read", r.CacheRead}, {"cache_write", r.CacheWrite}, {"cache_write_1h", r.CacheWrite1h}, {"output", r.Output}} {
		if c.v == nil || math.IsNaN(*c.v) || *c.v < 0 || *c.v > maxRate {
			return Rates{}, fmt.Errorf("%s%s needs a price from 0 to %d", prefix, c.name, maxRate)
		}
	}
	return Rates{Input: *r.Input, CacheRead: *r.CacheRead, CacheWrite: *r.CacheWrite, CacheWrite1h: *r.CacheWrite1h, Output: *r.Output}, nil
}

// parsePrice reads one price entry.
func parsePrice(raw json.RawMessage) (Price, error) {
	var e struct {
		Match string `json:"match"`
		rawRates
		OverPromptTokens int64     `json:"over_prompt_tokens"`
		Over             *rawRates `json:"over"`
		Source           string    `json:"source"`
		Note             string    `json:"note"`
		Kind             string    `json:"kind"`
		Checked          string    `json:"checked"`
		Dated            bool      `json:"dated"`
		Suffixes         []string  `json:"suffixes"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		return Price{}, err
	}
	if strings.TrimSpace(e.Match) == "" {
		return Price{}, errors.New("match is empty")
	}
	r, err := e.rates("")
	if err != nil {
		return Price{}, err
	}
	p := Price{Match: e.Match, Rates: r, Source: e.Source, Note: e.Note, Kind: e.Kind, Checked: e.Checked, Dated: e.Dated, Suffixes: e.Suffixes}
	if p.Kind == "" {
		p.Kind = "list"
	}
	switch {
	case e.OverPromptTokens < 0 || (e.OverPromptTokens > 0) != (e.Over != nil):
		return Price{}, errors.New("over_prompt_tokens and over go together")
	case e.Over != nil:
		over, err := e.Over.rates("over.")
		if err != nil {
			return Price{}, err
		}
		p.OverPromptTokens, p.Over = e.OverPromptTokens, &over
	}
	return p, nil
}

// with returns the table with the user's entries: an entry replaces the one
// with the same Match, or is added. Family fallbacks merge by bare model name.
func (p Prices) with(user []Price, families map[string]string) Prices {
	out := Prices{AsOf: p.AsOf, Models: append([]Price(nil), p.Models...)}
	out.Families = make(map[string]string, len(p.Families)+len(families))
	for name, model := range p.Families {
		out.Families[name] = model
	}
	for name, model := range families {
		out.Families[name] = model
	}
	for _, u := range user {
		replaced := false
		for i := range out.Models {
			if out.Models[i].Match == u.Match {
				out.Models[i], replaced = u, true
			}
		}
		if !replaced {
			out.Models = append(out.Models, u)
		}
	}
	return out
}

func (p Prices) lookup(model string) (Price, bool) {
	var best Price
	found := false
	for _, e := range p.Models {
		if !e.matches(model) {
			continue
		}
		if !found || len(e.Match) > len(best.Match) {
			best, found = e, true
		}
	}
	return best, found
}

func (p Price) matches(model string) bool {
	switch {
	case p.Dated:
		if model == p.Match {
			return true
		}
		if !strings.HasPrefix(model, p.Match) {
			return false
		}
		suffix := model[len(p.Match):]
		return len(suffix) == 9 && (suffix[0] == '-' || suffix[0] == '@') && isASCIIAllDigits(suffix[1:])
	case p.Kind == "public API equivalent":
		return isModelMatch(model, p.Match, p.Suffixes)
	default:
		return isModelPrefix(model, p.Match)
	}
}

// isModelPrefix reports whether model begins with prefix at a model-name
// boundary: a string equal to the prefix, or one that extends it with a
// delimiter. The table's dated and tier variants all use a delimiter;
// refusing the bare character prefix stops a new family like
// claude-opus-5-50 from matching claude-opus-5-5.
func isModelPrefix(model, prefix string) bool {
	if prefix == "" || !strings.HasPrefix(model, prefix) {
		return false
	}
	if len(model) == len(prefix) {
		return true
	}
	return modelDelimiter(model[len(prefix)])
}

// isModelMatch reports whether prefix occurs at model-name boundaries.
// Hosted model ids can carry an organization prefix or deployment suffix.
// Requiring delimiters on both sides stops claude-opus-5-50 from matching
// claude-opus-5-5, and stops a public model name inside a longer word.
func isModelMatch(model, prefix string, suffixes []string) bool {
	if prefix == "" {
		return false
	}
	for offset := 0; offset <= len(model)-len(prefix); {
		i := strings.Index(model[offset:], prefix)
		if i < 0 {
			return false
		}
		i += offset
		end := i + len(prefix)
		if i == 0 || modelDelimiter(model[i-1]) {
			remainder := model[end:]
			if remainder == "" || slices.Contains(suffixes, remainder) {
				return true
			}
		}
		offset = i + 1
	}
	return false
}

func modelDelimiter(b byte) bool {
	switch b {
	case '-', '@', ':', '.', '/':
		return true
	}
	return false
}

// baseModelID removes a harness's context-tier suffix and pi provider path.
// Organization prefixes around a public model name are left for isModelMatch.
func baseModelID(model string, pi bool) string {
	if i := strings.LastIndex(model, "["); i >= 0 && strings.HasSuffix(model, "]") {
		model = model[:i]
	}
	if pi {
		if i := strings.LastIndex(model, "/"); i >= 0 {
			model = model[i+1:]
		}
	}
	return model
}

// PriceHistoryLine gives a response without a recorded cost its list price. A
// history merge prices its rows in the same way.
func (p Prices) PriceHistoryLine(line edge.HistoryLine) edge.HistoryLine {
	if line.UnknownVersion || line.Counts.Cost != nil {
		return line
	}
	c := line.Counts
	priced, _ := p.price(event{model: line.Model, Counts: Counts{In: c.In, Out: c.Out, CacheRead: c.CacheRead, CacheWrite: c.CacheWrite, CacheWrite1h: c.CacheWrite1h}})
	line.Counts = historyCounts(priced)
	return line
}

// normalizeSessions resolves model aliases before any price lookup or model
// grouping. A bare family uses the most frequent full id of that family in
// the same root session, with the table fallback when the session has none.
func (p Prices) normalizeSessions(sessions []Session) {
	counts := map[string]map[string]map[string]int{}
	for i := range sessions {
		s := &sessions[i]
		if counts[s.ID] == nil {
			counts[s.ID] = map[string]map[string]int{}
		}
		for j := range s.events {
			s.events[j].model = baseModelID(s.events[j].model, s.Harness == Pi)
			model := s.events[j].model
			for bare := range p.Families {
				if model != bare && strings.Contains("-"+model+"-", "-"+bare+"-") {
					if counts[s.ID][bare] == nil {
						counts[s.ID][bare] = map[string]int{}
					}
					counts[s.ID][bare][model]++
				}
			}
		}
	}
	resolved := map[string]map[string]string{}
	for root, byFamily := range counts {
		resolved[root] = map[string]string{}
		for bare, fallback := range p.Families {
			best, bestN := fallback, 0
			for model, n := range byFamily[bare] {
				if n > bestN || n == bestN && model > best {
					best, bestN = model, n
				}
			}
			resolved[root][bare] = best
		}
	}
	for i := range sessions {
		s := &sessions[i]
		for _, events := range [][]event{s.events, s.turnEvents} {
			for j := range events {
				events[j].model = baseModelID(events[j].model, s.Harness == Pi)
				if full, ok := resolved[s.ID][events[j].model]; ok {
					events[j].model = full
				}
			}
		}
	}
}

// price gives an event its list-price equivalent independently of a
// harness-recorded amount. One event can have both amounts. Without a usable
// price-table row its tokens are unpriced and only the recorded amount stays.
func (p Prices) price(ev event) (Counts, bool) {
	ev.model = baseModelID(ev.model, false)
	if full, ok := p.Families[ev.model]; ok {
		ev.model = full
	}
	c := ev.Counts
	if c.Unpriced != 0 {
		c.ListPriceUnpriced = c.Unpriced
		c.CacheWrite5mUnpriced = c.CacheWrite5m
		c.CacheWrite1hUnpriced = c.CacheWrite1h
		return c, true
	}
	e, ok := p.lookup(ev.model)
	if !ok || ev.model == "" {
		c.ListPriceUnpriced = c.In + c.CacheRead + c.CacheWrite + c.Out
		c.CacheWrite5mUnpriced = c.CacheWrite5m
		c.CacheWrite1hUnpriced = c.CacheWrite1h
		if c.Cost == nil {
			c.Unpriced = c.ListPriceUnpriced
		}
		return c, false
	}
	if e.Over != nil && ev.incrementInput > e.OverPromptTokens {
		c.ListPriceUnpriced = c.In + c.CacheRead + c.CacheWrite + c.Out
		c.CacheWrite5mUnpriced = c.CacheWrite5m
		c.CacheWrite1hUnpriced = c.CacheWrite1h
		if c.Cost == nil {
			c.Unpriced = c.ListPriceUnpriced
		}
		return c, c.Cost == nil
	}
	prompt := ev.prompt
	if prompt == 0 {
		prompt = c.In + c.CacheRead + c.CacheWrite
	}
	r := e.Rates
	if e.Over != nil && ev.incrementInput == 0 && prompt > e.OverPromptTokens {
		r = *e.Over
	}
	cost := (float64(c.In)*r.Input + float64(c.CacheRead)*r.CacheRead + float64(c.CacheWrite-c.CacheWrite1h)*r.CacheWrite +
		float64(c.CacheWrite1h)*r.CacheWrite1h + float64(c.Out)*r.Output) / 1e6
	c.ListPrice, c.ListPriceKind = &cost, ListPrice
	if c.CacheWrite5m > 0 {
		v := float64(c.CacheWrite5m) * r.CacheWrite / 1e6
		c.CacheWrite5mListPrice = &v
	}
	if c.CacheWrite1h > 0 {
		v := float64(c.CacheWrite1h) * r.CacheWrite1h / 1e6
		c.CacheWrite1hListPrice = &v
	}
	if c.Cost == nil {
		native := cost
		c.Cost, c.CostKind = &native, c.ListPriceKind
	}
	return c, false
}
