package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
)

var errAMQContextChanged = errors.New("AMQ context or root identity changed; restart required")

type boardCommandRunner interface {
	board.Runner
	boardEnvironment() []string
	boardInitialActor() string
	pinBoardContext(boardContext, []string, func(context.Context) error) board.Runner
	validateBoard(context.Context) error
	boardAMQExecutable() string
	boardVersionMatches(context.Context) bool
}

func (r execRunner) boardEnvironment() []string { return r.amqEnv }

func (r execRunner) boardInitialActor() string { return r.initialActor }

func (r execRunner) validateBoard(ctx context.Context) error {
	if r.amqValidate == nil {
		return errors.New("board command validation is unavailable")
	}
	return r.amqValidate(ctx)
}

func (r execRunner) boardAMQExecutable() string { return r.amqExe }

func (r execRunner) boardVersionMatches(ctx context.Context) bool {
	return validateTeamNewSiblingVersion(ctx, r.amqExe) == nil
}

func (r execRunner) pinBoardContext(initial boardContext, environ []string, validate func(context.Context) error) board.Runner {
	if !r.actorCaptured {
		r.initialActor = initial.Me
		r.actorCaptured = true
	}
	pin := map[string]string{sessionpin.EnvRoot: initial.Root, sessionpin.EnvRootID: initial.RootID, sessionpin.EnvBaseRoot: initial.BaseRoot, sessionpin.EnvBaseRootID: initial.BaseRootID, sessionpin.EnvSession: initial.Session, sessionpin.EnvMe: initial.Me}
	r.amqEnv = []string{}
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if _, replace := pin[key]; !replace {
			r.amqEnv = append(r.amqEnv, entry)
		}
	}
	for key, value := range pin {
		r.amqEnv = append(r.amqEnv, key+"="+value)
	}
	r.amqValidate = validate
	return r
}

type boardContext struct {
	Root       string `json:"root"`
	RootID     string `json:"root_id"`
	BaseRoot   string `json:"base_root"`
	BaseRootID string `json:"base_root_id"`
	Session    string `json:"session_name"`
	Project    string `json:"project"`
	Me         string `json:"me"`
}

// The AMQ resolver validates nonempty names. Distinguish an explicitly
// empty argument from an omitted session, which selects the project route.
func sessionFlag(flags *flag.FlagSet, usage string) *string {
	var name string
	flags.Func("session", usage, func(value string) error {
		if value == "" {
			return errors.New("session name cannot be empty")
		}
		name = value
		return nil
	})
	return &name
}

func readBoardContext(ctx context.Context, env board.Env) (boardContext, error) {
	return readBoardRoute(ctx, env, "")
}

func readBoardRoute(ctx context.Context, env board.Env, session string) (boardContext, error) {
	return (boardSelection{session: session}).read(ctx, env)
}

type boardSelection struct{ session, root, me string }

func (s boardSelection) read(ctx context.Context, env board.Env) (boardContext, error) {
	session, root := s.session, s.root
	args := []string{"amq", "env", "--json"}
	if s.me != "" {
		args = append(args, "--me", s.me)
	}
	if root != "" {
		args = append(args, "--root", root)
	}
	if session != "" {
		args = append(args, "--session", session)
	}
	raw, err := env.Run.Run(ctx, env.Dir, args)
	if err != nil {
		return boardContext{}, err
	}
	var result boardContext
	if err = json.Unmarshal(raw, &result); err != nil {
		return result, err
	}
	if result.Root == "" || result.RootID == "" || result.BaseRoot == "" || result.BaseRootID == "" {
		if session != "" && result.Session == session && result.Root != "" {
			if _, err := os.Lstat(result.Root); errors.Is(err, os.ErrNotExist) {
				return result, exitcode.NotFoundError("no session named %q in this project", session)
			}
		}
		return result, errors.New("AMQ full authenticated context unavailable")
	}
	return result, nil
}

func resolveStore(ctx context.Context, env board.Env) (board.Store, error) {
	store, _, err := resolveBoardContext(ctx, env)
	return store, err
}

func resolveOwnerStore(ctx context.Context, env board.Env) (board.Store, error) {
	store, _, err := resolveOwnerBoardContext(ctx, env)
	return store, err
}

func resolveBoardContext(ctx context.Context, env board.Env) (board.Store, board.Env, error) {
	return resolveBoardSession(ctx, env, "")
}

func resolveOwnerBoardContext(ctx context.Context, env board.Env) (board.Store, board.Env, error) {
	return resolveBoardSelectionGuarded(ctx, env, boardSelection{}, true)
}

func resolveBoardSession(ctx context.Context, env board.Env, session string) (board.Store, board.Env, error) {
	return resolveBoardSelection(ctx, env, boardSelection{session: session})
}

func resolveBoardSelection(ctx context.Context, env board.Env, selectRoute boardSelection) (board.Store, board.Env, error) {
	return resolveBoardSelectionGuarded(ctx, env, selectRoute, false)
}

func resolveBoardSelectionGuarded(ctx context.Context, env board.Env, selectRoute boardSelection, ownerWrite bool) (board.Store, board.Env, error) {
	return resolveBoardSelectionGuardedWithHost(ctx, env, selectRoute, ownerWrite, boardHostID)
}

func resolveBoardSelectionGuardedWithHost(ctx context.Context, env board.Env, selectRoute boardSelection, ownerWrite bool,
	hostIdentity func(context.Context) (string, error)) (board.Store, board.Env, error) {
	initial, err := selectRoute.read(ctx, env)
	if err != nil {
		return board.Store{}, env, err
	}
	if ownerWrite {
		if err := guardBoardOwnerRoot(initial.BaseRoot); err != nil {
			return board.Store{}, env, err
		}
	}
	host, err := hostIdentity(ctx)
	if err != nil {
		return board.Store{}, env, err
	}
	runner, ok := env.Run.(boardCommandRunner)
	if !ok {
		return board.Store{}, env, errors.New("board context requires a pinned command runner")
	}
	environ := runner.boardEnvironment()
	if environ == nil {
		environ = os.Environ()
	}
	initialEnviron := append([]string(nil), environ...)
	if err := verifyWorkingDirProject(env.Dir, initialEnviron, selectRoute, initial); err != nil {
		return board.Store{}, env, err
	}
	pinned := env
	pinned.Run = runner
	validate := func(ctx context.Context) error {
		if err := verifyWorkingDirProject(env.Dir, initialEnviron, selectRoute, initial); err != nil {
			return err
		}
		// The original resolver detects a changed project route. The pinned resolver
		// separately checks the identities on disk rather than trusting stored IDs.
		for _, route := range []struct {
			env       board.Env
			selection boardSelection
		}{{env, selectRoute}, {pinned, boardSelection{}}} {
			actual, err := route.selection.read(ctx, route.env)
			if err != nil {
				if exitcode.GetExitCode(err) == exitcode.ExitContextMismatch {
					return errAMQContextChanged
				}
				return err
			}
			if !reflect.DeepEqual(actual, initial) {
				return errAMQContextChanged
			}
		}
		return nil
	}
	store, err := board.NewStore(initial.BaseRoot, initial.BaseRootID, host)
	pinned.Run = runner.pinBoardContext(initial, environ, validate)
	return store, pinned, err
}

func parseBoardHostID(raw []byte) (string, error) {
	identity := strings.TrimSpace(string(raw))
	decoded, err := hex.DecodeString(identity)
	if len(identity) != 32 || err != nil || len(decoded) != 16 {
		return "", errors.New("board host identity corrupt; recovery required")
	}
	return identity, nil
}

func boardHostIDReadOnly(_ context.Context) (string, error) {
	home, err := amqhome.Dir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(home, "board-host-id")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "", exitcode.ActionRequiredError("board host identity is unavailable; run amq-board sync --init")
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("unsafe board host identity")
	}
	raw, err := fsq.ReadRegularNoFollowBounded(path, 128)
	if err != nil {
		return "", err
	}
	return parseBoardHostID(raw)
}

// boardHostID belongs to the AMQ home, independent of any project store.
func boardHostID(ctx context.Context) (string, error) {
	home, err := amqhome.EnsureDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(home, "board-host-id")
	var identity string
	err = lock.WithExclusiveFileLockUntil(path+".lock", func() bool { return ctx.Err() != nil }, func() error {
		info, err := os.Lstat(path)
		if err == nil {
			if !info.Mode().IsRegular() {
				return errors.New("unsafe board host identity")
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			identity, err = parseBoardHostID(raw)
			return err
		}
		if !os.IsNotExist(err) {
			return err
		}
		identity, err = randomToken()
		if err != nil {
			return err
		}
		_, err = fsq.WriteStateFile(home, "board-host-id", []byte(identity+"\n"), 0o600)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("board host identity: %w", err)
	}
	return identity, nil
}

const pinMismatchRemedy = "unset AM_ROOT AM_ROOT_ID AM_BASE_ROOT AM_BASE_ROOT_ID AM_SESSION AM_ME or cd to the pinned project"

// verifyWorkingDirProject refuses to mix local project discovery in env.Dir
// with an ambient AM_ROOT/AM_BASE_ROOT pin pointing at a different project.
// The main checkout and its linked Git worktrees share one project and remain allowed.
func verifyWorkingDirProject(envDir string, environ []string, selectRoute boardSelection, initial boardContext) error {
	if selectRoute.root != "" || strings.TrimSpace(envDir) == "" {
		return nil
	}
	if envLookup(environ, sessionpin.EnvRoot) == "" && envLookup(environ, sessionpin.EnvBaseRoot) == "" {
		return nil
	}
	absDir, err := filepath.Abs(envDir)
	if err != nil {
		return err
	}
	walker := route.Walker{}
	pinnedBase := initial.BaseRoot
	pinnedProjectDir := filepath.Dir(pinnedBase)
	if rc, err := walker.FindAmqrcForRoot(pinnedBase); err == nil && rc.Dir != "" {
		pinnedProjectDir = rc.Dir
	}

	cwdTop, cwdCommon, cwdInGit := gitCommonDir(walker, absDir)
	_, pinnedCommon, pinnedInGit := gitCommonDir(walker, pinnedProjectDir)
	sameGit := cwdInGit && pinnedInGit && cwdCommon != "" && pinnedCommon != "" &&
		walker.RelateTrees(cwdCommon, pinnedCommon) == route.TreeRelationSame

	localBase, err := localProjectBaseRoot(walker, absDir)
	if err != nil {
		return exitcode.ContextMismatchError("cannot verify working directory %s against pinned AM_BASE_ROOT %s: %v; %s", absDir, pinnedBase, err, pinMismatchRemedy)
	}
	if localBase != "" {
		if walker.RelateTrees(localBase, pinnedBase) == route.TreeRelationSame {
			return nil
		}
		if sameGit {
			if _, statErr := os.Lstat(localBase); errors.Is(statErr, os.ErrNotExist) {
				return nil
			}
		}
		return exitcode.ContextMismatchError("working directory %s resolves to project root %s, which differs from pinned AM_BASE_ROOT %s; %s", absDir, localBase, pinnedBase, pinMismatchRemedy)
	}

	if cwdInGit {
		if sameGit {
			return nil
		}
		if pinnedInGit {
			cwdRoot := cwdTop
			if cwdCommon != "" {
				if mainBase, mainErr := localProjectBaseRoot(walker, filepath.Dir(cwdCommon)); mainErr == nil && mainBase != "" {
					cwdRoot = mainBase
				}
			}
			return exitcode.ContextMismatchError("working directory %s belongs to git project %s, which differs from pinned AM_BASE_ROOT %s; %s", absDir, cwdRoot, pinnedBase, pinMismatchRemedy)
		}
	}

	if beadsDir, ok := walker.FindRootInParents(absDir, ".beads"); ok {
		beadsProject := filepath.Dir(beadsDir)
		if walker.RelateTrees(beadsProject, pinnedProjectDir) != route.TreeRelationSame {
			return exitcode.ContextMismatchError("working directory %s resolves to tracker project %s, which differs from pinned AM_BASE_ROOT %s; %s", absDir, beadsProject, pinnedBase, pinMismatchRemedy)
		}
	}
	return nil
}

func envLookup(environ []string, name string) string {
	prefix := name + "="
	value := ""
	for _, entry := range environ {
		if strings.HasPrefix(entry, prefix) {
			value = strings.TrimSpace(entry[len(prefix):])
		}
	}
	return value
}

func localProjectBaseRoot(walker route.Walker, dir string) (string, error) {
	rc, err := walker.FindAmqrc(dir)
	if err == nil {
		if root := strings.TrimSpace(rc.Config.Root); root != "" {
			if !filepath.IsAbs(root) {
				root = filepath.Join(rc.Dir, root)
			}
			return filepath.Clean(root), nil
		}
	} else if !errors.Is(err, route.ErrAmqrcNotFound) {
		return "", err
	}
	if found, ok := walker.FindRootInParents(dir, route.DefaultRootName); ok {
		return found, nil
	}
	return "", nil
}

// gitCommonDir resolves the enclosing Git worktree root and shared .git
// common directory without spawning a subprocess.
func gitCommonDir(walker route.Walker, dir string) (top, common string, ok bool) {
	top, inside := walker.GitBoundary(dir)
	if !inside {
		return "", "", false
	}
	dotGit := filepath.Join(top, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return top, top, true
		}
		return top, "", true
	}
	if info.IsDir() {
		return top, dotGit, true
	}
	if !info.Mode().IsRegular() || info.Size() > 4096 {
		return top, "", true
	}
	raw, err := os.ReadFile(dotGit)
	if err != nil {
		return top, "", true
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(raw)), "\n")
	if !strings.HasPrefix(line, "gitdir:") {
		return top, "", true
	}
	gitDir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if gitDir == "" {
		return top, "", true
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(top, gitDir)
	}
	gitDir = filepath.Clean(gitDir)
	commonPath := filepath.Join(gitDir, "commondir")
	cInfo, err := os.Lstat(commonPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return top, gitDir, true
		}
		return top, "", true
	}
	if !cInfo.Mode().IsRegular() || cInfo.Size() > 4096 {
		return top, "", true
	}
	cRaw, err := os.ReadFile(commonPath)
	if err != nil {
		return top, "", true
	}
	rel, _, _ := strings.Cut(strings.TrimSpace(string(cRaw)), "\n")
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return top, "", true
	}
	if !filepath.IsAbs(rel) {
		rel = filepath.Join(gitDir, rel)
	}
	return top, filepath.Clean(rel), true
}
