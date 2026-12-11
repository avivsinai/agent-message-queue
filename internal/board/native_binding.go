package board

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// BindClaudeList grants or removes project-local admission for an exact native
// home/list or an opaque container reference. It shares the serialized owner path.
func (s Store) BindClaudeList(ctx context.Context, home, list string, remove bool) (string, error) {
	homeReference := strings.HasPrefix(home, "container:")
	listReference := strings.HasPrefix(list, "container:")
	if homeReference && !claudeContainerRef.MatchString(home) || listReference && !claudeContainerRef.MatchString(list) {
		return "", errors.New("invalid Claude container reference")
	}
	if !listReference && (!nativeName.MatchString(list) || len(list) > 256) {
		return "", errors.New("invalid Claude list ID")
	}
	real := home
	var err error
	if !homeReference {
		real, err = canonicalClaudeHome(home)
		if err != nil && remove {
			real, err = canonicalMissingHome(home)
		}
		if err != nil {
			return "", err
		}
	}
	key := ""
	err = s.update(ctx, func(state *Snapshot) error {
		resolvedHome := real
		resolvedList := list
		if homeReference {
			var err error
			resolvedHome, err = resolveClaudeHomeContainer(*state, home)
			if err != nil {
				return err
			}
		}
		if listReference {
			var err error
			resolvedList, err = resolveClaudeListContainer(*state, resolvedHome, list)
			if err != nil {
				return err
			}
		}
		key = ClaudeListKey(resolvedHome, resolvedList)
		if state.ClaudeLists == nil {
			state.ClaudeLists = map[string]ClaudeListBinding{}
		}
		if remove {
			if _, ok := state.ClaudeLists[key]; !ok {
				return errors.New("claude list binding not found; use its exact stored binding key")
			}
			delete(state.ClaudeLists, key)
			return nil
		}
		if _, ok := state.ClaudeLists[key]; ok {
			return nil
		}
		revision, err := randomID("binding-")
		if err != nil {
			return err
		}
		state.ClaudeLists[key] = ClaudeListBinding{Home: resolvedHome, List: resolvedList, Revision: revision}
		return nil
	})
	return key, err
}

func resolveClaudeHomeContainer(state Snapshot, ref string) (string, error) {
	resolved := ""
	for _, result := range state.Input.Results {
		if result.Name != claudeTasksSource {
			continue
		}
		for namespace := range result.Result.NativeScopes {
			var key [2]string
			if json.Unmarshal([]byte(namespace), &key) != nil || publicClaudeBindingRef(state.labelKey, claudeHomeRefSource, key[0]) != ref {
				continue
			}
			if resolved != "" && resolved != key[0] {
				return "", errors.New("ambiguous Claude home reference")
			}
			resolved = key[0]
		}
	}
	if resolved == "" {
		for _, result := range state.Input.Results {
			if result.Name != claudeTasksSource {
				continue
			}
			for namespace := range result.Result.NativeScopes {
				var key [2]string
				if json.Unmarshal([]byte(namespace), &key) == nil && claudeBindingRef(claudeHomeRefSource, key[0]) == ref {
					current := publicClaudeBindingRef(state.labelKey, claudeHomeRefSource, key[0])
					return "", errors.New("this ID is from an older board version; use current Claude home reference " + current)
				}
			}
		}
		return "", errors.New("unknown Claude home reference")
	}
	return resolved, nil
}

// resolveClaudeListContainer resolves only against raw private native scopes.
// Public redaction can therefore never choose a list or resolve a foreign home.
func resolveClaudeListContainer(state Snapshot, home, ref string) (string, error) {
	resolved := ""
	for _, result := range state.Input.Results {
		if result.Name != claudeTasksSource {
			continue
		}
		for namespace := range result.Result.NativeScopes {
			var key [2]string
			if json.Unmarshal([]byte(namespace), &key) != nil || key[0] != home || !nativeName.MatchString(key[1]) || len(key[1]) > 256 {
				continue
			}
			candidate := opaqueContainerRef(claudeTasksSource, key[1])
			if ref != candidate.Kind+":"+candidate.ID {
				continue
			}
			if resolved != "" && resolved != key[1] {
				return "", errors.New("ambiguous Claude container reference")
			}
			resolved = key[1]
		}
	}
	if resolved == "" {
		return "", errors.New("unknown Claude container reference")
	}
	return resolved, nil
}

// canonicalMissingHome resolves the surviving parent chain, so a missing home
// beneath /var retains the same /private/var identity it had while present.
func canonicalMissingHome(home string) (string, error) {
	absolute, err := filepath.Abs(home)
	if err != nil {
		return "", err
	}
	path := absolute
	var suffix []string
	for {
		real, err := filepath.EvalSymlinks(path)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				real = filepath.Join(real, suffix[i])
			}
			return real, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(path)
		if parent == path {
			return "", err
		}
		suffix = append(suffix, filepath.Base(path))
		path = parent
	}
}

// UnbindClaudeListKey resolves a public or exact stored key, revokes that
// binding, and returns the deleted raw key. A path alias may have disappeared.
func (s Store) UnbindClaudeListKey(ctx context.Context, key string) (string, error) {
	rawKey := key
	err := s.update(ctx, func(state *Snapshot) error {
		rawKey = key
		if _, ok := state.ClaudeLists[rawKey]; !ok {
			rawKey = ""
			for candidate := range state.ClaudeLists {
				if PublicClaudeBindingKey(candidate) != key {
					continue
				}
				if rawKey != "" && rawKey != candidate {
					return errors.New("public claude list binding key is ambiguous")
				}
				rawKey = candidate
			}
		}
		if rawKey == "" {
			return errors.New("claude list binding key not found")
		}
		delete(state.ClaudeLists, rawKey)
		return nil
	})
	if err != nil {
		return "", err
	}
	return rawKey, nil
}
