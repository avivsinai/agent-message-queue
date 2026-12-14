package main

import (
	"errors"
	"path/filepath"
	"sort"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// verifyReturnedWorktreeSet proves that a return carries exactly the layout
// parked by the previous seal. Layout changes require a fresh slot.
func verifyReturnedWorktreeSet(workspace string, retained, incoming []zaptx.Artifact) error {
	paths := func(artifacts []zaptx.Artifact) map[string]bool {
		result := make(map[string]bool)
		for _, artifact := range artifacts {
			for _, binding := range artifact.Worktrees {
				result[artifact.RepoID+"/"+filepath.Join(workspace, binding.Path)] = true
			}
		}
		return result
	}
	prior, next := paths(retained), paths(incoming)
	var differences []string
	for path := range next {
		if !prior[path] {
			differences = append(differences, "added "+path)
		}
	}
	for path := range prior {
		if !next[path] {
			differences = append(differences, "missing "+path)
		}
	}
	if len(differences) == 0 {
		return nil
	}
	sort.Strings(differences)
	return errors.New("UNSUPPORTED_LAYOUT: return layout differs from the parked set: " + strings.Join(differences, ", "))
}
