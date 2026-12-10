package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
)

var teamDeclarationPaths = []string{".amqrc", ".amq/launch.json", ".amq/launch.local.json"}

type teamRollbackResult struct {
	Removed []string
	Kept    []string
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
		return nil, errors.New("declaration is not a bounded regular file")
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

func teamDeclarationSnapshot(plan teamCreatePlan) ([]teamDeclarationFileState, bool, error) {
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
		case readErr == nil:
			state.Existing = true
		case errors.Is(readErr, os.ErrNotExist):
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

func rollbackTeamDeclaration(plan teamCreatePlan) teamRollbackResult {
	if len(plan.DeclarationFiles) == 0 {
		return teamRollbackResult{Kept: append([]string(nil), teamDeclarationPaths...)}
	}
	root, err := os.OpenRoot(plan.Repository.ProjectRoot)
	if err != nil {
		result := teamRollbackResult{Kept: append([]string(nil), teamDeclarationPaths...)}
		if plan.DeclarationDirCreated {
			result.Kept = append(result.Kept, ".amq/")
		}
		return result
	}
	defer func() { _ = root.Close() }()
	var result teamRollbackResult
	for _, file := range plan.DeclarationFiles {
		data, readErr := teamReadDeclaration(root, file.Path)
		if errors.Is(readErr, os.ErrNotExist) && !file.Existing {
			result.Removed = append(result.Removed, file.Path)
			continue
		}
		if file.Existing || readErr != nil || file.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) {
			result.Kept = append(result.Kept, file.Path)
		} else if err := root.Remove(file.Path); err != nil {
			result.Kept = append(result.Kept, file.Path)
		} else {
			result.Removed = append(result.Removed, file.Path)
		}
	}
	if plan.DeclarationDirCreated {
		info, statErr := root.Lstat(".amq")
		switch {
		case errors.Is(statErr, os.ErrNotExist):
		case statErr != nil || !info.IsDir():
			result.Kept = append(result.Kept, ".amq/")
		default:
			if err := root.Remove(".amq"); err != nil {
				result.Kept = append(result.Kept, ".amq/")
			} else {
				result.Removed = append(result.Removed, ".amq/")
			}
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
	return fmt.Sprintf("Launch aborted. %s Kept: %s.", removed, strings.Join(kept, ", "))
}
