package board

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// ProjectLabel exposes the public project label to board commands. Raw paths
// remain available to the operation; only its public result uses this label.
func ProjectLabel(project, root string) string { return projectLabel(project, root) }

// publicSourceAlias replaces only the beads database namespace. Native
// container aliases and AMQ admission anchors belong to their own projections.
func publicSourceAlias(project, alias string) string {
	source, rest, ok := strings.Cut(alias, ":")
	if !ok || source != "beads" {
		return alias
	}
	separator := strings.LastIndexByte(rest, ':')
	if separator <= 0 || separator == len(rest)-1 {
		return alias
	}
	path := rest[:separator]
	if !filepath.IsAbs(path) {
		return alias
	}
	label := projectLabel(project, path)
	if label == "" {
		return alias
	}
	return source + ":" + label + rest[separator:]
}

func publicItemPaths(project string, item Item) Item {
	if (item.Source == "beads" || item.Ref.Kind == RefBead) && filepath.IsAbs(item.Namespace) {
		item.Namespace = projectLabel(project, item.Namespace)
	}
	return item
}

func publicAliasFactPaths(project string, fact AliasFact) AliasFact {
	fact.Alias = publicSourceAlias(project, fact.Alias)
	fact.Fact = publicItemPaths(project, fact.Fact)
	return fact
}

func publicCardPaths(project string, card Card) Card {
	card.Authority = publicSourceAlias(project, card.Authority)
	card.Aliases = append([]string(nil), card.Aliases...)
	for i, alias := range card.Aliases {
		card.Aliases[i] = publicSourceAlias(project, alias)
	}
	card.Items = append([]Item(nil), card.Items...)
	for i, item := range card.Items {
		card.Items[i] = publicItemPaths(project, item)
	}
	card.SourceFacts = append([]AliasFact(nil), card.SourceFacts...)
	for i, fact := range card.SourceFacts {
		card.SourceFacts[i] = publicAliasFactPaths(project, fact)
	}
	return card
}

// PublicCard returns the selected-card presentation without mutating the
// private card used to resolve aliases or build its actions.
func PublicCard(m Model, card Card) Card {
	card = publicCardPaths(m.Project, card)
	publicMessageCard(&card, m.labelKey)
	return card
}

func publicCatalogueEntryPaths(project string, entry TaskCatalogueEntry) TaskCatalogueEntry {
	entry.Authority = publicSourceAlias(project, entry.Authority)
	entry.Aliases = append([]string(nil), entry.Aliases...)
	for i, alias := range entry.Aliases {
		entry.Aliases[i] = publicSourceAlias(project, alias)
	}
	entry.AdmissionAnchors = append([]string(nil), entry.AdmissionAnchors...)
	for i, anchor := range entry.AdmissionAnchors {
		// An anchor labels its own source path, not the containing project.
		entry.AdmissionAnchors[i] = publicSourceAlias("", anchor)
	}
	entry.Facts = append([]AliasFact(nil), entry.Facts...)
	for i, fact := range entry.Facts {
		entry.Facts[i] = publicAliasFactPaths(project, fact)
	}
	return entry
}

func publicWorktreePathLabel(path string) string {
	home, _ := os.UserHomeDir()
	return teamCwd(canonicalWorktreePath(path), canonicalWorktreePath(home))
}

func publicWorktreeLabel(worktree RemovableWorktree) string {
	label, suffix, disambiguated := strings.Cut(worktree.Label, " · ")
	base := publicWorktreePathLabel(worktree.Path)
	parent := publicWorktreePathLabel(filepath.Dir(worktree.Path))
	if !filepath.IsAbs(worktree.Path) {
		base = projectLabel("", filepath.Base(label))
		parent = projectLabel("", filepath.Dir(label))
	}
	if strings.Contains(label, "/") && parent != "" {
		base = parent + "/" + base
	}
	if disambiguated {
		base += " · " + suffix
	}
	return base
}

// AccountHomeAlias is the install-scoped public declaration key for a
// provider home whose absolute path must stay private.
func AccountHomeAlias(labelKey []byte, provider, home string) string {
	return provider + "@container:" + keyedLabel(labelKey, "account-home", provider, usage.CanonicalHome(home))[:12]
}

func legacyAccountHomeAlias(provider, home string) string {
	sum := sha256.Sum256([]byte("container\x00account-home\x00" + provider + "\x00" + usage.CanonicalHome(home)))
	return provider + "@container:" + hex.EncodeToString(sum[:6])
}

type accountHomeAliasRetirement struct{ legacy, current string }

// RetireLegacyAccountHomeAliases ignores exact pre-keyed aliases with a
// non-fatal migration notice. Other opaque declarations remain untouched.
func RetireLegacyAccountHomeAliases(path string, settings *usage.Settings) ([]string, error) {
	if len(settings.Config.Accounts) == 0 {
		return nil, nil
	}
	labelKey, err := loadBoardLabelKey()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var rows []accountHomeAliasRetirement
	for declared := range settings.Config.Accounts {
		provider, selector, ok := strings.Cut(declared, "@")
		if !ok || !strings.HasPrefix(selector, "container:") {
			continue
		}
		for _, homes := range settings.Config.Homes {
			for _, home := range homes {
				if legacyAccountHomeAlias(provider, home) != declared || seen[declared] {
					continue
				}
				seen[declared] = true
				rows = append(rows, accountHomeAliasRetirement{legacy: declared, current: AccountHomeAlias(labelKey, provider, home)})
			}
		}
	}
	slices.SortFunc(rows, func(a, b accountHomeAliasRetirement) int { return strings.Compare(a.legacy, b.legacy) })
	var notices []string
	for _, row := range rows {
		delete(settings.Config.Accounts, row.legacy)
		notices = append(notices, fmt.Sprintf("%s: usage.accounts[%q]: from an older board version; use %s; ignored", path, row.legacy, row.current))
	}
	return notices, nil
}

func publicAccountKey(labelKey []byte, key string) string {
	for _, separator := range []string{"@", ":"} {
		prefix, path, found := strings.Cut(key, separator)
		if !found || !filepath.IsAbs(path) {
			continue
		}
		provider := prefix
		if separator == ":" {
			provider = usage.ProviderForHarness(prefix)
		}
		candidate := ""
		home, homeErr := os.UserHomeDir()
		if homeErr == nil {
			if rel, err := filepath.Rel(home, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				label := "~"
				if rel != "." {
					label += "/" + filepath.ToSlash(rel)
				}
				candidate = provider + "@" + label
			}
		}
		normalized, valid := usage.NormalizeAccountDeclarationKey(candidate, home)
		if !valid || normalized != usage.AccountKey("", provider, path, "") || clean(candidate) != candidate {
			candidate = AccountHomeAlias(labelKey, provider, path)
		}
		if candidate == AccountHomeAlias(labelKey, provider, path) {
			normalized, valid = usage.NormalizeAccountDeclarationKey(candidate, home)
			if !valid || normalized != candidate {
				return ""
			}
		}
		return candidate
	}
	return clean(key)
}

func publicAccountUsageKey(labelKey []byte, account AccountUsage) string {
	key := publicAccountKey(labelKey, account.Key)
	if account.Unattributed && key != "" && !strings.HasSuffix(key, "#unattributed") {
		key += "#unattributed"
	}
	return key
}

// publicAccountKeyPaths labels display keys while retaining the private
// listing and model-stop evidence that HTML Floor rendering still reads.
func publicAccountKeyPaths(labelKey []byte, view *UsageView) *UsageView {
	if view == nil {
		return nil
	}
	out := *view
	out.Accounts = slices.Clone(view.Accounts)
	for i := range out.Accounts {
		out.Accounts[i].Key = publicAccountUsageKey(labelKey, out.Accounts[i])
	}
	return &out
}

const codexGoalsFormatUnsupported = "codex goals database format is not supported"

// CodexGoalsUnsupportedFormat renders only a recognized numeric database
// version. Every other filename gets one fixed public reason.
func CodexGoalsUnsupportedFormat(file string) string {
	base := filepath.Base(file)
	digits, ok := strings.CutPrefix(base, "goals_")
	digits, suffix := strings.CutSuffix(digits, ".sqlite")
	_, err := strconv.ParseUint(digits, 10, 32)
	canonical := digits != "" && len(digits) <= 10 && (len(digits) == 1 || digits[0] != '0')
	if ok && suffix && canonical && err == nil {
		return "format goals_" + digits + ".sqlite not supported"
	}
	return codexGoalsFormatUnsupported
}

var nativeSourceFixedDetails = map[string][]string{
	"codex-goals": {
		"codex home is unavailable", "codex home path is invalid", "codex home is absent",
		"codex sqlite home override is outside the supported home scope", "goals_1.sqlite not found", SQLite3Missing,
		"codex goals database is unreadable", "codex goal owners are unavailable", "codex goal sessions are unavailable",
		codexGoalsFormatUnsupported,
		"codex goals database could not be read; the next sync reads it again",
		"the goals database changed during the read; the next sync reads it again", "codex goals data is unreadable",
	},
	"claude-tasks": {
		legacyClaudePublicDetail,
		"Claude home is unavailable", "Claude home path invalid", "Claude home is absent",
		"project worktrees are unavailable", "Claude task lists are unreadable",
		"Claude home unknown", "Claude home unavailable", "project worktrees unknown", "Claude task lists unreadable",
		"host attribution unavailable", "aggregate native acquisition byte budget reached", "native home bound reached",
		"native task file bound reached", "unsupported list filename", "native task ID unsupported", "native task status unsupported",
		"a Claude task list binding changed during the read", "the next sync reads it again", "Claude list binding changed during acquisition",
		"a task record had no valid identity or scope and was skipped", "native fact identity or scope rejected",
		"context canceled", "context deadline exceeded",
	},
}

func opaqueClaudeDetailRef(ref string) bool {
	kind, id, ok := strings.Cut(ref, ":")
	return ok && kind == "container" && isOpaqueContainerID(id)
}

func opaqueClaudeDetailRefs(refs string) bool {
	parts := strings.Split(refs, " in ")
	if len(parts) < 1 || len(parts) > 2 {
		return false
	}
	for _, part := range parts {
		if !opaqueClaudeDetailRef(part) {
			return false
		}
	}
	return true
}

func opaqueClaudeDetailAllowed(part string) bool {
	for _, prefix := range []string{BoundClaudeListMissingGap, "native list unreadable ", "native task unreadable ", "native task incomplete ", "native task schema unsupported "} {
		if refs, ok := strings.CutPrefix(part, prefix); ok && opaqueClaudeDetailRefs(refs) {
			return true
		}
	}
	if refs, ok := strings.CutPrefix(part, unboundClaudeListPrefix); ok {
		parts := strings.Split(refs, " in ")
		return len(parts) == 2 && opaqueClaudeDetailRef(parts[0]) && opaqueClaudeDetailRef(parts[1])
	}
	for _, rule := range []struct{ prefix, suffix string }{
		{prefix: "Claude home ", suffix: " is absent"},
		{prefix: "Claude home ", suffix: " unavailable"},
		{prefix: "Claude task lists unreadable in "},
	} {
		ref, ok := strings.CutPrefix(part, rule.prefix)
		ref, suffix := strings.CutSuffix(ref, rule.suffix)
		if ok && suffix && opaqueClaudeDetailRef(ref) {
			return true
		}
	}
	return false
}

func nativeSourceDetailAllowed(name, detail string) bool {
	fixed := nativeSourceFixedDetails[name]
	for _, part := range strings.Split(detail, "; ") {
		if part == "" || slices.Contains(fixed, part) {
			continue
		}
		if name == "codex-goals" {
			if stamp, ok := strings.CutPrefix(part, "database freshness "); ok {
				_, err := time.Parse(time.RFC3339Nano, stamp)
				if err == nil {
					continue
				}
			}
			if file, ok := strings.CutPrefix(part, "format "); ok {
				file, supported := strings.CutSuffix(file, " not supported")
				if supported && CodexGoalsUnsupportedFormat(file) == part {
					continue
				}
			}
		}
		if name == "claude-tasks" && opaqueClaudeDetailAllowed(part) {
			continue
		}
		return false
	}
	return true
}

func publicNativeSource(source SourceView) SourceView {
	if source.Name != "codex-goals" && source.Name != "claude-tasks" || nativeSourceDetailAllowed(source.Name, source.Detail) {
		return source
	}
	if source.Name == "codex-goals" {
		source.Detail = "codex goals could not be read"
	} else {
		source.Detail = "Claude tasks could not be read"
	}
	return source
}

const privateWorktreeDisplayReason = "No copy command: the worktree path has display-unsafe characters. Run `git worktree list` in the project folder."

func publicPathModel(m Model) Model {
	project := m.Project
	m.Project = projectLabel(project, m.Dir)
	m.Usage = publicAccountKeyPaths(m.labelKey, m.Usage)
	m.Sources = slices.Clone(m.Sources)
	for i := range m.Sources {
		m.Sources[i].Version = clean(m.Sources[i].Version)
		m.Sources[i] = publicNativeSource(m.Sources[i])
	}
	m.Catalogue = append([]TaskCatalogueEntry(nil), m.Catalogue...)
	for i, entry := range m.Catalogue {
		m.Catalogue[i] = publicCatalogueEntryPaths(project, entry)
		publicMessageCatalogue(&m.Catalogue[i], m.labelKey)
	}
	m.Columns = append([]ColumnView(nil), m.Columns...)
	for i, column := range m.Columns {
		column.Cards = append([]Card(nil), column.Cards...)
		for j, card := range column.Cards {
			column.Cards[j] = publicCardPaths(project, card)
		}
		m.Columns[i] = column
	}
	m.Historical = append([]Card(nil), m.Historical...)
	for i, card := range m.Historical {
		m.Historical[i] = publicCardPaths(project, card)
	}
	m.Forge = append([]Card(nil), m.Forge...)
	for i, card := range m.Forge {
		m.Forge[i] = publicCardPaths(project, card)
	}
	m.RemovableWorktrees = append([]RemovableWorktree(nil), m.RemovableWorktrees...)
	for i := range m.RemovableWorktrees {
		m.RemovableWorktrees[i].Label = publicWorktreeLabel(m.RemovableWorktrees[i])
		if clean(m.RemovableWorktrees[i].RemoveCommand) != m.RemovableWorktrees[i].RemoveCommand {
			m.RemovableWorktrees[i].RemoveCommand = ""
			m.RemovableWorktrees[i].RemoveReason = privateWorktreeDisplayReason
		}
		if worktreePathHasNativeID(m.RemovableWorktrees[i].Path) {
			m.RemovableWorktrees[i].RemoveCommand = ""
			if m.RemovableWorktrees[i].RemoveReason == "" {
				m.RemovableWorktrees[i].RemoveReason = privateWorktreeIDReason
			}
		}
		m.RemovableWorktrees[i].Path = projectLabel("", m.RemovableWorktrees[i].Path)
	}
	publicMessageReferences(&m)
	for i := range m.Sources {
		m.Sources[i].labelKey = m.labelKey
	}
	return m
}

func (s Snapshot) configuredProject() string {
	for _, result := range s.Input.Results {
		if result.Name == "amq" && result.Result.AMQ != nil {
			return result.Result.AMQ.Project
		}
	}
	return ""
}

// PublicClaudeBindingKey hides both the native home and native list ID while
// retaining a copyable key for UnbindClaudeListKey.
func PublicClaudeBindingKey(key string) string {
	var parts [2]string
	if json.Unmarshal([]byte(key), &parts) != nil || !filepath.IsAbs(parts[0]) || !nativeName.MatchString(parts[1]) || len(parts[1]) > 256 {
		return key
	}
	return ClaudeListKey(projectLabel("", parts[0]), opaqueContainerRef(claudeTasksSource, parts[1]).ID)
}
