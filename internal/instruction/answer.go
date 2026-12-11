package instruction

import (
	"errors"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// RecipientAnswer binds the audience and words to the owner's original sent
// record. Bare recipient handles in a sender copy do not identify a queue.
// A matching delivery in the caller's queue establishes that destination.
func RecipientAnswer(destination *fsq.DeliveryRoot, recipient, id string, sources ...*fsq.DeliveryRoot) (Record, error) {
	if err := fsq.ValidateHandle(recipient); err != nil || recipient == thread.HumanHandle {
		return Record{}, ErrUnauthorized
	}
	filename := id + ".md"
	if err := fsq.ValidateMessageFilename(filename); err != nil {
		return Record{}, err
	}
	var source *fsq.DeliveryRoot
	var original format.Message
	for _, candidate := range sources {
		path := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent), filename)
		msg, err := format.ReadMessageFileRoot(candidate, path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || source != nil {
			return Record{}, ErrConflict
		}
		source, original = candidate, msg
	}
	if source == nil {
		return Record{}, ErrNotFound
	}
	h := original.Header
	if h.ID != id || h.Kind != format.KindAnswer || h.From != thread.HumanHandle || h.FromProject != "" ||
		h.ReplyProject != "" || h.ContextError != "" || !slices.Contains(h.To, recipient) {
		return Record{}, ErrUnauthorized
	}
	delivered := false
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur} {
		path := filepath.Join(fsq.MailboxRootRelativePath(recipient, leaf), filename)
		received, err := format.ReadMessageFileRoot(destination, path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !reflect.DeepEqual(original, received) {
			return Record{}, ErrConflict
		}
		delivered = true
	}
	if !delivered {
		return Record{}, ErrUnauthorized
	}
	return Record{ID: QualifiedID(source.Base(), id), MessageID: id, Namespace: source.Base(),
		Kind: h.Kind, Type: "answer", Created: h.Created, Words: original.Body, BodySHA256: Digest(original.Body)}, nil
}
