package instruction

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/route"
)

// RelayContext marks an owner relay: the words of a promoted owner record that
// a seat passes on to a seat in another session. The context proves nothing by
// itself. A reader checks each relay against the record in its source queue.
const RelayContext = "owner_relay"

// RelayProof is the owner relay context, schema 1.
type RelayProof struct {
	Schema        int    `json:"schema"`
	SourceSession string `json:"source_session"`
	SourceRootID  string `json:"source_root_id"`
	MessageID     string `json:"message_id"`
}

// RelayRoute names the queues at both ends of a relay and its recipient.
// The root IDs are tree identity tokens, never paths.
type RelayRoute struct {
	SourceSession, SourceRootID string
	TargetSession, TargetRootID string
	Recipient                   string
}

// RelaySuffix ends the ID of the relay of one record to one recipient. It
// holds no time or path, so a retry by either allowed sender finds the relay
// by suffix, and the recipient can recompute it from its own queue. A queue
// counts by its reboot-stable key, without the device number that macOS
// assigns again at each mount.
// SHORTCUT: the key holds the file ID alone, which two volumes can share. That
// is safe here because the record ID and the recipient are hashed too, and the
// reader proves the source queue with the full token, through
// fsq.SamePersistedTreeIdentity after it matches the path. A suffix used
// without that check needs the path in the key.
func RelaySuffix(sourceRootID, messageID, targetRootID, recipient string) string {
	identity, _ := json.Marshal([]string{"amq-owner-relay-v1",
		fsq.PersistedTreeKey("", sourceRootID), messageID, fsq.PersistedTreeKey("", targetRootID), recipient})
	digest := sha256.Sum256(identity)
	return "_relay_" + hex.EncodeToString(digest[:16])
}

// BuildRelay returns the relay of record from sender, sent at now. The body is
// the record's words byte for byte. The caller checks that the record is
// promoted and that sender may relay it.
func BuildRelay(record Record, to RelayRoute, sender string, now time.Time) (format.Message, error) {
	if !route.ValidTreeIdentityToken(to.SourceRootID) || !route.ValidTreeIdentityToken(to.TargetRootID) {
		return format.Message{}, errors.New("an owner relay needs a stable identity of both queues, which native Windows does not have")
	}
	proof := RelayProof{Schema: 1, SourceSession: to.SourceSession, SourceRootID: to.SourceRootID, MessageID: record.MessageID}
	now = now.UTC()
	return format.Message{Header: format.Header{Schema: format.CurrentSchema,
		ID:   now.Format(fsq.IDStampLayout) + RelaySuffix(to.SourceRootID, record.MessageID, to.TargetRootID, to.Recipient),
		From: sender, To: []string{to.Recipient},
		// The thread of a cross-session send between the two seats.
		Thread:  "p2p/" + to.SourceSession + ":" + sender + "__" + to.TargetSession + ":" + to.Recipient,
		Created: now.Format(time.RFC3339Nano), Refs: []string{record.MessageID},
		Kind: format.KindEvent, Priority: format.PriorityNormal, Notify: format.NotifyPassive,
		Context: map[string]any{RelayContext: proof}}, Body: record.Words}, nil
}
