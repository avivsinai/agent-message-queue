package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// observeAgyConversation binds the active agy conversation id exposed by the
// harness environment (ANTIGRAVITY_AGENT=1, ANTIGRAVITY_CONVERSATION_ID) to
// the authenticated, pinned AMQ seat after its command succeeds. It validates
// the full session pin (root under base/session and both tree identities) via
// loadSessionPin and validateRecordedIdentity, never binds unpinned or foreign
// roots, and refuses seats whose identity record names another harness.
func observeAgyConversation(args []string) {
	if strings.TrimSpace(os.Getenv("ANTIGRAVITY_AGENT")) != "1" {
		return
	}
	for _, arg := range args {
		if arg == "--ignore-session-pin" || arg == "-ignore-session-pin" || arg == "--help" || arg == "-h" {
			return
		}
	}
	convID := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID"))
	if !harnessidentity.ValidAgyConversationID(convID) {
		return
	}
	pin, err := loadSessionPin()
	if err != nil || !pin.Present || !pin.IdentityPin {
		return
	}
	id, err := validateRecordedIdentity(launch.IdentityFromEnv(os.Environ()), "this agy seat's")
	if err != nil || id.Me == "" || id.Me == "user" {
		return
	}
	if info, err := os.Stat(filepath.Join(id.Root, "agents", id.Me)); err != nil || !info.IsDir() {
		return
	}
	// Refuse seats whose observed mailbox identity belongs to another harness
	// (for example, a nested claude or codex process that inherited agy's env).
	if idRec, err := agentidentity.Read(id.Root, id.Me); err == nil {
		if idRec.Harness != "" && idRec.Harness != harness.Agy {
			return
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return
	}
	appDataDir, err := harness.UserAgyAppDataDir()
	if err != nil || strings.TrimSpace(appDataDir) == "" || !filepath.IsAbs(appDataDir) {
		return
	}
	appDataDir = filepath.Clean(appDataDir)
	if resolved, err := filepath.EvalSymlinks(appDataDir); err == nil && filepath.IsAbs(resolved) {
		appDataDir = filepath.Clean(resolved)
	}
	sessionFile := ""
	if candidate := harnessidentity.AgyTranscriptPath(appDataDir, convID); candidate != "" {
		if resolved, err := filepath.EvalSymlinks(candidate); err == nil && resolved == candidate {
			if info, err := os.Lstat(candidate); err == nil && info.Mode().IsRegular() {
				sessionFile = candidate
			}
		}
	}
	rootPath := canonicalExistingPath(id.Root)
	baseRootPath := canonicalExistingPath(id.BaseRoot)
	_ = harnessidentity.AgyPublishBinding(harnessidentity.AgyBindingRecord{
		ConversationID: convID,
		AppDataDir:     appDataDir,
		SessionFile:    sessionFile,
		Root:           rootPath,
		BaseRoot:       baseRootPath,
		Session:        id.Session,
		Me:             id.Me,
		RootID:         id.RootID,
		BaseRootID:     id.BaseRootID,
	})
}

func canonicalExistingPath(path string) string {
	clean := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil && filepath.IsAbs(resolved) {
		return filepath.Clean(resolved)
	}
	return clean
}
