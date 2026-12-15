package instruction

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// OwnerEvidenceReference reports whether id names a message carrying native
// owner-input evidence in one of the owner's three mailbox leaves. Invalid
// message IDs are ordinary external refs and do not select the evidence lock.
func OwnerEvidenceReference(root *fsq.DeliveryRoot, id string) (bool, error) {
	if err := fsq.ValidateMessageFilename(id + ".md"); err != nil {
		return false, nil
	}
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxOutboxSent, fsq.MailboxInboxCur, fsq.MailboxInboxNew} {
		path := filepath.Join("agents", thread.HumanHandle, string(leaf), id+".md")
		header, err := format.ReadHeaderFileRoot(root, path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if _, claimed := header.Context[CaptureContext]; claimed {
			return true, nil
		}
	}
	digest := sha256.Sum256([]byte(id))
	stagedPrefix := fmt.Sprintf("%s%x-", stagedCapturePrefix, digest[:8])
	conflictPrefix := pruneStagePrefix + id + ".md.conflict-"
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxOutboxSent, fsq.MailboxInboxCur, fsq.MailboxInboxNew} {
		dir := filepath.Join("agents", thread.HumanHandle, string(leaf))
		entries, err := root.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, stagedPrefix) && strings.HasSuffix(name, ".md") || strings.HasPrefix(name, conflictPrefix) {
				return true, nil
			}
		}
	}
	return false, nil
}

// lookupCaptureRecord reads only the three physical copies of one ID. Capture
// dedup and readback do not need an unrelated thread-history scan, but every
// visible copy must still be complete and identical.
func lookupCaptureRecord(root *fsq.DeliveryRoot, id string) (Record, error) {
	if err := fsq.ValidateMessageFilename(id + ".md"); err != nil {
		return Record{}, err
	}
	var chosen *format.Message
	var chosenEntry thread.Entry
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxOutboxSent, fsq.MailboxInboxCur, fsq.MailboxInboxNew} {
		path := filepath.Join("agents", thread.HumanHandle, string(leaf), id+".md")
		msg, err := format.ReadMessageFileRoot(root, path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return Record{}, err
		}
		if msg.Header.ID != id {
			return Record{}, fmt.Errorf("owner message ID changed while being read")
		}
		entry := thread.EntryFromHeader(msg.Header)
		entry.Body = msg.Body
		if chosen == nil {
			msgCopy := msg
			chosen = &msgCopy
			chosenEntry = entry
		} else if !reflect.DeepEqual(entry, chosenEntry) {
			return Record{}, fmt.Errorf("%w: owner copies differ", ErrInvalidProof)
		}
	}
	if chosen == nil {
		return Record{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if chosenEntry.From != thread.HumanHandle || chosenEntry.FromProject != "" {
		return Record{}, fmt.Errorf("%w: %s", ErrNotOwner, id)
	}
	kind, err := classify(chosenEntry)
	if err != nil {
		return Record{}, err
	}
	record := Record{ID: root.Base() + "#" + id, MessageID: id, Namespace: root.Base(),
		Type: kind, Words: chosen.Body, Created: chosen.Header.Created,
		Kind: chosen.Header.Kind, BodySHA256: Digest(chosen.Body)}
	if chosen.Header.Kind == format.KindEvent {
		var capture Capture
		if err := decodeCapture(chosen.Header.Context, &capture); err != nil {
			return Record{}, err
		}
		record.Capture = &capture
		if _, err := root.Stat(filepath.Join("agents", thread.HumanHandle, string(fsq.MailboxOutboxSent), id+".md")); err != nil {
			return Record{}, fmt.Errorf("%w: native evidence is outside owner outbox/sent", ErrInvalidProof)
		}
	}
	return record, nil
}
