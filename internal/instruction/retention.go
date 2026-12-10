package instruction

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// PruneCaptures returns the evidence paths selected by each enabled binding's
// retention policy. With dryRun it only reads a snapshot; otherwise one shared
// owner lock revalidates settings and the complete files before each removal.
func PruneCaptures(root *fsq.DeliveryRoot, now time.Time, dryRun bool) ([]string, error) {
	entries, err := root.ReadDir("agents")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	var selected []string
	for _, entry := range entries {
		if !entry.IsDir() || fsq.ValidateHandle(entry.Name()) != nil {
			continue
		}
		seat := entry.Name()
		cfg, err := ReadCaptureConfig(root, seat)
		if err != nil {
			return selected, fmt.Errorf("capture settings for %s: %w", seat, err)
		}
		if !cfg.Enabled && cfg.Harness == "" {
			continue
		}
		var paths []string
		prune := func() error {
			cfg, err = ReadCaptureConfig(root, seat)
			if err != nil {
				return err
			}
			if !cfg.Enabled && cfg.Harness == "" {
				return nil
			}
			paths, err = pruneEvidence(root, cfg, now, "", dryRun)
			return err
		}
		if dryRun {
			err = prune()
		} else {
			err = WithOwnerEvidenceLock(root, prune)
		}
		if err != nil {
			return selected, fmt.Errorf("capture retention for %s: %w", seat, err)
		}
		for _, path := range paths {
			selected = append(selected, filepath.Join(root.Base(), path))
		}
	}
	return selected, nil
}

// CaptureHistoryIDs protects raw evidence and its other retained copies from
// the ordinary history sweeper. An unreadable owner copy protects its filename
// too. The flag never proves authorship; it only prevents an unsafe deletion.
func CaptureHistoryIDs(root *fsq.DeliveryRoot) (map[string]bool, error) {
	keep := map[string]bool{}
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent} {
		dir := fsq.MailboxRootRelativePath(thread.HumanHandle, leaf)
		entries, err := root.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || filepath.Ext(name) != ".md" || strings.HasPrefix(name, ".") {
				continue
			}
			fileID := strings.TrimSuffix(name, ".md")
			msg, err := format.ReadMessageFileRoot(root, filepath.Join(dir, name))
			if err != nil {
				keep[fileID] = true
				continue
			}
			_, flagged := msg.Header.Context[CaptureContext]
			if msg.Header.From == thread.HumanHandle && flagged {
				keep[fileID] = true
				keep[msg.Header.ID] = true
			}
		}
	}
	return keep, nil
}
