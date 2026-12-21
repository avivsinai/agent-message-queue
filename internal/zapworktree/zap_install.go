package zapworktree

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
	"github.com/avivsinai/agent-message-queue/internal/workspace"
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
	if err := (zaptx.Plan{Version: zaptx.PlanVersion, Tx: planWorktreeTx(w.Stage), Digest: strings.Repeat("0", 64), Nonce: strings.Repeat("0", 32), Epoch: 1, Entries: []zaptx.PlanEntry{}, Worktrees: []zaptx.PlanWorktree{w}}).Validate(); err != nil {
		return err
	}
	if w.Branch != "" {
		if err := zapCheckBranch(ctx, w.FinalCommonDir, w.Branch); err != nil {
			return err
		}
	}
	prior := worktreeIdentityPlan{content: w.PriorContentDigest, index: w.PriorIndexDigest, admin: w.AdminDir, common: w.CommonDir, head: w.PriorHead, branch: w.PriorBranch, state: 'P'}
	final := worktreeIdentityPlan{content: w.FinalContentDigest, index: w.FinalIndexDigest, admin: w.FinalAdminDir, common: w.FinalCommonDir, head: w.Head, branch: w.Branch, state: 'F'}
	detachedFinal := final
	detachedFinal.branch = ""
	detachedFinal.state = 'D'
	target, err := observePlannedWorktree(ctx, w.Target, prior, final, detachedFinal)
	if err != nil {
		return fmt.Errorf("target: %w", err)
	}
	stageIdentity := final
	stageIdentity.branch = ""
	stage, err := observePlannedWorktree(ctx, w.Stage, worktreeIdentityPlan{}, stageIdentity)
	if err != nil {
		return fmt.Errorf("stage: %w", err)
	}
	detachedPrior := prior
	detachedPrior.branch = ""
	displaced, err := observePlannedWorktree(ctx, w.Displaced, prior, detachedPrior, worktreeIdentityPlan{})
	if err != nil {
		return fmt.Errorf("displaced: %w", err)
	}
	// Fresh imports and terminal placements have no parked side. Equal content
	// does not collapse the administrative identities of prior and final states.
	if w.PriorContentDigest == "absent" {
		switch {
		case target == '-' && stage == 'F' && displaced == '-':
		case (target == 'F' || target == 'D') && stage == '-' && displaced == '-':
			if err := syncResumedMove(zapRepositoryRoot(w.FinalCommonDir), w.Stage, w.Target); err != nil {
				return err
			}
			return attachWorktreeBranch(ctx, w)
		default:
			return zapRefuse("REPAIR_REQUIRED", "fresh import tuple %c%c%c is not legal", target, stage, displaced)
		}
	} else {
		switch {
		case target == 'P' && stage == 'F' && displaced == '-':
			if err := moveWorktree(ctx, zapRepositoryRoot(w.CommonDir), w.Target, w.Displaced); err != nil {
				return err
			}
			if err := secureDisplacedWorktree(ctx, w); err != nil {
				return err
			}
		case target == '-' && stage == 'F' && displaced == 'P':
			if err := syncResumedMove(zapRepositoryRoot(w.CommonDir), w.Target, w.Displaced); err != nil {
				return err
			}
			if err := secureDisplacedWorktree(ctx, w); err != nil {
				return err
			}
		case (target == 'F' || target == 'D') && stage == '-' && displaced == 'P':
			if err := syncResumedMove(zapRepositoryRoot(w.FinalCommonDir), w.Stage, w.Target); err != nil {
				return err
			}
			if err := secureDisplacedWorktree(ctx, w); err != nil {
				return err
			}
			if err := syncResumedMove(zapRepositoryRoot(w.CommonDir), w.Target, w.Displaced); err != nil {
				return err
			}
		default:
			return zapRefuse("REPAIR_REQUIRED", "return tuple %c%c%c is not legal", target, stage, displaced)
		}
	}
	if stage == 'F' {
		if err := moveWorktree(ctx, zapRepositoryRoot(w.FinalCommonDir), w.Stage, w.Target); err != nil {
			return err
		}
	}
	return attachWorktreeBranch(ctx, w)
}

func attachWorktreeBranch(ctx context.Context, w zaptx.PlanWorktree) error {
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

type worktreeIdentityPlan struct {
	content string
	index   string
	admin   string
	common  string
	head    string
	branch  string
	state   byte
}

func observePlannedWorktree(ctx context.Context, path string, identities ...worktreeIdentityPlan) (byte, error) {
	if path == "" {
		return '-', nil
	}
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return '-', nil
	} else if err != nil {
		return 0, err
	}
	var last error
	for _, expected := range identities {
		if expected.content == "" || expected.admin == "" || expected.common == "" || expected.head == "" || expected.head == "absent" {
			continue
		}
		_, err := VerifyZapWorktreeIdentity(ctx, ZapWorktreeIdentity{Path: path, Head: expected.head, Branch: expected.branch, AdminDir: expected.admin, CommonDir: expected.common, ContentDigest: expected.content, IndexTree: expected.index})
		if err != nil {
			last = err
			continue
		}
		return expected.state, nil
	}
	if last != nil {
		return 0, last
	}
	return 0, zapRefuse("PLAN_MISMATCH", "worktree has no recorded identity at %s", path)
}

func secureDisplacedWorktree(ctx context.Context, w zaptx.PlanWorktree) error {
	reason := "amq-zap-displaced:" + planWorktreeTx(w.Stage)
	actual, err := workspace.WorktreeGitIdentity(ctx, w.Displaced)
	if err != nil {
		return err
	}
	admin := actual.GitDir
	locked, err := os.ReadFile(filepath.Join(admin, "locked"))
	if err == nil && strings.TrimSpace(string(locked)) != reason {
		return zapRefuse("REPAIR_REQUIRED", "displaced worktree has a different lock reason")
	}
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if _, verifyErr := VerifyZapWorktreeIdentity(ctx, ZapWorktreeIdentity{Path: w.Displaced, Head: w.PriorHead, Branch: "", ContentDigest: w.PriorContentDigest, IndexTree: w.PriorIndexDigest}); verifyErr == nil {
		if len(locked) > 0 {
			return nil
		}
	} else if _, attachedErr := VerifyZapWorktreeIdentity(ctx, ZapWorktreeIdentity{Path: w.Displaced, Head: w.PriorHead, Branch: w.PriorBranch, ContentDigest: w.PriorContentDigest, IndexTree: w.PriorIndexDigest}); attachedErr != nil {
		return attachedErr
	} else {
		cmd := workspace.GitCommand(ctx, "--git-dir="+admin, "update-ref", "--no-deref", "HEAD", w.PriorHead)
		cmd.Env = workspace.StableGitEnvironment(os.Environ())
		if out, err := cmd.CombinedOutput(); err != nil {
			return zapRefuse("REPAIR_REQUIRED", "cannot detach displaced worktree at its recorded commit: %v: %s", err, out)
		}
	}
	if _, err := runZapGit(ctx, zapRepositoryRoot(w.CommonDir), "worktree", "lock", "--reason", reason, w.Displaced); err != nil {
		return zapRefuse("REPAIR_REQUIRED", "cannot lock displaced worktree: %v", err)
	}
	return nil
}

func syncResumedMove(commonDir, from, to string) error {
	if err := zapRefuseParentSymlinks(commonDir, to); err != nil {
		return err
	}
	if info, err := os.Lstat(filepath.Dir(to)); err != nil || !info.IsDir() {
		return zapRefuse("REPAIR_REQUIRED", "prepared worktree parent is missing or not a directory")
	}
	if err := fsq.SyncDir(filepath.Dir(from)); err != nil {
		return err
	}
	return fsq.SyncDir(filepath.Dir(to))
}

func zapRepositoryRoot(commonDir string) string {
	if filepath.Base(commonDir) == ".git" {
		return filepath.Dir(commonDir)
	}
	return commonDir
}

func moveWorktree(ctx context.Context, commonDir, from, to string) error {
	if err := zapRefuseParentSymlinks(commonDir, to); err != nil {
		return err
	}
	if info, err := os.Lstat(filepath.Dir(to)); err != nil || !info.IsDir() {
		return zapRefuse("REPAIR_REQUIRED", "prepared worktree parent is missing or not a directory")
	}
	if _, err := runZapGit(ctx, commonDir, "worktree", "move", from, to); err != nil {
		return zapRefuse("REPAIR_REQUIRED", "git worktree move %s -> %s failed: %v", from, to, err)
	}
	if err := fsq.SyncDir(filepath.Dir(from)); err != nil {
		return err
	}
	return fsq.SyncDir(filepath.Dir(to))
}

// worktreeIdentity recomputes the selected on-disk population and matches the
// actual index against the recorded tree identities without writing objects.
func worktreeIdentity(ctx context.Context, path string, indexCandidates ...string) (string, string, error) {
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
	for _, index := range indexCandidates {
		if index != "absent" && index != "" {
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
	if !zapOIDPattern.MatchString(tree) {
		return false, zapRefuse("PLAN_MISMATCH", "invalid index tree identity %q", tree)
	}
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
