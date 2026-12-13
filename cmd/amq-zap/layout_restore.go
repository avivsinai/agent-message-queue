package main

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/team"
)

// layoutRestoreAdvice derives a fresh-host launch from durable team records.
// The restore flag reads the portable placement from the foreign launch
// journal; no terminal resource identity travels to the destination.
func layoutRestoreAdvice(root string) (string, error) {
	listing, err := team.ReadAll(filepath.Dir(root))
	if err != nil || len(listing.Skipped) > 0 {
		return "", fmt.Errorf("read destination team records: %w", err)
	}
	projects := make(map[string]string)
	for _, record := range listing.Teams {
		if record.State == "closed" {
			continue
		}
		if record.Session == "" || record.Session == "default" {
			return "", errors.New("destination team has no explicit session")
		}
		projects[record.Session] = record.Repo
	}
	if len(projects) == 0 {
		return "", nil
	}
	sessions := make([]string, 0, len(projects))
	for session := range projects {
		sessions = append(sessions, session)
	}
	sort.Strings(sessions)
	if len(sessions) != 1 {
		return "", fmt.Errorf("expected one active team session, got %d", len(sessions))
	}
	return fmt.Sprintf("cd %s && amq launch --session %s --restore",
		shellRestoreArg(projects[sessions[0]]), shellRestoreArg(sessions[0])), nil
}

func shellRestoreArg(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func printLayoutRestoreAdvice(root string, output io.Writer) error {
	if output == nil {
		return nil
	}
	command, err := layoutRestoreAdvice(root)
	if err != nil {
		_, writeErr := fmt.Fprintf(output, "layout_restore_unavailable=%v\n", err)
		return writeErr
	}
	if command != "" {
		_, err = fmt.Fprintf(output, "layout_restore_command=%s\n", command)
		return err
	}
	return nil
}
