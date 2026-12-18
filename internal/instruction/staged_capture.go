package instruction

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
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

const (
	stagedCapturePrefix       = ".amq-capture-"
	StagedCaptureCleanupSlice = 50 * time.Millisecond
)

func stageCaptureMessage(root *fsq.DeliveryRoot, eventID string, data []byte) error {
	digest := sha256.Sum256([]byte(eventID))
	for range 4 {
		var token [8]byte
		if _, err := rand.Read(token[:]); err != nil {
			return err
		}
		name := fmt.Sprintf("%s%x-%x.md", stagedCapturePrefix, digest[:8], token)
		dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
		if err := root.WriteFileWholeExclusive(dir, name, data, 0o600); err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return err
		}
		readback, err := root.ReadRegularNoFollow(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if !bytes.Equal(readback, data) {
			return errors.New("staged capture readback changed owner words")
		}
		return nil
	}
	return os.ErrExist
}

func parkStagedCaptureConflict(root *fsq.DeliveryRoot, staged, original string) (string, error) {
	for range 4 {
		var token [8]byte
		if _, err := rand.Read(token[:]); err != nil {
			return "", err
		}
		kept := filepath.Join(filepath.Dir(staged), pruneStagePrefix+original+fmt.Sprintf(".conflict-%x", token))
		if err := advanceOwnerEvidenceGeneration(root); err != nil {
			return "", err
		}
		err := root.RenameNoReplace(staged, kept)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		return kept, err
	}
	return "", os.ErrExist
}

func terminalCaptureRecord(root *fsq.DeliveryRoot, msg format.Message) (Record, error) {
	entry := thread.Entry{ID: msg.Header.ID, From: msg.Header.From, To: msg.Header.To,
		Thread: msg.Header.Thread, Created: msg.Header.Created, Body: msg.Body,
		Kind: msg.Header.Kind, Context: msg.Header.Context, ContextError: msg.Header.ContextError}
	kind, err := classify(entry)
	if err != nil || kind != "terminal_capture" || msg.Header.From != thread.HumanHandle || msg.Header.Thread != CaptureThread {
		return Record{}, fmt.Errorf("staged owner message is not terminal evidence")
	}
	var capture Capture
	if err := decodeCapture(msg.Header.Context, &capture); err != nil {
		return Record{}, err
	}
	record := Record{ID: root.Base() + "#" + msg.Header.ID, MessageID: msg.Header.ID,
		Namespace: root.Base(), Type: kind, Words: msg.Body, Created: msg.Header.Created,
		Kind: msg.Header.Kind, BodySHA256: Digest(msg.Body), Capture: &capture}
	if proof := record.Verify(); !proof.OwnerVerified {
		return Record{}, fmt.Errorf("staged capture proof is invalid: %s", proof.Reason)
	}
	if err := fsq.ValidateMessageFilename(msg.Header.ID + ".md"); err != nil {
		return Record{}, err
	}
	return record, nil
}

func CountStaleStagedCaptures(root *fsq.DeliveryRoot, now time.Time) (int, error) {
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	entries, err := root.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	count := 0
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, stagedCapturePrefix) || !strings.HasSuffix(name, ".md") {
			continue
		}
		info, err := root.Lstat(filepath.Join(dir, name))
		if err != nil {
			return 0, err
		}
		if info.Mode().IsRegular() && info.ModTime().Add(StagedCaptureCleanupSlice).Before(now) {
			count++
		}
	}
	return count, nil
}

// ingestStagedCaptures runs only under the owner-evidence lock. A malformed or
// conflicting staged file remains hidden and cannot block later owner input.
func ingestStagedCaptures(root *fsq.DeliveryRoot) {
	dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	entries, err := root.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		retentionLogger.Printf("staged capture scan failed: %v", err)
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, stagedCapturePrefix) || !strings.HasSuffix(name, ".md") {
			continue
		}
		staged := filepath.Join(dir, name)
		msg, err := format.ReadMessageFileRoot(root, staged)
		if err != nil {
			retentionLogger.Printf("staged capture %s is unreadable: %v", name, err)
			continue
		}
		record, err := terminalCaptureRecord(root, msg)
		if err != nil {
			retentionLogger.Printf("staged capture %s is invalid: %v", msg.Header.ID, err)
			continue
		}
		source := record.Capture.Source
		cfg, err := ReadCaptureConfig(root, source.Seat)
		if err != nil || !cfg.Enabled || cfg.Harness != source.Harness || cfg.NativeSession != source.NativeSession ||
			cfg.Seat != source.Seat || cfg.TargetID != source.TargetID || cfg.Instance != source.Instance {
			retentionLogger.Printf("staged capture %s no longer matches its enabled binding", msg.Header.ID)
			continue
		}
		if !slices.Contains(supportedCaptureHarnesses, source.Harness) {
			retentionLogger.Printf("staged capture %s has a reader-only harness", msg.Header.ID)
			continue
		}
		canonical := filepath.Join(dir, msg.Header.ID+".md")
		if existing, err := root.ReadRegularNoFollow(canonical); err == nil {
			stagedData, readErr := root.ReadRegularNoFollow(staged)
			if readErr == nil && bytes.Equal(existing, stagedData) {
				if err := advanceCaptureGeneration(root); err != nil {
					retentionLogger.Printf("duplicate staged capture %s was not removed: %v", msg.Header.ID, err)
					continue
				}
				if err := root.Remove(staged); err != nil {
					retentionLogger.Printf("duplicate staged capture %s was not removed: %v", msg.Header.ID, err)
				}
			} else if readErr == nil {
				kept, err := parkStagedCaptureConflict(root, staged, msg.Header.ID+".md")
				if err != nil {
					retentionLogger.Printf("staged capture %s conflict was not parked: %v", msg.Header.ID, err)
				} else {
					retentionLogger.Printf("staged capture conflict %s parked beside original %s", kept, canonical)
				}
			} else {
				retentionLogger.Printf("staged capture %s could not be compared with the existing owner record: %v", msg.Header.ID, readErr)
			}
			continue
		}
		if err := advanceCaptureGeneration(root); err != nil {
			retentionLogger.Printf("staged capture %s was not ingested: %v", msg.Header.ID, err)
			continue
		}
		if err := root.RenameNoReplace(staged, canonical); err != nil {
			retentionLogger.Printf("staged capture %s was not ingested: %v", msg.Header.ID, err)
			continue
		}
		readback, err := lookupCaptureRecord(root, msg.Header.ID)
		if err == nil && !captureMatchesProof(readback, msg.Body, *record.Capture) {
			err = errors.New("ingested capture readback changed owner words or proof")
		}
		if err == nil {
			if proof := readback.Verify(); !proof.OwnerVerified {
				err = fmt.Errorf("%s", proof.Reason)
			}
		}
		if err != nil {
			retentionLogger.Printf("ingested capture %s failed verification: %v", msg.Header.ID, err)
			if advanceErr := advanceCaptureGeneration(root); advanceErr != nil {
				retentionLogger.Printf("capture %s remains at %s after failed verification: %v", msg.Header.ID, canonical, advanceErr)
			} else if restoreErr := root.RenameNoReplace(canonical, staged); restoreErr != nil {
				retentionLogger.Printf("capture %s remains at %s after failed verification: %v", msg.Header.ID, canonical, restoreErr)
			}
		}
	}
}
