// Package buzzevent verifies one signed Buzz channel message offline: its
// id is the hash of its content, its author signed it, and it is the
// plaintext message of the channel that was asked for. A caller that holds
// such an event can carry it as proof of who wrote it; any consumer can
// verify it again. DropMentions gives the text of a message without its
// leading mentions.
package buzzevent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

// KindChannelMessage is the kind of a plaintext Buzz channel message.
const KindChannelMessage = 9

// channelTag names the tag that carries a channel message's channel id.
const channelTag = "h"

var (
	// ErrWrongID means the event's id is not the hash of its content.
	ErrWrongID = errors.New("buzz event id differs from the requested id")
	// ErrWrongKind means the event is not a plaintext channel message.
	ErrWrongKind = errors.New("buzz event is not a plaintext channel message")
	// ErrWrongChannel means the event does not carry exactly one channel
	// tag equal to the requested channel.
	ErrWrongChannel = errors.New("buzz event is not in the requested channel")
	// ErrBadSignature means the event's signature is not its author's.
	ErrBadSignature = errors.New("buzz event signature does not verify")
)

// Event is one NIP-01 signed Buzz event verified offline without a relay
// client or WebSocket stack.
type Event struct {
	ID        string     `json:"id"`
	PubKey    string     `json:"pubkey"`
	CreatedAt int64      `json:"created_at"`
	Kind      int        `json:"kind"`
	Tags      [][]string `json:"tags"`
	Content   string     `json:"content"`
	Sig       string     `json:"sig"`
}

// Parse decodes one JSON-encoded NIP-01 event object.
func Parse(raw []byte) (Event, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return Event{}, errors.New("buzz event is not a JSON object")
	}
	var evt Event
	if err := json.Unmarshal(trimmed, &evt); err != nil {
		return Event{}, err
	}
	return evt, nil
}

// CreatedAtTime returns the event's Unix creation timestamp.
func (e Event) CreatedAtTime() time.Time {
	return time.Unix(e.CreatedAt, 0)
}

// CheckID reports whether e.ID is the canonical NIP-01 SHA-256 hash of e.
func (e Event) CheckID() bool {
	if !isLowerHex(e.PubKey, 64) {
		return false
	}
	idBytes, ok := decodeLowerHex(e.ID, 32)
	if !ok {
		return false
	}
	want := e.computeID()
	return bytes.Equal(idBytes, want[:])
}

// VerifySignature reports whether e.Sig is a valid BIP-340 Schnorr signature
// by e.PubKey over the canonical NIP-01 SHA-256 hash of e.
func (e Event) VerifySignature() bool {
	pubBytes, ok := decodeLowerHex(e.PubKey, 32)
	if !ok {
		return false
	}
	sigBytes, ok := decodeLowerHex(e.Sig, 64)
	if !ok {
		return false
	}
	pub, err := schnorr.ParsePubKey(pubBytes)
	if err != nil {
		return false
	}
	sig, err := schnorr.ParseSignature(sigBytes)
	if err != nil {
		return false
	}
	id := e.computeID()
	return sig.Verify(id[:], pub)
}

// Verify accepts evt when its id is the hash of its content, its author
// signed it, and it is the plaintext message in channel.
func Verify(evt Event, channel string) error {
	if !evt.CheckID() {
		return ErrWrongID
	}
	if !evt.VerifySignature() {
		return ErrBadSignature
	}
	if evt.Kind != KindChannelMessage {
		return ErrWrongKind
	}
	var channels []string
	for _, tag := range evt.Tags {
		if len(tag) >= 2 && tag[0] == channelTag {
			channels = append(channels, tag[1])
		}
	}
	if len(channels) != 1 || channels[0] != channel {
		return ErrWrongChannel
	}
	return nil
}

// DropMentions trims a message's text and drops its leading mentions. Line
// breaks stay: one line can answer each question of a dialog.
func DropMentions(text string) string {
	text = strings.TrimSpace(text)
	for {
		end := strings.IndexFunc(text, unicode.IsSpace)
		if end < 0 || (!strings.HasPrefix(text, "@") && !strings.HasPrefix(text, "nostr:")) {
			return text
		}
		text = strings.TrimSpace(text[end:])
	}
}

func (e Event) computeID() [32]byte {
	h := sha256.New()
	_, _ = h.Write([]byte(`[0,"`))
	_, _ = h.Write([]byte(e.PubKey))
	_, _ = h.Write([]byte(`",`))
	var numBuf [24]byte
	_, _ = h.Write(strconv.AppendInt(numBuf[:0], e.CreatedAt, 10))
	_, _ = h.Write([]byte{','})
	_, _ = h.Write(strconv.AppendInt(numBuf[:0], int64(e.Kind), 10))
	_, _ = h.Write([]byte(",["))
	for i, tag := range e.Tags {
		if i > 0 {
			_, _ = h.Write([]byte{','})
		}
		_, _ = h.Write([]byte{'['})
		for j, item := range tag {
			if j > 0 {
				_, _ = h.Write([]byte{','})
			}
			writeNIP01String(h, item)
		}
		_, _ = h.Write([]byte{']'})
	}
	_, _ = h.Write([]byte("],"))
	writeNIP01String(h, e.Content)
	_, _ = h.Write([]byte{']'})
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

// writeNIP01String writes s as a canonical NIP-01 UTF-8 JSON string without
// HTML escaping.
func writeNIP01String(h hash.Hash, s string) {
	const hexDigits = "0123456789abcdef"
	_, _ = h.Write([]byte{'"'})
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		var esc []byte
		switch c {
		case '"':
			esc = []byte(`\"`)
		case '\\':
			esc = []byte(`\\`)
		case '\n':
			esc = []byte(`\n`)
		case '\r':
			esc = []byte(`\r`)
		case '\t':
			esc = []byte(`\t`)
		case '\b':
			esc = []byte(`\b`)
		case '\f':
			esc = []byte(`\f`)
		default:
			if c < 0x20 {
				esc = []byte{'\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0x0f]}
			}
		}
		if esc != nil {
			if i > start {
				_, _ = h.Write([]byte(s[start:i]))
			}
			_, _ = h.Write(esc)
			start = i + 1
		}
	}
	if start < len(s) {
		_, _ = h.Write([]byte(s[start:]))
	}
	_, _ = h.Write([]byte{'"'})
}

func isLowerHex(s string, wantLen int) bool {
	if len(s) != wantLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func decodeLowerHex(s string, wantBytes int) ([]byte, bool) {
	if !isLowerHex(s, wantBytes*2) {
		return nil, false
	}
	out := make([]byte, wantBytes)
	if _, err := hex.Decode(out, []byte(s)); err != nil {
		return nil, false
	}
	return out, true
}
