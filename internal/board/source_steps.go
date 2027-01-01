package board

import (
	"encoding/json"
	"strings"
)

// SQLite3Missing is the reason a source that reads SQLite gives when the
// sqlite3 command is not installed.
const SQLite3Missing = "sqlite3 not found"

// Claude task list gaps that the owner can act on.
const (
	unboundClaudeListPrefix   = "unbound native task list "
	BoundClaudeListMissingGap = "bound native list missing or unsupported: "
)

// UnboundClaudeListGap is the coverage gap of a Claude task list that has
// tasks and no owner binding. Opaque references let the owner bind the exact
// private home and list without publishing either machine-local value.
func UnboundClaudeListGap(labelKey []byte, home, list string) string {
	return unboundClaudeListPrefix + ClaudeListGapRef(labelKey, home, list)
}

// ClaudeListGapRef names an exact private Claude home and list in public
// coverage text without publishing either raw value.
func ClaudeListGapRef(labelKey []byte, home, list string) string {
	return claudeBindingRef(claudeTasksSource, list) + " in " + ClaudeHomeGapRef(labelKey, home)
}

// ClaudeHomeGapRef names an exact private Claude home in public coverage text.
func ClaudeHomeGapRef(labelKey []byte, home string) string {
	return publicClaudeBindingRef(labelKey, claudeHomeRefSource, home)
}

const legacyClaudePublicDetail = "Claude task detail unavailable"

// publicClaudeResult converts pre-opaque publications at the read-only
// projection boundary. Private scopes and bindings remain unchanged.
func publicClaudeResult(s Snapshot, nr NamedResult) NamedResult {
	if nr.Name != claudeTasksSource {
		return nr
	}
	translations := claudeDetailTranslations(s)
	nr.Result.Detail = sanitizeClaudeDetail(nr.Result.Detail, translations)
	nr.Result.Coverage.Detail = sanitizeClaudeDetail(nr.Result.Coverage.Detail, translations)
	return nr
}

func claudeDetailTranslations(s Snapshot) map[string]string {
	type listScope struct{ home, list string }
	scopes := map[listScope]bool{}
	homes := map[string]bool{}
	addHome := func(home string) {
		if home != "" && !hasControl(home) {
			homes[home] = true
		}
	}
	addScope := func(home, list string) {
		addHome(home)
		if homes[home] && nativeName.MatchString(list) && len(list) <= 256 {
			scopes[listScope{home, list}] = true
		}
	}
	for _, nr := range s.Input.Results {
		if nr.Name != claudeTasksSource {
			continue
		}
		addHome(nr.Result.Namespace)
		for namespace := range nr.Result.NativeScopes {
			var key [2]string
			if json.Unmarshal([]byte(namespace), &key) == nil {
				addScope(key[0], key[1])
			}
		}
	}
	for _, binding := range s.ClaudeLists {
		addScope(binding.Home, binding.List)
	}
	translations := map[string]string{}
	for _, fixed := range []string{
		legacyClaudePublicDetail,
		"Claude home unknown", "Claude home path invalid", "Claude home is absent", "Claude home unavailable",
		"Claude task lists unreadable", "project worktrees unknown", "host attribution unavailable",
		"aggregate native acquisition byte budget reached", "native home bound reached", "native task file bound reached",
		"unsupported list filename", "native task ID unsupported", "native task status unsupported",
		"a Claude task list binding changed during the read", "the next sync reads it again", "Claude list binding changed during acquisition",
		"a task record had no valid identity or scope and was skipped", "native fact identity or scope rejected",
		"context canceled", "context deadline exceeded",
	} {
		translations[fixed] = fixed
	}
	for home := range homes {
		homeRef := ClaudeHomeGapRef(s.labelKey, home)
		for _, text := range []string{"Claude home " + homeRef + " is absent", "Claude home " + homeRef + " unavailable", "Claude task lists unreadable in " + homeRef} {
			translations[text] = text
		}
		translations["Claude home "+home+" is absent"] = "Claude home " + homeRef + " is absent"
		translations["Claude home "+home+" unavailable"] = "Claude home " + homeRef + " unavailable"
	}
	for scope := range scopes {
		listRef := ClaudeListGapRef(s.labelKey, scope.home, scope.list)
		translations[UnboundClaudeListGap(s.labelKey, scope.home, scope.list)] = UnboundClaudeListGap(s.labelKey, scope.home, scope.list)
		translations[unboundClaudeListPrefix+scope.list+" in "+scope.home] = UnboundClaudeListGap(s.labelKey, scope.home, scope.list)
		for _, prefix := range []string{BoundClaudeListMissingGap, "native list unreadable ", "native task unreadable ", "native task incomplete ", "native task schema unsupported "} {
			text := prefix + listRef
			translations[text] = text
			translations[prefix+scope.list] = text
		}
	}
	return translations
}

func sanitizeClaudeDetail(detail string, translations map[string]string) string {
	if detail == "" {
		return ""
	}
	parts := strings.Split(detail, "; ")
	for i, part := range parts {
		if translated, ok := translations[part]; ok {
			parts[i] = translated
			continue
		}
		parts[i] = sanitizeLegacyClaudePart(part, translations)
	}
	return strings.Join(parts, "; ")
}

func sanitizeLegacyClaudePart(part string, translations map[string]string) string {
	if publicNativeRefReason(part) || publicNativeCoverageReason(part) {
		return part
	}
	for _, rule := range []struct{ prefix, replacement string }{
		{"Claude home unknown:", "Claude home unknown"},
		{"project worktrees unknown:", "project worktrees unknown"},
		{"host attribution unavailable:", "host attribution unavailable"},
		{"Claude task lists unreadable:", "Claude task lists unreadable"},
	} {
		if strings.HasPrefix(part, rule.prefix) {
			return rule.replacement
		}
	}
	if strings.HasPrefix(part, "Claude home ") {
		switch {
		case strings.HasSuffix(part, " is absent"):
			return "Claude home is absent"
		case strings.HasSuffix(part, " unavailable"):
			return "Claude home unavailable"
		}
	}
	for _, prefix := range []string{BoundClaudeListMissingGap, "native list unreadable ", "native task unreadable ", "native task incomplete ", "native task schema unsupported "} {
		if rest, ok := strings.CutPrefix(part, prefix); ok {
			list, _, _ := strings.Cut(rest, "/")
			if translated, ok := translations[prefix+list]; ok {
				return translated
			}
			return legacyClaudePublicDetail
		}
	}
	return legacyClaudePublicDetail
}

// ownerStep is one owner step: a command for the terminal face, or words
// when the step is not a command.
type ownerStep struct {
	Text    string
	Command *Action
}

// ownerSteps are the owner steps the board detects in a source's reasons,
// and whether it knows that no step exists. A read that did not run, or a
// bound list that went missing, has a cause the board cannot judge.
func ownerSteps(s SourceView) (steps []ownerStep, noStep bool) {
	if s.Detail == SQLite3Missing {
		return []ownerStep{{Text: "Install sqlite3"}}, false
	}
	known := s.Status == StatusOK
	for _, unbound := range s.unboundClaudeLists {
		if action, ok := BindClaudeList(s.labelKey, unbound.Home, unbound.List); ok {
			action.Command = projectCommand(s.baseRoot, "", "", action.Argv)
			action.project = true
			steps = append(steps, ownerStep{Command: &action})
		} else {
			known = false
		}
	}
	// Coverage is display text. It never creates an owner mutation, including
	// when a legacy publication happens to match a private native scope.
	for _, part := range strings.Split(s.Coverage.Detail, "; ") {
		if strings.HasPrefix(part, unboundClaudeListPrefix) || strings.HasPrefix(part, BoundClaudeListMissingGap) {
			known = false
		}
	}
	return steps, known && len(steps) == 0
}
