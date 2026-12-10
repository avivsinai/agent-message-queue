package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
)

var teamDeclarationPaths = []string{".amqrc", ".amq/launch.json", ".amq/launch.local.json"}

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

func teamDeclarationSnapshot(plan teamCreatePlan) ([]teamDeclarationFileState, error) {
	expected, err := teamDeclarationBytes(plan)
	if err != nil {
		return nil, err
	}
	files := make([]teamDeclarationFileState, 0, len(teamDeclarationPaths))
	for _, name := range teamDeclarationPaths {
		_, readErr := fsq.ReadRegularNoFollowBounded(filepath.Join(plan.Repository.ProjectRoot, filepath.FromSlash(name)), teamDeclarationMaxBytes)
		state := teamDeclarationFileState{Path: name}
		switch {
		case readErr == nil:
			state.Existing = true
		case errors.Is(readErr, os.ErrNotExist):
			state.SHA256 = fmt.Sprintf("%x", sha256.Sum256(expected[name]))
		default:
			return nil, readErr
		}
		files = append(files, state)
	}
	return files, nil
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

func rollbackTeamDeclaration(plan teamCreatePlan) []string {
	if len(plan.DeclarationFiles) == 0 {
		return append([]string(nil), teamDeclarationPaths...)
	}
	kept := make([]string, 0, len(plan.DeclarationFiles))
	for _, file := range plan.DeclarationFiles {
		path := filepath.Join(plan.Repository.ProjectRoot, filepath.FromSlash(file.Path))
		data, err := fsq.ReadRegularNoFollowBounded(path, teamDeclarationMaxBytes)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if file.Existing || err != nil || file.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) || os.Remove(path) != nil {
			kept = append(kept, file.Path)
		}
	}
	return kept
}

func teamAbortReason(plan teamCreatePlan, kept []string) string {
	if len(kept) == 0 {
		return fmt.Sprintf("Launch aborted. Nothing is left in %s. Start again with a new name.", plan.Repository.Name)
	}
	return fmt.Sprintf("Launch aborted. Preserved changed or pre-existing files in %s: %s. Start again with a new name.",
		plan.Repository.Name, strings.Join(kept, ", "))
}
