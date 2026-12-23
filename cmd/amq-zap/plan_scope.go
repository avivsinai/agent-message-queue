package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zapworktree"
)

type planScope struct {
	Version      int              `json:"version"`
	Env          string           `json:"env"`
	Root         string           `json:"root"`
	Sessions     []string         `json:"sessions"`
	Repositories []planRepository `json:"repositories"`
	Seats        []string         `json:"seats"`
	Tracker      struct {
		Kind   string `json:"kind"`
		Remote string `json:"remote"`
	} `json:"tracker"`
}

type planRepository struct {
	ID        string   `json:"id"`
	Anchor    string   `json:"anchor,omitempty"`
	Worktrees []string `json:"worktrees"`
}

func loadPlanScope(ctx context.Context, dirPath, env, root string) (planScope, error) {
	return loadPlanScopeMode(ctx, dirPath, env, root, true)
}

// loadPlanScopeMode validates the committed scope. Destination preparation
// permits selected fresh worktree targets that do not exist yet.
func loadPlanScopeMode(ctx context.Context, dirPath, env, root string, requireExisting bool) (planScope, error) {
	var scope planScope
	id, err := fsq.SnapshotDeliveryRoot(dirPath)
	if err != nil {
		return scope, err
	}
	dir, err := fsq.OpenDeliveryRoot(dirPath, id)
	if err != nil {
		return scope, err
	}
	defer func() { _ = dir.Close() }()
	data, err := readRecord(dir, ".amq/zap.json")
	if err != nil {
		return scope, fmt.Errorf("INVALID_SCOPE: cannot read .amq/zap.json: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if !utf8.Valid(data) || !json.Valid(data) || format.RejectDuplicateJSONKeysFold(data, "") != nil ||
		dec.Decode(&scope) != nil || scope.Version != 1 || scope.Sessions == nil || scope.Seats == nil || len(scope.Repositories) == 0 {
		return scope, fmt.Errorf("INVALID_SCOPE: expected a version 1 environment in .amq/zap.json")
	}
	if scope.Env != env || fsq.ValidateHandle(env) != nil || !zapstate.Safe(scope.Root) ||
		filepath.Join(dirPath, filepath.FromSlash(scope.Root)) != root {
		return scope, fmt.Errorf("MEMBERSHIP: declared environment or root differs from the registered slot")
	}
	if scope.Tracker.Kind != "beads" && scope.Tracker.Kind != "none" ||
		scope.Tracker.Remote != "" && (scope.Tracker.Kind != "beads" || fsq.ValidateHandle(scope.Tracker.Remote) != nil) {
		return scope, fmt.Errorf("INVALID_SCOPE: expected tracker none or beads with an optional remote name")
	}
	if !uniqueNames(scope.Sessions, zapstate.Session) || !uniqueNames(scope.Seats, func(s string) bool { return fsq.ValidateHandle(s) == nil }) {
		return scope, fmt.Errorf("INVALID_SCOPE: invalid or duplicate session or seat")
	}
	ids, paths := map[string]bool{}, map[string]bool{}
	for _, repo := range scope.Repositories {
		if !zapstate.Safe(repo.ID) || strings.Contains(repo.ID, "/") || ids[repo.ID] || len(repo.Worktrees) == 0 {
			return scope, fmt.Errorf("INVALID_SCOPE: each repository needs a unique id and selected worktrees")
		}
		ids[repo.ID] = true
		if repo.Anchor != "" && repo.Anchor != "." && !zapstate.Safe(repo.Anchor) {
			return scope, fmt.Errorf("INVALID_SCOPE: invalid repository anchor")
		}
		for _, path := range repo.Worktrees {
			if path == "." {
				return scope, fmt.Errorf("UNSUPPORTED_LAYOUT: . is the main checkout of %s; zap moves linked worktrees only", repo.ID)
			}
			if !zapstate.Safe(path) || paths[path] {
				return scope, fmt.Errorf("INVALID_SCOPE: invalid or duplicate worktree")
			}
			paths[path] = true
			if requireExisting {
				abs := filepath.Join(dirPath, filepath.FromSlash(path))
				if resolved, err := filepath.EvalSymlinks(abs); err != nil || resolved != abs {
					return scope, fmt.Errorf("UNSAFE_PATH: worktree %q is missing or uses a symlink", path)
				}
			}
		}
	}
	return scope, zapworktree.VerifyZapScope(ctx, dirPath, data)
}

func uniqueNames(names []string, valid func(string) bool) bool {
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if !valid(name) || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}
