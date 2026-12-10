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
	reference := strings.HasPrefix(list, "container:")
	if reference && !claudeContainerRef.MatchString(list) {
		return "", errors.New("invalid Claude container reference")
	}
	if !reference && (!nativeName.MatchString(list) || len(list) > 256) {
		return "", errors.New("invalid Claude list ID")
	}
	real, err := canonicalClaudeHome(home)
	if err != nil && remove {
		real, err = canonicalMissingHome(home)
	}
	if err != nil {
		return "", err
	}
	key := ""
	if !reference {
		key = ClaudeListKey(real, list)
	}
	err = s.update(ctx, func(state *Snapshot) error {
		resolvedList := list
		if reference {
			var err error
			resolvedList, err = resolveClaudeListContainer(*state, real, list)
			if err != nil {
				return err
			}
			key = ClaudeListKey(real, resolvedList)
		}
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
		state.ClaudeLists[key] = ClaudeListBinding{Home: real, List: resolvedList, Revision: revision}
		return nil
	})
	return key, err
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
