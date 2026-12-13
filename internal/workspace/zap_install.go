package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// InstallWorktrees replays prepared worktree moves and ref updates. Each
// decision uses the content, index and ref identities recorded in the plan.
func InstallWorktrees(ctx context.Context, worktrees []zaptx.PlanWorktree) error {
	for i, worktree := range worktrees {
		if err := installWorktree(ctx, worktree); err != nil {
			return fmt.Errorf("worktree %d %s: %w", i, worktree.Target, err)
		}
	}
	return nil
}

func installWorktree(ctx context.Context, w zaptx.PlanWorktree) error {
	var err error
	for _, item := range []struct {
		name  string
		value *string
	}{{"target", &w.Target}, {"stage", &w.Stage}, {"displaced", &w.Displaced}, {"common dir", &w.CommonDir}, {"admin dir", &w.AdminDir}, {"final common dir", &w.FinalCommonDir}, {"final admin dir", &w.FinalAdminDir}} {
		*item.value, err = canonicalZapWorktreePath(*item.value)
		if err != nil {
			return zapRefuse("REPAIR_REQUIRED", "cannot resolve worktree %s: %v", item.name, err)
		}
	}
	if w.FinalCommonDir == "" || w.FinalAdminDir == "" || w.PriorContentDigest != "absent" && (w.CommonDir == "" || w.AdminDir == "") || !zapOIDPattern.MatchString(w.Head) || w.BranchOld != "absent" && !zapOIDPattern.MatchString(w.BranchOld) {
		return zapRefuse("PLAN_MISMATCH", "invalid worktree identity")
	}
	if w.Branch != "" {
		if err := zapCheckBranch(ctx, w.FinalCommonDir, w.Branch); err != nil {
			return err
		}
	}
	targetDigest, targetIndex, err := worktreeIdentity(ctx, w.Target, w.PriorIndexDigest, w.FinalIndexDigest)
	if err != nil {
		return err
	}
	stageDigest, stageIndex, err := worktreeIdentity(ctx, w.Stage, w.FinalIndexDigest, w.FinalIndexDigest)
	if err != nil {
		return err
	}
	displacedDigest, displacedIndex, err := worktreeIdentity(ctx, w.Displaced, w.PriorIndexDigest, w.PriorIndexDigest)
	if err != nil {
		return err
	}
	if targetDigest != "absent" && targetDigest != w.PriorContentDigest && targetDigest != w.FinalContentDigest || targetIndex != "absent" && targetIndex != w.PriorIndexDigest && targetIndex != w.FinalIndexDigest {
		return zapRefuse("PLAN_MISMATCH", "target content or index differs from plan")
	}
	if stageDigest != "absent" && stageDigest != w.FinalContentDigest || stageIndex != "absent" && stageIndex != w.FinalIndexDigest {
		return zapRefuse("PLAN_MISMATCH", "staged content or index differs from plan")
	}
	if displacedDigest != "absent" && displacedDigest != w.PriorContentDigest || displacedIndex != "absent" && displacedIndex != w.PriorIndexDigest {
		return zapRefuse("PLAN_MISMATCH", "displaced content or index differs from plan")
	}
	if targetDigest == w.PriorContentDigest && targetDigest != "absent" {
		if err := verifyWorktreeAdmin(ctx, w.Target, w.AdminDir, w.CommonDir); err != nil {
			return err
		}
	}
	for _, item := range []struct {
		path, digest, admin, common string
	}{{w.Target, targetDigest, w.FinalAdminDir, w.FinalCommonDir}, {w.Stage, stageDigest, w.FinalAdminDir, w.FinalCommonDir}, {w.Displaced, displacedDigest, w.AdminDir, w.CommonDir}} {
		if item.path == w.Target && item.digest == w.PriorContentDigest || item.digest == "absent" {
			continue
		}
		if err := verifyWorktreeAdmin(ctx, item.path, item.admin, item.common); err != nil {
			return err
		}
	}
	if stageDigest != "absent" && targetDigest == w.PriorContentDigest && targetIndex == w.PriorIndexDigest {
		if displacedDigest != "absent" {
			return zapRefuse("REPAIR_REQUIRED", "displaced worktree already exists")
		}
		if err := moveWorktree(ctx, w.CommonDir, w.Target, w.Displaced); err != nil {
			return err
		}
		if _, err := runZapGit(ctx, w.CommonDir, "worktree", "lock", "--reason", "amq-zap-displaced", w.Displaced); err != nil {
			return zapRefuse("REPAIR_REQUIRED", "cannot lock displaced worktree: %v", err)
		}
		targetDigest = "absent"
	}
	if stageDigest != "absent" {
		if targetDigest != "absent" {
			return zapRefuse("REPAIR_REQUIRED", "target still exists while stage remains")
		}
		if err := moveWorktree(ctx, w.FinalCommonDir, w.Stage, w.Target); err != nil {
			return err
		}
	}
	if w.Branch == "" {
		return nil
	}
	ref := zapBranchRef(w.Branch)
	current := mustRevParse(ctx, w.FinalCommonDir, ref)
	old := w.BranchOld
	if old == "absent" {
		old = ""
	}
	displacedRef := "refs/amq-zap/displaced/" + planWorktreeTx(w.Stage) + "/" + w.Branch
	displacedCurrent := mustRevParse(ctx, w.FinalCommonDir, displacedRef)
	after := current == w.Head && (old == "" || displacedCurrent == old)
	before := current == old && (old == "" || displacedCurrent == "")
	if !after {
		if !before {
			return zapRefuse("BRANCH_CONFLICT", "branch %s and displacement ref do not match a recorded state", w.Branch)
		}
		var commands bytes.Buffer
		commands.WriteString("start\n")
		if old != "" {
			fmt.Fprintf(&commands, "create %s %s\n", displacedRef, old)
			fmt.Fprintf(&commands, "update %s %s %s\n", ref, w.Head, old)
		} else {
			fmt.Fprintf(&commands, "create %s %s\n", ref, w.Head)
		}
		commands.WriteString("prepare\ncommit\n")
		if err := zapUpdateRefs(ctx, w.FinalCommonDir, commands.Bytes()); err != nil {
			return zapRefuse("BRANCH_CONFLICT", "transactional branch update failed: %v", err)
		}
	}
	if _, err := runZapGit(ctx, w.Target, "symbolic-ref", "HEAD", ref); err != nil {
		return zapRefuse("REPAIR_REQUIRED", "cannot restore worktree HEAD: %v", err)
	}
	return nil
}

func moveWorktree(ctx context.Context, commonDir, from, to string) error {
	if err := zapRefuseParentSymlinks(commonDir, to); err != nil {
		return err
	}
	if _, err := runZapGit(ctx, commonDir, "worktree", "move", from, to); err != nil {
		return zapRefuse("REPAIR_REQUIRED", "git worktree move failed: %v", err)
	}
	if err := fsq.SyncDir(filepath.Dir(from)); err != nil {
		return err
	}
	return fsq.SyncDir(filepath.Dir(to))
}

func verifyWorktreeAdmin(ctx context.Context, path, admin, common string) error {
	if admin == "" || common == "" || zapWorktreeGitDir(path) != admin {
		return zapRefuse("REPAIR_REQUIRED", "worktree administration differs from plan at %s", path)
	}
	actual, err := runZapGit(ctx, path, "rev-parse", "--git-common-dir")
	if err != nil {
		return zapRefuse("REPAIR_REQUIRED", "cannot resolve worktree common dir: %v", err)
	}
	value := strings.TrimSpace(actual.String())
	if !filepath.IsAbs(value) {
		value = filepath.Join(path, value)
	}
	value, err = canonicalZapWorktreePath(value)
	if err != nil {
		return zapRefuse("REPAIR_REQUIRED", "cannot resolve worktree common dir: %v", err)
	}
	if filepath.Clean(value) != filepath.Clean(common) {
		return zapRefuse("REPAIR_REQUIRED", "worktree common dir differs from plan at %s", path)
	}
	return nil
}

// worktreeIdentity recomputes the selected on-disk population and matches the
// actual index against the recorded tree identities without writing objects.
func worktreeIdentity(ctx context.Context, path, priorIndex, finalIndex string) (string, string, error) {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return "absent", "absent", nil
	} else if err != nil {
		return "", "", err
	}
	head, err := runZapGit(ctx, path, "rev-parse", "HEAD")
	if err != nil {
		return "", "", zapRefuse("REPAIR_REQUIRED", "cannot resolve worktree HEAD: %v", err)
	}
	entry := ZapWorktreeEntry{HeadOID: strings.TrimSpace(head.String())}
	if err := zapCollectFiles(ctx, path, &entry); err != nil {
		return "", "", err
	}
	content, err := DigestWorktreeFiles(entry)
	if err != nil {
		return "", "", err
	}
	for _, index := range []string{priorIndex, finalIndex} {
		if index != "absent" {
			matches, err := indexMatchesTree(ctx, path, index)
			if err != nil {
				return "", "", err
			}
			if matches {
				return content, index, nil
			}
		}
	}
	return content, "", nil
}

func indexMatchesTree(ctx context.Context, worktree, tree string) (bool, error) {
	index, err := runZapGit(ctx, worktree, "ls-files", "--stage", "-z")
	if err != nil {
		return false, err
	}
	treeEntries, err := runZapGit(ctx, worktree, "ls-tree", "-r", "-z", tree)
	if err != nil {
		return false, err
	}
	canonical := func(raw string, indexFormat bool) ([]string, error) {
		var result []string
		for _, field := range strings.Split(raw, "\x00") {
			if field == "" {
				continue
			}
			meta, path, ok := strings.Cut(field, "\t")
			if !ok {
				return nil, errors.New("invalid Git index or tree entry")
			}
			fields := strings.Fields(meta)
			if indexFormat {
				if len(fields) != 3 || fields[2] != "0" {
					return nil, errors.New("conflicted index entries are not portable")
				}
				result = append(result, fields[0]+" "+fields[1]+" "+path)
			} else {
				if len(fields) != 3 {
					return nil, errors.New("invalid Git tree entry")
				}
				result = append(result, fields[0]+" "+fields[2]+" "+path)
			}
		}
		sort.Strings(result)
		return result, nil
	}
	left, err := canonical(index.String(), true)
	if err != nil {
		return false, err
	}
	right, err := canonical(treeEntries.String(), false)
	if err != nil {
		return false, err
	}
	return strings.Join(left, "\x00") == strings.Join(right, "\x00"), nil
}

// canonicalZapWorktreePath resolves filesystem aliases in existing path
// components. The final component may be the absent move destination; all
// existing worktree and administration paths still use Git's canonical form.
func canonicalZapWorktreePath(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	resolved, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return filepath.Join(resolved, filepath.Base(path)), nil
}

func planWorktreeTx(stage string) string {
	base := filepath.Base(filepath.Dir(stage))
	return strings.TrimPrefix(base, "amq-zap-stage-")
}
