package usage

import "testing"

func TestShippedPriceRowsPreserveExistingRates(t *testing.T) {
	for _, tc := range []struct {
		model string
		rates Rates
	}{
		{"claude-opus-5-5", Rates{Input: 4, CacheRead: .2, CacheWrite: 5, CacheWrite1h: 8, Output: 20}},
		{"claude-fable-5-2", Rates{Input: 8, CacheRead: .2, CacheWrite: 10, CacheWrite1h: 16, Output: 40}},
		{"claude-sonnet-5-5", Rates{Input: 2, CacheRead: .1, CacheWrite: 2.5, CacheWrite1h: 4, Output: 10}},
		{"claude-haiku-5-5", Rates{Input: .1, CacheRead: .01, CacheWrite: .125, CacheWrite1h: .2, Output: .5}},
		{"gpt-6.2-astra", Rates{Input: 8, CacheRead: .4, CacheWrite: 10, CacheWrite1h: 10, Output: 40}},
		{"gpt-6.2-sol", Rates{Input: 2, CacheRead: .1, CacheWrite: 2.5, CacheWrite1h: 2.5, Output: 10}},
		{"gpt-6.1-terra", Rates{Input: 1, CacheRead: .05, CacheWrite: 1.25, CacheWrite1h: 1.25, Output: 5}},
	} {
		t.Run(tc.model, func(t *testing.T) {
			price, ok := shipped.lookup(tc.model)
			if !ok || price.Rates != tc.rates {
				t.Fatalf("rates = %+v, %v; want %+v", price.Rates, ok, tc.rates)
			}
			counts, _ := shipped.price(event{model: tc.model, Counts: Counts{In: 1_000}})
			if counts.Cost == nil || *counts.Cost != tc.rates.Input/1000 || counts.Unpriced != 0 {
				t.Errorf("one thousand input tokens cost %v with %d unpriced; want %v", counts.Cost, counts.Unpriced, tc.rates.Input/1000)
			}
		})
	}
}

func TestShippedPriceRowsPriceAddedModels(t *testing.T) {
	for _, tc := range []struct {
		model string
		input float64
	}{
		{"claude-opus-5", 5}, {"claude-opus-4-8", 5}, {"claude-opus-4-5", 5},
		{"claude-fable-5-1", 10}, {"claude-fable-5", 10}, {"claude-sonnet-5", 2},
		{"gpt-5.5", 5}, {"gpt-5.5-pro", 30}, {"kimi-k3.1-pro", 2}, {"glm-5.3-flash", .15},
		{"glm-5.2", 1.4}, {"qwen3.8-27b", .5},
	} {
		t.Run(tc.model, func(t *testing.T) {
			price, ok := shipped.lookup(tc.model)
			if !ok || price.Input != tc.input || price.Source == "" || price.Checked == "" || price.Kind == "" {
				t.Fatalf("price row = %+v, %v; want input %v, source, checked and kind", price, ok, tc.input)
			}
			counts, _ := shipped.price(event{model: tc.model, Counts: Counts{In: 1_000}})
			if counts.Cost == nil || *counts.Cost != tc.input/1000 || counts.Unpriced != 0 {
				t.Errorf("one thousand input tokens cost %v with %d unpriced; want %v", counts.Cost, counts.Unpriced, tc.input/1000)
			}
		})
	}
	price, ok := shipped.lookup("gpt-5.5-pro")
	if !ok || price.CacheRead != 30 || price.CacheWrite != 30 || price.Over == nil || price.Over.Input != 60 || price.Over.Output != 270 {
		t.Errorf("gpt-5.5-pro tiers = %+v, %v", price, ok)
	}
	counts, _ := shipped.price(event{model: "gpt-5.5-pro", prompt: 300_000, Counts: Counts{In: 1_000}})
	if counts.Cost == nil || *counts.Cost != .06 {
		t.Errorf("gpt-5.5-pro over-tier input cost = %v; want .06", counts.Cost)
	}
	open, ok := shipped.lookup("glm-5.3-flash")
	if !ok || open.Kind != "public API equivalent" || open.Note == "" {
		t.Errorf("open-model metadata = %+v, %v", open, ok)
	}
}

func TestLookupAcceptsHostedPublicModelName(t *testing.T) {
	for _, tc := range []struct {
		model, match string
	}{
		{"acme-host/orgname-glm-5.3-flash", "glm-5.3-flash"},
		{"acme-host/kimi-k3.1-pro", "kimi-k3.1-pro"},
		{"acme-host/orgname-qwen3.8-27b", "qwen3.8-27b"},
	} {
		price, ok := shipped.lookup(tc.model)
		if !ok || price.Match != tc.match {
			t.Errorf("lookup(%q) = %q, %v; want %q", tc.model, price.Match, ok, tc.match)
		}
	}
}

func TestHostedRowSuffixListAllowsOnlyNamedDeployment(t *testing.T) {
	for _, price := range shipped.Models {
		if len(price.Suffixes) != 0 {
			t.Errorf("shipped row %q carries deployment suffixes %q", price.Match, price.Suffixes)
		}
	}
	prices := Prices{Models: []Price{{Match: "glm-5.3-flash", Kind: "public API equivalent", Suffixes: []string{"-x1"}}}}
	if _, ok := prices.lookup("acme-host/orgname-glm-5.3-flash-x1"); !ok {
		t.Error("allowed deployment suffix did not match")
	}
	if _, ok := prices.lookup("acme-host/orgname-glm-5.3-flash-turbo"); ok {
		t.Error("unknown deployment suffix matched")
	}
}

func TestHostedRowsRejectUnknownSuffixes(t *testing.T) {
	for _, model := range []string{"acme-host/kimi-k3.1-pro-turbo", "glm-5.2.1", "orgname-glm-5.2-flash", "acme-host/orgname-qwen3.8-27b-east", "acme-host/orgname-glm-5.3-flash-x1"} {
		if price, ok := shipped.lookup(model); ok {
			t.Errorf("lookup(%q) matched %q; unknown tier must stay unpriced", model, price.Match)
		}
	}
}

func TestListPriceRowsKeepPrefixOnly(t *testing.T) {
	for _, model := range []string{"acme-host/claude-opus-5-5", "orgname-gpt-5.5-east"} {
		if price, ok := shipped.lookup(model); ok {
			t.Errorf("lookup(%q) matched list-price row %q inside a hosted id", model, price.Match)
		}
	}
}

func TestBaseRowsAcceptOnlyExactIDOrDateSuffix(t *testing.T) {
	for _, tc := range []struct {
		model, match string
	}{
		{"claude-opus-5", "claude-opus-5"},
		{"claude-opus-5-20260101", "claude-opus-5"},
		{"claude-opus-5@20260101", "claude-opus-5"},
		{"claude-fable-5", "claude-fable-5"},
		{"claude-fable-5-20260101", "claude-fable-5"},
		{"claude-sonnet-5", "claude-sonnet-5"},
		{"claude-sonnet-5-20260101", "claude-sonnet-5"},
		{"claude-fable-5-1", "claude-fable-5-1"},
		{"claude-fable-5-2", "claude-fable-5-2"},
	} {
		price, ok := shipped.lookup(tc.model)
		if !ok || price.Match != tc.match {
			t.Errorf("lookup(%q) = %q, %v; want %q", tc.model, price.Match, ok, tc.match)
		}
	}
	for _, model := range []string{"claude-opus-5-99", "claude-fable-5-3", "claude-sonnet-5-99", "claude-fable-5-20260101-extra"} {
		if price, ok := shipped.lookup(model); ok {
			t.Errorf("lookup(%q) matched %q; want unpriced future or invalid variant", model, price.Match)
		}
	}
}

// Regression (agent-message-queue-szmf): a new model family name such as
// claude-opus-5-50 must not match a shorter peer like claude-opus-5-5 by
// bare string prefix; pricing that does so silently down-bills the newer
// family. Boundary is exact match or a delimiter (-, @, :, ., /).
func TestLookupRefusesBarePrefixAcrossModelFamily(t *testing.T) {
	p := Prices{Models: []Price{
		{Match: "claude-opus-5-5", Rates: Rates{Input: 1}},
		{Match: "claude-haiku-5-5", Rates: Rates{Input: 1}},
	}}
	for _, tc := range []struct {
		name, model string
		want        bool
	}{
		{"exact match", "claude-opus-5-5", true},
		{"dated variant keeps dash", "claude-opus-5-5-2026-12-01", true},
		{"at boundary", "claude-opus-5-5@v2", true},
		{"colon boundary", "claude-opus-5-5:beta", true},
		{"dot boundary", "claude-opus-5-5.beta", true},
		{"slash boundary", "claude-opus-5-5/region", true},
		{"new family longer digit", "claude-opus-5-50", false},
		{"unrelated model", "claude-fable-5-2", false},
		{"empty model refuses", "", false},
		{"bare letter next char", "claude-opus-5-5b", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := p.lookup(tc.model)
			if ok != tc.want {
				t.Errorf("lookup(%q) ok = %v, want %v", tc.model, ok, tc.want)
			}
		})
	}
}
