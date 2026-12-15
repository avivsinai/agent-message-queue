package instruction

import (
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	pruneStagePrefix = ".amq-prune-"
	pruneStageSuffix = ".staged"
)

// pruneEvidenceStagedHook is a named crash-point seam for deterministic
// retention tests. Production leaves it nil.
var pruneEvidenceStagedHook func(directory *fsq.DeliveryRoot, stagedName string, index int) error

// pruneEvidenceRemoveHook is the matching removal crash-point seam.
var pruneEvidenceRemoveHook func(directory *fsq.DeliveryRoot, stagedName string, index int, remove func() error) error

var retentionLogger = log.New(os.Stderr, "amq instruction: ", log.LstdFlags)

type pruneEvidenceFile struct {
	id, path         string
	header           format.Header
	words            string
	raw              []byte
	original         os.FileInfo
	approvedIdentity string
	verificationErr  error
	approvalErr      error
}

func pruneStageName(original string) string {
	return pruneStagePrefix + original + pruneStageSuffix
}

func pruneConflictName(name string) bool {
	return strings.HasPrefix(name, pruneStagePrefix) && strings.Contains(name, ".conflict-")
}

func pruneOriginalName(staged string) (string, bool) {
	if !strings.HasPrefix(staged, pruneStagePrefix) || !strings.HasSuffix(staged, pruneStageSuffix) {
		return "", false
	}
	original := strings.TrimSuffix(strings.TrimPrefix(staged, pruneStagePrefix), pruneStageSuffix)
	if original == "" || filepath.Base(original) != original || strings.IndexFunc(original, unicode.IsControl) >= 0 {
		return "", false
	}
	if fsq.ValidateMessageFilename(original) != nil {
		if _, ok := pruneConflictOriginalName(original); !ok {
			return "", false
		}
	}
	return original, true
}

func keepPruneConflict(directory *fsq.DeliveryRoot, staged string) (string, error) {
	for range 4 {
		var token [8]byte
		if _, err := rand.Read(token[:]); err != nil {
			return "", err
		}
		kept := strings.TrimSuffix(staged, pruneStageSuffix) + fmt.Sprintf(".conflict-%x", token)
		err := directory.RenameNoReplace(staged, kept)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		return kept, err
	}
	return "", os.ErrExist
}

// CountPruneConflicts reports retained staging conflicts for operational
// diagnosis. These files are hidden from capture and pruning.
func CountPruneConflicts(root *fsq.DeliveryRoot) (int, error) {
	count := 0
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent} {
		dir := fsq.MailboxRootRelativePath(thread.HumanHandle, leaf)
		err := withCapturePath(root, false, func(directory *fsq.DeliveryRoot) error {
			entries, err := directory.ReadDir(".")
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if pruneConflictName(entry.Name()) {
					count++
					continue
				}
				if original, ok := pruneOriginalName(entry.Name()); ok {
					if _, err := directory.Stat(original); err == nil {
						count++
					} else if !errors.Is(err, os.ErrNotExist) {
						return err
					}
				}
			}
			return nil
		}, strings.Split(dir, string(filepath.Separator))...)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return count, err
		}
	}
	return count, nil
}

// recoverStagedPruneEvidence restores crash-interrupted renames before any
// new selection. A dry run leaves the staged copy in place and never counts it
// as removed. A conflicting original and staged copy are both preserved.
func recoverStagedPruneEvidence(root *fsq.DeliveryRoot, dryRun bool) error {
	advanced := false
	advance := func() error {
		if advanced {
			return nil
		}
		if err := advanceOwnerEvidenceGeneration(root); err != nil {
			return err
		}
		advanced = true
		return nil
	}
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent} {
		dir := fsq.MailboxRootRelativePath(thread.HumanHandle, leaf)
		err := withCapturePath(root, false, func(directory *fsq.DeliveryRoot) error {
			entries, err := directory.ReadDir(".")
			if err != nil {
				return err
			}
			for _, entry := range entries {
				original, ok := pruneOriginalName(entry.Name())
				if !ok || dryRun {
					continue
				}
				info, err := directory.Lstat(entry.Name())
				if err != nil {
					return err
				}
				if !info.Mode().IsRegular() {
					continue
				}
				stagedPath := filepath.Join(directory.Base(), entry.Name())
				originalPath := filepath.Join(directory.Base(), original)
				if _, err := directory.Stat(original); err == nil {
					if err := advance(); err != nil {
						return err
					}
					kept, keepErr := keepPruneConflict(directory, entry.Name())
					if keepErr != nil {
						retentionLogger.Printf("retention recovery could not park staged %s beside original %s: %v", stagedPath, originalPath, keepErr)
					} else {
						retentionLogger.Printf("retention recovery kept conflict %s and original %s", filepath.Join(directory.Base(), kept), originalPath)
					}
					continue
				} else if !errors.Is(err, os.ErrNotExist) {
					return err
				}
				if err := advance(); err != nil {
					return err
				}
				if err := directory.RenameNoReplace(entry.Name(), original); err != nil {
					return fmt.Errorf("restore staged retention evidence %s to %s: %w", stagedPath, originalPath, err)
				}
			}
			return nil
		}, strings.Split(dir, string(filepath.Separator))...)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func visitPruneEvidenceFile(root *fsq.DeliveryRoot, path string, visit func(*fsq.DeliveryRoot) error) error {
	return withCapturePath(root, false, visit, strings.Split(filepath.Dir(path), string(filepath.Separator))...)
}

// pruneEvidenceCopies validates the whole set, stages the whole set, then
// validates it again before any removal. Every failure before a successful
// staged removal restores all remaining originals.
func pruneEvidenceCopies(root *fsq.DeliveryRoot, files []pruneEvidenceFile, dryRun bool) ([]string, error) {
	var paths []string
	for i := range files {
		f := &files[i]
		if f.verificationErr != nil {
			return paths, f.verificationErr
		}
		name := filepath.Base(f.path)
		err := visitPruneEvidenceFile(root, f.path, func(directory *fsq.DeliveryRoot) error {
			info, err := directory.Stat(name)
			if err != nil {
				return err
			}
			f.original = info
			if f.approvedIdentity != "" {
				identity, err := fsq.StableFileIdentityInfo(info)
				if err != nil {
					return err
				}
				if identity != f.approvedIdentity {
					return fmt.Errorf("approved retention file was replaced at %s", f.path)
				}
			}
			return unchangedEvidenceFile(directory, name, f.header, f.words, f.raw, info)
		})
		if err != nil {
			return paths, err
		}
		if dryRun {
			paths = append(paths, f.path)
		}
	}
	if dryRun {
		return paths, nil
	}

	generationPath := filepath.Join("agents", thread.HumanHandle, ".instruction-capture-generation")
	previousGeneration, generationErr := root.ReadRegularNoFollow(generationPath)
	if generationErr != nil && !errors.Is(generationErr, os.ErrNotExist) {
		return paths, generationErr
	}
	previousGenerationExists := generationErr == nil
	rollback := func(attempted []pruneEvidenceFile, cause error) ([]string, error) {
		var restoreErrors []error
		for i := len(attempted) - 1; i >= 0; i-- {
			f := attempted[i]
			original, staged := filepath.Base(f.path), pruneStageName(filepath.Base(f.path))
			err := visitPruneEvidenceFile(root, f.path, func(directory *fsq.DeliveryRoot) error {
				return directory.RenameNoReplace(staged, original)
			})
			if errors.Is(err, os.ErrNotExist) {
				// A failed stage may not have renamed this candidate. Its
				// original must still exist for that case to be harmless.
				if statErr := visitPruneEvidenceFile(root, f.path, func(directory *fsq.DeliveryRoot) error {
					_, err := directory.Stat(original)
					return err
				}); statErr == nil {
					continue
				}
			}
			if err != nil {
				stagedPath := filepath.Join(root.Base(), filepath.Dir(f.path), staged)
				originalPath := filepath.Join(root.Base(), f.path)
				restoreErrors = append(restoreErrors, fmt.Errorf("restore staged %s to original %s: %w", stagedPath, originalPath, err))
			}
		}
		if len(restoreErrors) == 0 {
			var err error
			if previousGenerationExists {
				err = root.WriteHeartbeatFile("agents/"+thread.HumanHandle, ".instruction-capture-generation", previousGeneration, 0o600)
			} else {
				err = root.Remove(generationPath)
				if errors.Is(err, os.ErrNotExist) {
					err = nil
				}
			}
			if err != nil {
				restoreErrors = append(restoreErrors, fmt.Errorf("restore evidence generation: %w", err))
			}
		}
		return paths, errors.Join(append([]error{cause}, restoreErrors...)...)
	}

	if len(files) > 0 {
		if err := advanceOwnerEvidenceGeneration(root); err != nil {
			return paths, err
		}
	}
	var staged []pruneEvidenceFile
	for i := range files {
		f := files[i]
		original, stage := filepath.Base(f.path), pruneStageName(filepath.Base(f.path))
		staged = append(staged, f)
		err := visitPruneEvidenceFile(root, f.path, func(directory *fsq.DeliveryRoot) error {
			if err := directory.RenameNoReplace(original, stage); err != nil {
				return err
			}
			if pruneEvidenceStagedHook != nil {
				return pruneEvidenceStagedHook(directory, stage, len(staged)-1)
			}
			return nil
		})
		if err != nil {
			return rollback(staged, err)
		}
	}
	for _, f := range staged {
		stage := pruneStageName(filepath.Base(f.path))
		err := visitPruneEvidenceFile(root, f.path, func(directory *fsq.DeliveryRoot) error {
			return unchangedEvidenceFile(directory, stage, f.header, f.words, f.raw, f.original)
		})
		if err != nil {
			return rollback(staged, err)
		}
	}

	for i, f := range staged {
		stage := pruneStageName(filepath.Base(f.path))
		err := visitPruneEvidenceFile(root, f.path, func(directory *fsq.DeliveryRoot) error {
			remove := func() error { return directory.Remove(stage) }
			if pruneEvidenceRemoveHook != nil {
				if err := pruneEvidenceRemoveHook(directory, stage, i, remove); err != nil {
					return err
				}
			} else if err := remove(); err != nil {
				return err
			}
			original := filepath.Base(f.path)
			_, err := directory.Lstat(original)
			if errors.Is(err, os.ErrNotExist) {
				paths = append(paths, f.path)
				if pruneConflictName(original) {
					retentionLogger.Printf("retention pruned conflict %s", filepath.Join(directory.Base(), original))
				}
				return nil
			}
			return err
		})
		if err != nil {
			return rollback(staged[i:], err)
		}
	}
	return paths, nil
}
