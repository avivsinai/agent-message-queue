package claude

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const maxSessionOwnerEntries = 512

// SessionOwner is a provider-registry candidate for a native conversation.
// PID is the file/body-agreed owner pid, not a terminal or pane-derived pid.
type SessionOwner struct {
	PID     int
	Kind    string
	Session Session
}

// FindSessionOwners resolves full-ID matches in one Claude config directory.
// Symlinks and unreadable entries are refused by the existing registry reader.
func FindSessionOwners(configDir, sessionID string) ([]SessionOwner, error) {
	if !filepath.IsAbs(configDir) || strings.TrimSpace(sessionID) != sessionID || sessionID == "" || strings.ContainsAny(sessionID, "/\\\x00") {
		return nil, fmt.Errorf("invalid Claude owner lookup")
	}
	dir, err := os.Open(filepath.Join(configDir, "sessions"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	var owners []SessionOwner
	for scanned := 0; ; {
		entries, readErr := dir.ReadDir(128)
		for _, entry := range entries {
			if scanned == maxSessionOwnerEntries {
				return nil, fmt.Errorf("claude session registry exceeds %d entries", maxSessionOwnerEntries)
			}
			scanned++
			name := entry.Name()
			pidText, ok := strings.CutSuffix(name, ".json")
			if !ok || pidText == "" {
				continue
			}
			for _, r := range pidText {
				if r < '0' || r > '9' {
					ok = false
					break
				}
			}
			if !ok {
				continue
			}
			pid, err := strconv.Atoi(pidText)
			if err != nil || pid <= 0 {
				continue
			}
			reg, err := readSessionRegistry(configDir, pid)
			if err != nil {
				return nil, err
			}
			if reg == nil || reg.SessionID != sessionID {
				continue
			}
			if reg.Pid != pid {
				return nil, fmt.Errorf("claude registry %s has pid %d", name, reg.Pid)
			}
			owners = append(owners, SessionOwner{PID: pid, Kind: reg.Kind, Session: sessionOf(configDir, reg)})
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return nil, readErr
		}
	}
	return owners, nil
}
