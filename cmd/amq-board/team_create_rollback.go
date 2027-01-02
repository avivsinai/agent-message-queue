package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
)

var teamDeclarationPaths = []string{".amqrc", ".amq/launch.json", ".amq/launch.local.json"}

var errTeamDeclarationShape = errors.New("declaration is not a bounded regular file")

// teamRollbackBeforeDelete is a fault-injection seam. Production leaves it nil.
var teamRollbackBeforeDelete func(string)

type teamRollbackResult struct {
	Removed []string
	Kept    []string
	Retry   bool
}

func teamDeclarationBytes(plan teamCreatePlan) (map[string][]byte, error) {
	amqrc, err := json.MarshalIndent(struct {
		Root string `json:"root"`
	}{Root: plan.SessionRoot}, "", "  ")
	if err != nil {
		return nil, err
	}
	project, err := internallaunch.MarshalProjectConfig(plan.Fleet)
	if err != nil {
		return nil, err
	}
	local, err := internallaunch.MarshalLocalConfig(internallaunch.LocalConfig{
		Schema: internallaunch.LocalConfigSchema, LauncherPreference: plan.Repository.LauncherPreference,
	})
	if err != nil {
		return nil, err
	}
	return map[string][]byte{
		".amqrc": append(amqrc, '\n'), ".amq/launch.json": project, ".amq/launch.local.json": local,
	}, nil
}

func teamReadDeclaration(root *os.Root, name string) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > teamDeclarationMaxBytes {
		return nil, errTeamDeclarationShape
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, teamDeclarationMaxBytes+1))
	if err != nil || len(data) > teamDeclarationMaxBytes {
		return nil, errors.New("declaration could not be read within its bound")
	}
	return data, nil
}

// teamDeclarationSnapshot marks the files that a rollback may remove: those that
// do not exist yet, and those of an ended team that setup replaces.
func teamDeclarationSnapshot(plan teamCreatePlan, replaced map[string]bool) ([]teamDeclarationFileState, bool, error) {
	expected, err := teamDeclarationBytes(plan)
	if err != nil {
		return nil, false, err
	}
	root, err := os.OpenRoot(plan.Repository.ProjectRoot)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = root.Close() }()
	created := false
	if _, err := root.Lstat(".amq"); errors.Is(err, os.ErrNotExist) {
		created = true
	} else if err != nil {
		return nil, false, err
	}
	files := make([]teamDeclarationFileState, 0, len(teamDeclarationPaths))
	for _, name := range teamDeclarationPaths {
		_, readErr := teamReadDeclaration(root, name)
		state := teamDeclarationFileState{Path: name}
		switch {
		case readErr == nil && !replaced[name]:
			state.Existing = true
		case readErr == nil, errors.Is(readErr, os.ErrNotExist):
			state.SHA256 = fmt.Sprintf("%x", sha256.Sum256(expected[name]))
		default:
			return nil, false, readErr
		}
		files = append(files, state)
	}
	return files, created, nil
}

func validateTeamDeclarationFiles(plan teamCreatePlan) error {
	if plan.DeclarationFiles == nil {
		return nil
	}
	expected, err := teamDeclarationBytes(plan)
	if err != nil || len(plan.DeclarationFiles) != len(teamDeclarationPaths) {
		return errors.New("team progress declaration rollback state is invalid")
	}
	seen := make(map[string]bool, len(expected))
	for _, file := range plan.DeclarationFiles {
		data, ok := expected[file.Path]
		hash := fmt.Sprintf("%x", sha256.Sum256(data))
		if !ok || seen[file.Path] || file.Existing && file.SHA256 != "" || !file.Existing && file.SHA256 != hash {
			return errors.New("team progress declaration rollback state is invalid")
		}
		seen[file.Path] = true
	}
	return nil
}

func validateTeamDeclarationOnDisk(plan teamCreatePlan) error {
	if err := validateTeamDeclarationFiles(plan); err != nil {
		return err
	}
	root, err := os.OpenRoot(plan.Repository.ProjectRoot)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if teamDeclarationDirectoryEscapes(root) {
		return errors.New("team declaration directory escapes its repository")
	}
	expected, err := teamDeclarationBytes(plan)
	if err != nil {
		return err
	}
	for _, path := range teamDeclarationPaths {
		data, readErr := teamReadDeclaration(root, path)
		if readErr != nil {
			return fmt.Errorf("team declaration %s changed: %w", path, readErr)
		}
		if subtle.ConstantTimeCompare([]byte(fmt.Sprintf("%x", sha256.Sum256(data))), []byte(fmt.Sprintf("%x", sha256.Sum256(expected[path])))) != 1 {
			return fmt.Errorf("team declaration %s changed after approval", path)
		}
	}
	return nil
}

func teamDeclarationDirectoryEscapes(root *os.Root) bool {
	target, err := root.Readlink(".amq")
	if err != nil {
		return false
	}
	clean := filepath.Clean(target)
	return filepath.IsAbs(target) || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator))
}

func teamDeclarationDirectoryIsFile(root *os.Root) bool {
	info, err := root.Lstat(".amq")
	return err == nil && info.Mode().IsRegular()
}

func (result *teamRollbackResult) keep(root *os.Root, path string, err error, removing bool) {
	if root == nil && errors.Is(err, os.ErrNotExist) {
		result.Kept = append(result.Kept, path+" (repository is gone)")
		return
	}
	if root != nil && strings.HasPrefix(path, ".amq/") && teamDeclarationDirectoryIsFile(root) {
		result.Kept = append(result.Kept, path+" (.amq is not a directory)")
		return
	}
	if errors.Is(err, errTeamDeclarationShape) || root != nil && strings.HasPrefix(path, ".amq/") && teamDeclarationDirectoryEscapes(root) {
		result.Kept = append(result.Kept, path)
		return
	}
	cause := "could not be inspected"
	if errors.Is(err, os.ErrPermission) {
		cause = "permission denied"
	} else if removing {
		cause = "could not be removed"
	}
	result.Kept = append(result.Kept, fmt.Sprintf("%s (%s)", path, cause))
	result.Retry = true
}

func rollbackTeamDeclaration(plan teamCreatePlan) teamRollbackResult {
	if len(plan.DeclarationFiles) == 0 {
		return teamRollbackResult{Kept: append([]string(nil), teamDeclarationPaths...)}
	}
	root, err := os.OpenRoot(plan.Repository.ProjectRoot)
	if err != nil {
		result := teamRollbackResult{}
		for _, path := range teamDeclarationPaths {
			result.keep(nil, path, err, false)
		}
		if !errors.Is(err, os.ErrNotExist) {
			result.keep(nil, ".amq/", err, false)
		}
		return result
	}
	defer func() { _ = root.Close() }()
	var result teamRollbackResult
	for _, file := range plan.DeclarationFiles {
		if file.Existing {
			result.Kept = append(result.Kept, file.Path)
			continue
		}
		data, readErr := teamReadDeclaration(root, file.Path)
		if errors.Is(readErr, os.ErrNotExist) {
			result.Removed = append(result.Removed, file.Path)
			continue
		}
		if readErr != nil {
			result.keep(root, file.Path, readErr, false)
		} else if file.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) {
			result.Kept = append(result.Kept, file.Path)
		} else {
			if teamRollbackBeforeDelete != nil {
				teamRollbackBeforeDelete(file.Path)
			}
			if err := root.Remove(file.Path); errors.Is(err, os.ErrNotExist) {
				result.Removed = append(result.Removed, file.Path)
			} else if err != nil {
				result.keep(root, file.Path, err, true)
			} else {
				result.Removed = append(result.Removed, file.Path)
			}
		}
	}
	directoryKept := false
	for _, path := range result.Kept {
		directoryKept = directoryKept || strings.HasPrefix(path, ".amq/")
	}
	if !plan.DeclarationDirCreated || directoryKept {
		if info, statErr := root.Lstat(".amq"); statErr == nil {
			if info.Mode().IsRegular() {
				result.Kept = append(result.Kept, ".amq/ (not a directory)")
			} else {
				result.Kept = append(result.Kept, ".amq/")
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			result.keep(root, ".amq/", statErr, false)
		}
		return result
	}
	if teamRollbackBeforeDelete != nil {
		teamRollbackBeforeDelete(".amq")
	}
	info, statErr := root.Lstat(".amq")
	switch {
	case errors.Is(statErr, os.ErrNotExist):
		result.Removed = append(result.Removed, ".amq/")
	case statErr != nil:
		result.keep(root, ".amq/", statErr, false)
	case !info.IsDir():
		result.Kept = append(result.Kept, ".amq/")
	default:
		if err := root.Remove(".amq"); errors.Is(err, os.ErrNotExist) {
			result.Removed = append(result.Removed, ".amq/")
		} else if errors.Is(err, os.ErrPermission) {
			result.keep(root, ".amq/", err, true)
		} else if err != nil {
			result.Kept = append(result.Kept, ".amq/")
		} else {
			result.Removed = append(result.Removed, ".amq/")
		}
	}
	return result
}

func teamAbortReason(plan teamCreatePlan, rollback teamRollbackResult) string {
	removed := "Removed nothing."
	if len(rollback.Removed) > 0 {
		removed = "Removed " + strings.Join(rollback.Removed, ", ") + "."
	}
	kept := append([]string(nil), rollback.Kept...)
	kept = append(kept, fmt.Sprintf("the session name %s (choose a new name to start again)", plan.Request.Name))
	reason := fmt.Sprintf("Launch aborted. %s Kept: %s.", removed, strings.Join(kept, ", "))
	if rollback.Retry {
		reason += " Fix the listed errors and retry this Abort."
	}
	return reason
}
