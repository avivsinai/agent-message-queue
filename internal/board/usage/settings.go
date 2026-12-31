package usage

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Settings is the "usage" key of the board's user configuration
// (~/.amq/board.json). Enabled false reads nothing.
type Settings struct {
	Enabled bool
	Config  Config
	// Hosts lists optional remote hosts to pull usage snapshots from during
	// amq-board sync. Only the user file may define host commands.
	Hosts []RemoteHostConfig
	// Warnings name the refused price, account, or host entries, which are ignored.
	Warnings []string
}

// LoadSettings reads the "usage" key of the board configuration at path.
// A missing file or key gives the defaults under home. Homes listed under
// "homes" are read in addition to the harness's default home, each as its
// own account; a home listed twice, or the default listed again, is read
// once. A home is absolute or starts with "~/". The budget takes a
// Go duration ("5s") and a byte size ("512MB"; KB, MB and GB are 1024-based,
// so the default 512MB is 512 << 20 bytes). Entries under "prices"."models"
// replace the shipped entry with the same match or add one; "families"
// replaces a bare-model fallback by name. A refused entry is a warning and
// is ignored, and never turns usage off.
func LoadSettings(path, home string) (Settings, error) {
	st := Settings{Enabled: true, Config: DefaultConfig(home)}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	var file struct {
		Usage *struct {
			Enabled *bool               `json:"enabled"`
			Homes   map[string][]string `json:"homes"`
			Budget  *struct {
				Wall  string `json:"wall"`
				Bytes string `json:"bytes"`
			} `json:"budget"`
			Prices   json.RawMessage            `json:"prices"`
			Accounts map[string]json.RawMessage `json:"accounts"`
			Hosts    []struct {
				Name    string          `json:"name"`
				Command json.RawMessage `json:"command"`
				Timeout string          `json:"timeout"`
				MaxAge  string          `json:"max_age"`
			} `json:"hosts"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return st, fmt.Errorf("%s: %w", path, err)
	}
	u := file.Usage
	if u == nil {
		return st, nil
	}
	st.Config.Accounts = make(map[string]AccountConfig, len(u.Accounts))
	if u.Enabled != nil {
		st.Enabled = *u.Enabled
	}
	if len(u.Prices) > 0 {
		user, families, warnings := userPrices(path, u.Prices)
		st.Warnings = warnings
		st.Config.Prices = st.Config.Prices.with(user, families)
	}
	for _, key := range slices.Sorted(maps.Keys(u.Accounts)) {
		raw := u.Accounts[key]
		normalized, warning := accountDeclarationKey(key, home)
		if warning != "" {
			st.Warnings = append(st.Warnings, fmt.Sprintf("%s: usage.accounts[%q]: %s; ignored", path, key, warning))
			continue
		}
		var entry AccountConfig
		if err := json.Unmarshal(raw, &entry); err != nil {
			st.Warnings = append(st.Warnings, fmt.Sprintf("%s: usage.accounts[%q]: %v; ignored", path, key, err))
			continue
		}
		if entry.Kind != KindSubscription && entry.Kind != KindMetered && entry.Kind != KindInternal {
			st.Warnings = append(st.Warnings, fmt.Sprintf("%s: usage.accounts[%q]: invalid kind %q; ignored", path, key, entry.Kind))
			continue
		}
		st.Config.Accounts[normalized] = entry
	}
	{
		full := map[string]bool{}
		for key := range st.Config.Accounts {
			at := strings.IndexByte(key, '@')
			if at < 0 {
				if id := accountHashPart(key); len(id) == 32 {
					full[key] = true
				}
			}
		}
		collides := func(candidate string) bool {
			candidateID := accountHashPart(candidate)
			for _, key := range slices.Sorted(maps.Keys(full)) {
				provider, _, _ := strings.Cut(key, ":")
				candidateProvider, _, _ := strings.Cut(candidate, ":")
				if provider == candidateProvider && key != candidate && strings.HasPrefix(accountHashPart(key), candidateID) {
					return true
				}
			}
			return false
		}
		for key := range st.Config.Accounts {
			if id := accountHashPart(key); len(id) == 8 && collides(key) {
				delete(st.Config.Accounts, key)
				st.Warnings = append(st.Warnings, fmt.Sprintf("%s: usage.accounts[%q]: prefix collision; ignored", path, key))
			}
		}
	}
	for harness, list := range u.Homes {
		if harness != Claude && harness != Codex && harness != Pi && harness != Agy {
			return st, fmt.Errorf("%s: usage.homes: unknown harness %q (want claude, codex, pi or agy)", path, harness)
		}
		for _, h := range list {
			p, err := expandHome(h, home)
			if err != nil {
				return st, fmt.Errorf("%s: usage.homes.%s: %w", path, harness, err)
			}
			if !slices.Contains(st.Config.Homes[harness], p) {
				st.Config.Homes[harness] = append(st.Config.Homes[harness], p)
			}
		}
	}
	if b := u.Budget; b != nil {
		if b.Wall != "" {
			d, err := time.ParseDuration(b.Wall)
			if err != nil || d <= 0 {
				return st, fmt.Errorf("%s: usage.budget.wall: %q is not a positive duration", path, b.Wall)
			}
			st.Config.BudgetWall = d
		}
		if b.Bytes != "" {
			n, err := parseBytes(b.Bytes)
			if err != nil {
				return st, fmt.Errorf("%s: usage.budget.bytes: %w", path, err)
			}
			st.Config.BudgetBytes = n
		}
	}
	seenHosts := map[string]bool{}
	for i, rawHost := range u.Hosts {
		name := strings.TrimSpace(rawHost.Name)
		if !ValidRemoteHostName(name) {
			st.Warnings = append(st.Warnings, fmt.Sprintf("%s: usage.hosts[%d]: invalid host name %q; ignored", path, i, rawHost.Name))
			continue
		}
		if seenHosts[name] {
			st.Warnings = append(st.Warnings, fmt.Sprintf("%s: usage.hosts[%d]: duplicate host %q; ignored", path, i, name))
			continue
		}
		var argv []string
		if err := json.Unmarshal(rawHost.Command, &argv); err != nil || len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
			st.Warnings = append(st.Warnings, fmt.Sprintf("%s: usage.hosts[%q]: command must be a non-empty list of arguments; ignored", path, name))
			continue
		}
		timeout := DefaultRemoteHostTimeout
		if rawHost.Timeout != "" {
			d, err := time.ParseDuration(rawHost.Timeout)
			if err != nil || d <= 0 || d > MaxRemoteHostTimeout {
				st.Warnings = append(st.Warnings, fmt.Sprintf("%s: usage.hosts[%q]: timeout %q must be >0 and <=%s; ignored", path, name, rawHost.Timeout, MaxRemoteHostTimeout))
				continue
			}
			timeout = d
		}
		maxAge := DefaultRemoteHostMaxAge
		if rawHost.MaxAge != "" {
			d, err := time.ParseDuration(rawHost.MaxAge)
			if err != nil || d <= 0 {
				st.Warnings = append(st.Warnings, fmt.Sprintf("%s: usage.hosts[%q]: max_age %q must be a positive duration; ignored", path, name, rawHost.MaxAge))
				continue
			}
			maxAge = d
		}
		seenHosts[name] = true
		st.Hosts = append(st.Hosts, RemoteHostConfig{
			Name:    name,
			Command: argv,
			Timeout: timeout,
			MaxAge:  maxAge,
		})
	}
	return st, nil
}

func accountHashPart(key string) string {
	if _, id, ok := strings.Cut(key, ":"); ok {
		return id
	}
	return ""
}

// NormalizeAccountDeclarationKey applies the same acceptance and
// canonicalization rules as settings. Displayed selectors use it to prove
// that they round-trip before publication.
func NormalizeAccountDeclarationKey(key, home string) (string, bool) {
	normalized, warning := accountDeclarationKey(key, home)
	return normalized, warning == ""
}

func accountDeclarationKey(key, home string) (string, string) {
	provider, selector, ok := strings.Cut(key, "@")
	if ok {
		if provider == "" || strings.ContainsAny(provider, ":@\x00") || provider != strings.ToLower(strings.TrimSpace(provider)) {
			return "", "invalid provider-scoped home key"
		}
		if id, alias := strings.CutPrefix(selector, "container:"); alias {
			decoded, err := hex.DecodeString(id)
			if len(id) != 12 || len(decoded) != 6 || err != nil {
				return "", "invalid opaque home key"
			}
			return key, ""
		}
		p, err := expandHome(selector, home)
		if err != nil || strings.ContainsAny(p, "@\x00") {
			return "", "invalid provider-scoped home key"
		}
		return AccountKey("", provider, p, ""), ""
	}
	provider, selector, ok = strings.Cut(key, ":")
	if !ok {
		return "", "key must name provider:hash or provider@home"
	}
	if provider == "" || provider != strings.ToLower(strings.TrimSpace(provider)) || strings.ContainsAny(provider, "@\x00") {
		return "", "invalid provider"
	}
	if len(selector) != 8 && len(selector) != 32 {
		return "", "account hash must have 8 or 32 hex characters"
	}
	for _, b := range []byte(selector) {
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') {
			return "", "account hash must have 8 or 32 lowercase hex characters"
		}
	}
	return key, ""
}

// userPrices reads the user's price and family entries, each on its own: a
// refused entry is named in a warning and left out.
func userPrices(path string, raw json.RawMessage) ([]Price, map[string]string, []string) {
	var p struct {
		Models   []json.RawMessage `json:"models"`
		Families map[string]string `json:"families"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, nil, []string{fmt.Sprintf("%s: usage.prices: %v; ignored", path, err)}
	}
	var out []Price
	var warnings []string
	seen := map[string]bool{}
	for i, m := range p.Models {
		e, err := parsePrice(m)
		if err == nil && seen[e.Match] {
			err = fmt.Errorf("match %q is listed earlier", e.Match)
		}
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: usage.prices.models[%d] %s: %v; ignored", path, i, strings.TrimSpace(string(m)), err))
			continue
		}
		seen[e.Match] = true
		out = append(out, e)
	}
	families := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(p.Families)) {
		bare, model := strings.TrimSpace(name), strings.TrimSpace(p.Families[name])
		if bare == "" || model == "" {
			warnings = append(warnings, fmt.Sprintf("%s: usage.prices.families[%q]: name and fallback are required; ignored", path, name))
			continue
		}
		families[bare] = model
	}
	return out, families, warnings
}

func expandHome(p, home string) (string, error) {
	switch {
	case p == "~":
		return home, nil
	case strings.HasPrefix(p, "~/"):
		return filepath.Join(home, filepath.FromSlash(p[2:])), nil
	case filepath.IsAbs(p):
		return filepath.Clean(p), nil
	}
	return "", fmt.Errorf("%q is neither absolute nor under ~/", p)
}

// parseBytes reads a positive size such as "300MB", "64KB" or "4096B".
func parseBytes(s string) (int64, error) {
	t := strings.ToUpper(strings.TrimSpace(s))
	shift := 0
	for _, u := range []struct {
		suffix string
		shift  int
	}{{"GB", 30}, {"MB", 20}, {"KB", 10}, {"B", 0}} {
		if num, ok := strings.CutSuffix(t, u.suffix); ok {
			t, shift = strings.TrimSpace(num), u.shift
			break
		}
	}
	n, err := strconv.ParseInt(t, 10, 64)
	if err != nil || n <= 0 || n > (1<<62)>>shift {
		return 0, fmt.Errorf("%q is not a positive size such as 300MB", s)
	}
	return n << shift, nil
}
