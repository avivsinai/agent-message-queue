package xferv3

import (
	"bytes"
	"cmp"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3/internal/canon"
)

// whoTag names the service and its version. It is the first field of the
// query and of the signed bytes, so no other signature of the same key reads
// as an agent list.
const whoTag = "amq/who/1"

// The mail exchange uses kinds from 1 and the host move kinds from 20.
const (
	frameWhoQuery byte = 16
	frameWhoReply byte = 17
)

const (
	MaxWhoReplyBytes = 1 << 20
	MaxWhoAgents     = 4096
	MaxWhoLabelBytes = 128
	MaxWhoTaskBytes  = 200
	maxWhoNameBytes  = 255
	maxWhoFieldBytes = 256
	whoNonceN        = 32
	whoHeaderFields  = 9
	whoAgentFields   = 6
	whoTimeN         = 8
	// maxWhoMillis is the last millisecond of the year 9999, the last year
	// that RFC 3339 can write.
	maxWhoMillis = 253402300799999
)

// ErrWho refuses an agent list that does not answer the question that was
// asked.
var ErrWho = fmt.Errorf("xferv3: agent list does not match the request")

// WhoScope is how much of a project one agent list covers. The zero value
// covers nothing and is refused.
type WhoScope struct {
	kind    byte
	session string
}

const (
	whoScopeBase    byte = 1
	whoScopeSession byte = 2
)

// WhoProjectScope covers the base queue and the sessions below it.
func WhoProjectScope() WhoScope { return WhoScope{kind: whoScopeBase} }

// WhoSessionScope covers one session and nothing beside it. It refuses a name
// that an agent list cannot hold.
func WhoSessionScope(session string) (WhoScope, error) {
	if !validWhoSession(session) {
		return WhoScope{}, fmt.Errorf("%w: session", ErrName)
	}
	return WhoScope{kind: whoScopeSession, session: session}, nil
}

// Session is the one session in the scope, or "" for a project scope.
func (s WhoScope) Session() string { return s.session }

func (s WhoScope) valid() bool {
	return s.kind == whoScopeBase && s.session == "" || s.kind == whoScopeSession && validWhoSession(s.session)
}

func (s WhoScope) covers(session string) bool {
	if s.kind == whoScopeSession {
		return session == s.session
	}
	return session == "" || validWhoSession(session)
}

// WhoBinding is what both hosts agreed on before the exchange. Neither side
// takes any of it from the other one.
type WhoBinding struct {
	Issuer     Host
	Generation string
	Project    string
	Scope      WhoScope
}

func (b WhoBinding) valid() bool {
	return b.Issuer.s != "" && parseName(b.Generation) == nil && ValidWhoLabel(b.Project) && b.Scope.valid()
}

// WhoState is what the issuer itself observed about an agent.
type WhoState byte

const (
	WhoUnknown WhoState = iota
	WhoWorking
	WhoIdle
)

func (s WhoState) String() string {
	switch s {
	case WhoWorking:
		return "working"
	case WhoIdle:
		return "idle"
	}
	return "unknown"
}

// WhoAgent is one row. An empty Session is the base queue. An empty Harness,
// a zero Since and an empty Task mean that the issuer does not know them or
// does not show them.
type WhoAgent struct {
	Session string
	Handle  string
	Harness string
	State   WhoState
	Since   time.Time
	Task    string
}

// WhoCard is the agent list of one binding as its issuer observed it.
type WhoCard struct {
	Observed time.Time
	Person   string
	Agents   []WhoAgent
}

// WhoAnswer is a card with a verified signature.
type WhoAnswer struct {
	Card WhoCard
	raw  []byte
}

// Signed returns the signed bytes. OpenWho verifies them again.
func (a WhoAnswer) Signed() []byte { return bytes.Clone(a.raw) }

// QueryWho asks for the agent list of binding once and verifies the answer
// with the pinned key of the issuer. It waits as long as the connection
// lets it: the caller sets the deadline and closes the connection.
func QueryWho(s *Session, pinned ed25519.PublicKey, binding WhoBinding) (WhoAnswer, error) {
	nonce := make([]byte, whoNonceN)
	if _, err := rand.Read(nonce); err != nil {
		return WhoAnswer{}, err
	}
	query := canon.AppendField(nil, []byte(whoTag))
	if err := s.Send(frameWhoQuery, canon.AppendField(query, nonce)); err != nil {
		return WhoAnswer{}, err
	}
	kind, raw, err := s.Recv()
	if err != nil {
		return WhoAnswer{}, err
	}
	if kind != frameWhoReply {
		return WhoAnswer{}, fmt.Errorf("%w: frame kind", ErrWho)
	}
	answer, answered, err := openWho(raw, pinned, binding)
	if err != nil {
		// A complete reply that failed verification is not a silent host.
		if !errors.Is(err, ErrWho) {
			err = fmt.Errorf("%w: %w", ErrWho, err)
		}
		return WhoAnswer{}, err
	}
	if !bytes.Equal(answered, nonce) {
		return WhoAnswer{}, fmt.Errorf("%w: nonce", ErrWho)
	}
	return answer, nil
}

// AnswerWho reads one query and answers it for binding, which the local host
// chose for this peer. The query selects nothing. On an error the caller
// closes the connection, and the peer learns only that no answer came.
func AnswerWho(s *Session, key ed25519.PrivateKey, binding WhoBinding, card func() (WhoCard, error)) error {
	if len(key) != ed25519.PrivateKeySize {
		return ErrSignature
	}
	kind, query, err := s.Recv()
	if err != nil {
		return err
	}
	if kind != frameWhoQuery {
		return fmt.Errorf("%w: frame kind", ErrWho)
	}
	fields, err := canon.Fields(query, 2, whoNonceN)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrLimit, err)
	}
	if string(fields[0]) != whoTag || len(fields[1]) != whoNonceN {
		return fmt.Errorf("%w: query", ErrWho)
	}
	current, err := card()
	if err != nil {
		return err
	}
	// Only the issuer is limited to states this version understands.
	for _, agent := range current.Agents {
		if agent.State > WhoIdle {
			return fmt.Errorf("%w: agent state", ErrWho)
		}
	}
	current.Agents = slices.Clone(current.Agents)
	slices.SortFunc(current.Agents, compareWhoAgents)
	body, err := marshalWho(fields[1], binding, current)
	if err != nil {
		return err
	}
	return s.Send(frameWhoReply, append(body, ed25519.Sign(key, body)...))
}

// OpenWho verifies kept signed bytes for the same pinned key and binding. It
// does not show that they are new.
func OpenWho(signed []byte, pinned ed25519.PublicKey, binding WhoBinding) (WhoAnswer, error) {
	answer, _, err := openWho(signed, pinned, binding)
	return answer, err
}

func openWho(signed []byte, pinned ed25519.PublicKey, binding WhoBinding) (WhoAnswer, []byte, error) {
	if len(signed) <= signatureN || len(signed) > MaxWhoReplyBytes {
		return WhoAnswer{}, nil, ErrLimit
	}
	body, sig := signed[:len(signed)-signatureN], signed[len(signed)-signatureN:]
	if len(pinned) != ed25519.PublicKeySize || !ed25519.Verify(pinned, body, sig) {
		return WhoAnswer{}, nil, ErrSignature
	}
	nonce, card, err := parseWho(body)
	if err != nil {
		return WhoAnswer{}, nil, err
	}
	// The one encoder holds every rule for a card. Equal bytes prove that the
	// answer keeps them and that it is for this binding.
	want, err := marshalWho(nonce, binding, card)
	if err != nil {
		return WhoAnswer{}, nil, err
	}
	if !bytes.Equal(want, body) {
		return WhoAnswer{}, nil, fmt.Errorf("%w: binding", ErrWho)
	}
	// Check the original state byte and timestamp against the signed
	// bytes before hiding a state this version cannot describe.
	for i, agent := range card.Agents {
		if agent.State > WhoIdle {
			card.Agents[i].State = WhoUnknown
			card.Agents[i].Since = time.Time{}
		}
	}
	return WhoAnswer{Card: card, raw: bytes.Clone(signed)}, nonce, nil
}

// marshalWho writes the signed bytes. It refuses a card that is incomplete,
// too large, out of order or outside the scope of binding.
func marshalWho(nonce []byte, binding WhoBinding, card WhoCard) ([]byte, error) {
	if len(nonce) != whoNonceN || !binding.valid() {
		return nil, fmt.Errorf("%w: agent list binding", ErrName)
	}
	if len(card.Agents) > MaxWhoAgents {
		return nil, fmt.Errorf("%w: more than %d agents", ErrLimit, MaxWhoAgents)
	}
	observed, ok := whoMillis(card.Observed)
	if !ok || card.Observed.IsZero() {
		return nil, fmt.Errorf("%w: observation time", ErrLimit)
	}
	if card.Person != "" && !ValidWhoLabel(card.Person) {
		return nil, fmt.Errorf("%w: person", ErrName)
	}
	raw := canon.AppendField(nil, []byte(whoTag))
	raw = canon.AppendField(raw, nonce)
	raw = canon.AppendField(raw, []byte(binding.Issuer.s))
	raw = canon.AppendField(raw, []byte(binding.Generation))
	raw = canon.AppendField(raw, []byte(binding.Project))
	raw = canon.AppendField(raw, append([]byte{binding.Scope.kind}, binding.Scope.session...))
	raw = canon.AppendField(raw, observed)
	raw = canon.AppendField(raw, []byte(card.Person))
	raw = canon.AppendField(raw, binary.BigEndian.AppendUint32(nil, uint32(len(card.Agents))))
	for i, agent := range card.Agents {
		if i > 0 && compareWhoAgents(card.Agents[i-1], agent) >= 0 {
			return nil, fmt.Errorf("%w: agent order", ErrWho)
		}
		since, ok := whoMillis(agent.Since)
		switch {
		case !binding.Scope.covers(agent.Session):
			return nil, fmt.Errorf("%w: agent outside the scope", ErrWho)
		case !validWhoName(agent.Handle), agent.Harness != "" && !validWhoName(agent.Harness):
			return nil, fmt.Errorf("%w: agent", ErrName)
		case !ok, agent.State == WhoUnknown && !agent.Since.IsZero():
			return nil, fmt.Errorf("%w: agent state", ErrWho)
		case agent.Task != "" && !ValidWhoTask(agent.Task):
			return nil, fmt.Errorf("%w: task", ErrName)
		}
		raw = canon.AppendField(raw, []byte(agent.Session))
		raw = canon.AppendField(raw, []byte(agent.Handle))
		raw = canon.AppendField(raw, []byte(agent.Harness))
		raw = canon.AppendField(raw, []byte{byte(agent.State)})
		raw = canon.AppendField(raw, since)
		raw = canon.AppendField(raw, []byte(agent.Task))
		if len(raw) > MaxWhoReplyBytes-signatureN {
			return nil, fmt.Errorf("%w: agent list exceeds %d bytes", ErrLimit, MaxWhoReplyBytes)
		}
	}
	return raw, nil
}

// parseWho reads the nonce and the card out of signed bytes. It checks only
// what it needs to read them; openWho compares the rest.
func parseWho(body []byte) ([]byte, WhoCard, error) {
	header, rest, err := whoFields(body, whoHeaderFields)
	if err != nil {
		return nil, WhoCard{}, err
	}
	observed, ok := whoTime(header[6])
	if !ok || len(header[8]) != 4 {
		return nil, WhoCard{}, ErrLimit
	}
	count := binary.BigEndian.Uint32(header[8])
	if count > MaxWhoAgents {
		return nil, WhoCard{}, ErrLimit
	}
	card := WhoCard{Observed: observed, Person: string(header[7])}
	for range count {
		var row [][]byte
		if row, rest, err = whoFields(rest, whoAgentFields); err != nil {
			return nil, WhoCard{}, err
		}
		since, ok := whoTime(row[4])
		if !ok || len(row[3]) != 1 {
			return nil, WhoCard{}, ErrLimit
		}
		card.Agents = append(card.Agents, WhoAgent{
			Session: string(row[0]),
			Handle:  string(row[1]),
			Harness: string(row[2]),
			State:   WhoState(row[3][0]),
			Since:   since,
			Task:    string(row[5]),
		})
	}
	if len(rest) != 0 {
		return nil, WhoCard{}, fmt.Errorf("%w: trailing bytes", ErrLimit)
	}
	return header[1], card, nil
}

func whoFields(raw []byte, n int) ([][]byte, []byte, error) {
	out := make([][]byte, n)
	var err error
	for i := range out {
		if out[i], raw, err = canon.ReadField(raw, maxWhoFieldBytes); err != nil {
			return nil, nil, fmt.Errorf("%w: %v", ErrLimit, err)
		}
	}
	return out, raw, nil
}

func compareWhoAgents(a, b WhoAgent) int {
	return cmp.Or(strings.Compare(a.Session, b.Session), strings.Compare(a.Handle, b.Handle))
}

// whoMillis writes a time as milliseconds. A zero time is 0, which means that
// the time is not known.
func whoMillis(t time.Time) ([]byte, bool) {
	var millis int64
	if !t.IsZero() {
		if millis = t.UnixMilli(); millis <= 0 || millis > maxWhoMillis {
			return nil, false
		}
	}
	return binary.BigEndian.AppendUint64(nil, uint64(millis)), true
}

func whoTime(raw []byte) (time.Time, bool) {
	if len(raw) != whoTimeN {
		return time.Time{}, false
	}
	millis := binary.BigEndian.Uint64(raw)
	if millis == 0 {
		return time.Time{}, true
	}
	if millis > maxWhoMillis {
		return time.Time{}, false
	}
	return time.UnixMilli(int64(millis)).UTC(), true
}

// validWhoSession accepts each folder name that a terminal can show on one
// line, because older sessions have names with spaces and other letters.
func validWhoSession(s string) bool {
	return validWhoText(s, maxWhoNameBytes) && s != "." && s != ".." && !strings.ContainsAny(s, `/\`)
}

// validWhoName is the name of a mailbox or a harness.
func validWhoName(s string) bool {
	if len(s) == 0 || len(s) > maxWhoNameBytes || s == "." || s == ".." {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '_' && r != '-'
	})
}

// ValidWhoLabel reports whether s can name a person or a project in an agent
// list. A label is one line that a terminal can show, and never a path.
func ValidWhoLabel(s string) bool {
	return validWhoText(s, MaxWhoLabelBytes) && !strings.ContainsAny(s, `/\`)
}

// ValidWhoTask reports whether s can be a task title in an agent list.
func ValidWhoTask(s string) bool { return validWhoText(s, MaxWhoTaskBytes) }

func validWhoText(s string, max int) bool {
	return s != "" && len(s) <= max && utf8.ValidString(s) && strings.TrimSpace(s) == s &&
		!strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}
