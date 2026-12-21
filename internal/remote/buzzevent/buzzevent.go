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
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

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

// Event is one signed Buzz event verified offline without a relay client or
// WebSocket stack. Its id serialization is byte-identical to the pinned nostr
// library's event id serialization.
type Event struct {
	ID        string     `json:"id"`
	PubKey    string     `json:"pubkey"`
	CreatedAt int64      `json:"created_at"`
	Kind      int        `json:"kind"`
	Tags      [][]string `json:"tags"`
	Content   string     `json:"content"`
	Sig       string     `json:"sig"`
}

// Parse decodes one JSON-encoded signed event object. It requires valid UTF-8,
// exactly the seven lowercase event keys once each, no extra or case-variant
// keys, and non-null tags and tag items.
func Parse(raw []byte) (Event, error) {
	if !utf8.Valid(raw) {
		return Event{}, errors.New("buzz event is not valid UTF-8")
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return Event{}, errors.New("buzz event is not a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return Event{}, errors.New("buzz event is not a JSON object")
	}
	var evt Event
	const requiredKeys = 7
	seen := make(map[string]bool, requiredKeys)
	for dec.More() {
		before := dec.InputOffset()
		keyTok, err := dec.Token()
		if err != nil {
			return Event{}, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return Event{}, errors.New("buzz event key is not a string")
		}
		after := dec.InputOffset()
		rawKey := bytes.TrimSpace(bytes.TrimLeft(trimmed[before:after], " \t\r\n,"))
		if !bytes.Equal(rawKey, []byte(`"`+key+`"`)) {
			return Event{}, errors.New("buzz event key must not be escaped")
		}
		if seen[key] {
			return Event{}, errors.New("buzz event repeats key " + key)
		}
		seen[key] = true
		switch key {
		case "id":
			s, err := decodeStrictString(dec)
			if err != nil {
				return Event{}, err
			}
			evt.ID = s
		case "pubkey":
			s, err := decodeStrictString(dec)
			if err != nil {
				return Event{}, err
			}
			evt.PubKey = s
		case "created_at":
			n, err := decodeStrictInt64(dec)
			if err != nil {
				return Event{}, err
			}
			evt.CreatedAt = n
		case "kind":
			n, err := decodeStrictInt64(dec)
			if err != nil || n < 0 || n > 65535 {
				return Event{}, errors.New("buzz event kind is invalid")
			}
			evt.Kind = int(n)
		case "tags":
			tags, err := decodeStrictTags(dec)
			if err != nil {
				return Event{}, err
			}
			evt.Tags = tags
		case "content":
			s, err := decodeStrictString(dec)
			if err != nil {
				return Event{}, err
			}
			evt.Content = s
		case "sig":
			s, err := decodeStrictString(dec)
			if err != nil {
				return Event{}, err
			}
			evt.Sig = s
		default:
			return Event{}, errors.New("buzz event has unexpected key " + key)
		}
	}
	endTok, err := dec.Token()
	if err != nil || endTok != json.Delim('}') {
		return Event{}, errors.New("buzz event object is malformed")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Event{}, errors.New("buzz event has trailing data")
	}
	if len(seen) != requiredKeys {
		return Event{}, errors.New("buzz event is missing required keys")
	}
	return evt, nil
}

func decodeStrictString(dec *json.Decoder) (string, error) {
	tok, err := dec.Token()
	if err != nil {
		return "", err
	}
	s, ok := tok.(string)
	if !ok {
		return "", errors.New("buzz event string field is not a string")
	}
	return s, nil
}

func decodeStrictInt64(dec *json.Decoder) (int64, error) {
	tok, err := dec.Token()
	if err != nil {
		return 0, err
	}
	num, ok := tok.(json.Number)
	if !ok {
		return 0, errors.New("buzz event integer field is not a number")
	}
	raw := num.String()
	if strings.ContainsAny(raw, ".eE") {
		return 0, errors.New("buzz event integer field is not an integer")
	}
	return strconv.ParseInt(raw, 10, 64)
}

func decodeStrictTags(dec *json.Decoder) ([][]string, error) {
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('[') {
		return nil, errors.New("buzz event tags is not an array")
	}
	tags := [][]string{}
	for dec.More() {
		inner, err := dec.Token()
		if err != nil || inner != json.Delim('[') {
			return nil, errors.New("buzz event tag is not an array")
		}
		tag := []string{}
		for dec.More() {
			item, err := decodeStrictString(dec)
			if err != nil {
				return nil, err
			}
			tag = append(tag, item)
		}
		endInner, err := dec.Token()
		if err != nil || endInner != json.Delim(']') {
			return nil, errors.New("buzz event tag is malformed")
		}
		tags = append(tags, tag)
	}
	endTok, err := dec.Token()
	if err != nil || endTok != json.Delim(']') {
		return nil, errors.New("buzz event tags is malformed")
	}
	return tags, nil
}

// CreatedAtTime returns the event's Unix creation timestamp.
func (e Event) CreatedAtTime() time.Time {
	return time.Unix(e.CreatedAt, 0)
}

// checkID reports whether e.ID equals the SHA-256 hash of e under the
// serialization byte-identical to the pinned nostr library's event id hash.
func (e Event) checkID() bool {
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

// verifySignature reports whether e.Sig is a valid BIP-340 Schnorr signature
// by e.PubKey over the SHA-256 hash byte-identical to the pinned nostr
// library's event id hash.
func (e Event) verifySignature() bool {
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
	if !evt.checkID() {
		return ErrWrongID
	}
	if !evt.verifySignature() {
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
			writeEventString(h, item)
		}
		_, _ = h.Write([]byte{']'})
	}
	_, _ = h.Write([]byte("],"))
	writeEventString(h, e.Content)
	_, _ = h.Write([]byte{']'})
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

// writeEventString writes s with the exact escaping byte-identical to the
// pinned nostr library's event id serialization: only ", \, \n, \r, and \t are
// escaped; all other bytes are hashed verbatim.
func writeEventString(h hash.Hash, s string) {
	_, _ = h.Write([]byte{'"'})
	start := 0
	for i := 0; i < len(s); i++ {
		var esc []byte
		switch s[i] {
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
