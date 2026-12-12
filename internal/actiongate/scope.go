package actiongate

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// NativeActor is the actor for a session with no authenticated queue seat.
// It is not a queue handle or a claimed sender name.
const NativeActor = "native"

// RootScope is queue membership, not the location of the approval-state file.
// Empty BaseRoot and QueueSession identify native membership. In particular,
// a native home used for storage must not be copied into BaseRoot.
type RootScope struct {
	BaseRoot     string `json:"base_root,omitempty"`
	QueueSession string `json:"queue_session,omitempty"`
}

// QueueRootScope canonicalizes an already authenticated AMQ base root. Pass
// AM_BASE_ROOT and AM_SESSION only after the queue root pin is verified.
// Neither a worktree nor a native home supplies a queue base implicitly.
func QueueRootScope(baseRoot, queueSession string) (RootScope, error) {
	baseRoot = strings.TrimSpace(baseRoot)
	queueSession = strings.TrimSpace(queueSession)
	scope := RootScope{BaseRoot: baseRoot, QueueSession: queueSession}
	if baseRoot == "" {
		return RootScope{}, fmt.Errorf("queue root scope requires a base root")
	}
	if err := scope.validate(); err != nil {
		return RootScope{}, fmt.Errorf("invalid queue root scope: %w", err)
	}
	abs, err := filepath.Abs(baseRoot)
	if err != nil {
		return RootScope{}, fmt.Errorf("resolve queue base root: %w", err)
	}
	canonical, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return RootScope{}, fmt.Errorf("canonicalize queue base root: %w", err)
	}
	scope.BaseRoot = filepath.Clean(canonical)
	return scope, nil
}

func (scope RootScope) validate() error {
	if scope.BaseRoot == "" {
		if scope.QueueSession != "" {
			return fmt.Errorf("queue session has no base root")
		}
		return nil
	}
	if len(scope.BaseRoot) > 4096 || !filepath.IsAbs(scope.BaseRoot) || filepath.Clean(scope.BaseRoot) != scope.BaseRoot {
		return fmt.Errorf("queue base root is not an absolute canonical candidate")
	}
	if err := boundedText(scope.BaseRoot, 4096); err != nil {
		return fmt.Errorf("invalid queue base root: %w", err)
	}
	if scope.QueueSession == "" {
		return nil
	}
	if len(scope.QueueSession) > 255 {
		return fmt.Errorf("queue session exceeds its bound")
	}
	for _, r := range scope.QueueSession {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			continue
		}
		return fmt.Errorf("queue session has an invalid name")
	}
	return nil
}

func validOwnerTuple(actor string, scope RootScope) bool {
	if scope.validate() != nil {
		return false
	}
	if actor == NativeActor {
		return scope == (RootScope{})
	}
	return scope.BaseRoot != ""
}

// validateRoot proves that a queue scope names the physical directory already
// opened by the caller. Native membership has no queue path to prove.
func (s *Store) validateRoot() error {
	if err := s.scope.validate(); err != nil {
		return err
	}
	if s.root == nil {
		return fmt.Errorf("approval root is unavailable")
	}
	if s.scope.BaseRoot == "" {
		return nil
	}
	canonical, err := filepath.EvalSymlinks(s.scope.BaseRoot)
	if err != nil {
		return fmt.Errorf("queue base root is unavailable")
	}
	if filepath.Clean(canonical) != s.scope.BaseRoot {
		return fmt.Errorf("queue base root is not canonical")
	}
	path := filepath.Join(s.scope.BaseRoot, s.scope.QueueSession)
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() || !os.SameFile(info, s.root.FileInfo()) {
		return fmt.Errorf("queue scope does not match the authenticated root")
	}
	return nil
}
