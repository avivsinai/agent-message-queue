//go:build darwin || linux

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapworktree"
)

// prepareDirNoFollow creates root/rel one component at a time, syncing each
// newly-created directory into its parent before descending.
func prepareDirNoFollow(root, rel string) error {
	rel = filepath.Clean(rel)
	if rel == "." {
		return fsq.SyncDir(root)
	}
	if !filepath.IsLocal(rel) {
		return fmt.Errorf("UNSAFE_PATH: prepare path %q is not local", rel)
	}
	rootHandle, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = rootHandle.Close() }()
	current := ""
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		parent := current
		current = filepath.Join(current, part)
		info, err := rootHandle.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			err = rootHandle.Mkdir(current, 0o700)
			if err == nil {
				if err := fsq.SyncDir(filepath.Join(root, parent)); err != nil {
					return err
				}
			} else if !errors.Is(err, fs.ErrExist) {
				return err
			}
			info, err = rootHandle.Lstat(current)
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("UNSAFE_PATH: prepare path %s is not a real directory", filepath.Join(root, current))
		}
	}
	return fsq.SyncDir(filepath.Join(root, rel))
}

func writeStagedFile(staging, rel string, raw []byte) error {
	if !filepath.IsLocal(rel) {
		return fmt.Errorf("UNSAFE_PATH: staged path %q is not local", rel)
	}
	dir, _ := filepath.Split(rel)
	dir = filepath.Clean(dir)
	if err := prepareDirNoFollow(staging, dir); err != nil {
		return err
	}
	root, err := os.OpenRoot(staging)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	file, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		_ = file.Close()
		if !ok {
			_ = root.Remove(rel)
		}
	}()
	if _, err := file.Write(raw); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := fsq.SyncDir(filepath.Join(staging, dir)); err != nil {
		return err
	}
	ok = true
	return nil
}

func prepareAbsoluteDirNoFollow(path string) error {
	path = filepath.Clean(path)
	ancestor := path
	for {
		info, err := os.Lstat(ancestor)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return fmt.Errorf("UNSAFE_PATH: destination parent %s is not a real directory", ancestor)
			}
			break
		}
		if !os.IsNotExist(err) {
			return err
		}
		next := filepath.Dir(ancestor)
		if next == ancestor {
			return fmt.Errorf("UNSAFE_PATH: destination parent %s has no existing ancestor", path)
		}
		ancestor = next
	}
	rel, err := filepath.Rel(ancestor, path)
	if err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("UNSAFE_PATH: destination parent %s escapes its anchor", path)
	}
	return prepareDirNoFollow(ancestor, rel)
}

func preparePlanParents(root string, plan *zaptx.Plan) error {
	parents := map[string]bool{}
	for _, entry := range plan.Entries {
		if entry.Op != "keep" {
			parents[filepath.Dir(entry.Target)] = true
		}
		if entry.Displaced != "" {
			parents[filepath.Dir(entry.Displaced)] = true
		}
	}
	for _, worktree := range plan.Worktrees {
		if worktree.PriorContentDigest == planAbsentEntry {
			parents[filepath.Dir(worktree.Target)] = true
		}
		if worktree.Displaced != "" {
			parents[filepath.Dir(worktree.Displaced)] = true
		}
	}
	for parent := range parents {
		if filepath.IsAbs(parent) {
			if err := prepareAbsoluteDirNoFollow(parent); err != nil {
				return err
			}
			continue
		}
		if !filepath.IsLocal(parent) {
			return fmt.Errorf("UNSAFE_PATH: destination parent %q is not local", parent)
		}
		if err := prepareDirNoFollow(root, parent); err != nil {
			return err
		}
	}
	// Activation renames into these parents after grant. A child session
	// or parked checkout can sit on a different device from its parent.
	for _, e := range plan.Entries {
		target := filepath.Join(root, e.Target)
		if e.Stage != "" {
			if err := requireSameDevice(filepath.Join(root, e.Stage), filepath.Dir(target), "stage", "target"); err != nil {
				return err
			}
		}
		if e.Displaced != "" {
			if err := requireSameDevice(target, filepath.Dir(filepath.Join(root, e.Displaced)), "target", "displaced"); err != nil {
				return err
			}
		}
	}
	for _, w := range plan.Worktrees {
		if w.Stage != "" {
			if err := zapworktree.ZapRequireSameDevice(w.Stage, w.Target, "stage", "target"); err != nil {
				return err
			}
		}
		if w.Displaced != "" {
			if err := zapworktree.ZapRequireSameDevice(w.Target, w.Displaced, "target", "displaced"); err != nil {
				return err
			}
		}
	}
	return nil
}
