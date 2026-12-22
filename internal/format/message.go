package format

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Schema and version constants.
const (
	CurrentSchema  = 1
	CurrentVersion = 1
)

// MaxMessageSize is the maximum allowed message file size (10 MB).
const MaxMessageSize = 10 * 1024 * 1024

const (
	frontmatterStartLine = "---json"
	frontmatterStart     = frontmatterStartLine + "\n"
	frontmatterEnd       = "\n---\n"
	// frontmatterSpace is the blank space both parsers skip around the end
	// marker, so a header ReadHeader accepts is one ParseMessage accepts.
	frontmatterSpace = " \t\r\n"
)

// Sentinel errors for message parsing.
var (
	ErrMissingFrontmatterStart = errors.New("missing frontmatter start")
	ErrMissingFrontmatterEnd   = errors.New("missing frontmatter end")
	ErrMessageTooLarge         = errors.New("message exceeds maximum size")
)

const (
	NotifyWake    = "wake"
	NotifyPassive = "passive"
)

// IsValidNotify reports whether intent is explicit or uses the legacy default.
func IsValidNotify(notify string) bool {
	return notify == "" || notify == NotifyWake || notify == NotifyPassive
}

// Priority constants for co-op mode message handling.
const (
	PriorityUrgent = "urgent"
	PriorityNormal = "normal"
	PriorityLow    = "low"
)

// Kind constants for co-op mode message classification.
const (
	KindBrainstorm     = "brainstorm"
	KindReviewRequest  = "review_request"
	KindReviewResponse = "review_response"
	KindQuestion       = "question"
	KindAnswer         = "answer"
	KindDecision       = "decision"
	KindStatus         = "status"
	KindTodo           = "todo"
	// KindEvent is an untrusted external timeline event, forwarded by a local
	// remote-runtime subscriber from a linked service. Default priority is low
	// (never outranks peer work), and it is excluded from thread.OpenerKinds
	// (so a batch never opens a reply obligation or appears in "Needs you").
	// Seat tooling reads the untrusted-data label to separate event mail from
	// peer requests.
	KindEvent = "event"
)

// Header is the JSON frontmatter stored at the top of each message file.
type Header struct {
	Schema  int      `json:"schema"`
	ID      string   `json:"id"`
	From    string   `json:"from"`
	To      []string `json:"to"`
	Thread  string   `json:"thread"`
	Subject string   `json:"subject,omitempty"`
	Created string   `json:"created"`
	Refs    []string `json:"refs,omitempty"`

	// Co-op mode fields (optional, for inter-agent communication)
	Notify   string         `json:"notify,omitempty"`
	Priority string         `json:"priority,omitempty"` // urgent, normal, low
	Kind     string         `json:"kind,omitempty"`     // message kind (see ValidKinds())
	Labels   []string       `json:"labels,omitempty"`   // free-form tags
	Context  map[string]any `json:"context,omitempty"`  // structured context (paths, symbols, etc.)

	// Cross-session reply routing (optional). Set automatically when sending
	// via --session. Allows replies to route back to the sender's session.
	ReplyTo string `json:"reply_to,omitempty"` // e.g., "claude@auth"

	// Cross-project reply routing (optional). Set automatically when sending
	// via --project. Contains the sender's project name so replies can route
	// back to the correct project via peer lookup.
	ReplyProject string `json:"reply_project,omitempty"` // e.g., "amq-core"

	// Sender's project name (optional). Set automatically on cross-project
	// sends so receivers can distinguish same-handle senders from different
	// projects (e.g., "claude" in project A vs "claude" in project B).
	FromProject string `json:"from_project,omitempty"` // e.g., "homelab-ai"
	// ReplyBy is when the sender expects a reply, RFC 3339 UTC; advisory,
	// set only by a send that arms a follow-up.
	ReplyBy string `json:"reply_by,omitempty"`
	// NewsBy is when the sender expects the recipient's first reply about
	// this request, RFC 3339 UTC; advisory, set only by a send that arms a
	// news clock.
	NewsBy string `json:"news_by,omitempty"`

	// ContextError records the first repeated context key the raw frontmatter
	// held, found by the same walk the write path uses on --context. It is
	// never serialized into the message file: a map decode has already folded
	// the repeat, so only the raw bytes hold it. Empty when the context is
	// clean. A reader treats a message with the fact set as one whose
	// decision block is not valid, never as one without a decision.
	ContextError string `json:"-"`
}

// Message is the in-memory representation of a message file.
type Message struct {
	Header Header
	Body   string
}

// validPriorities returns the list of valid priority values.
func validPriorities() []string {
	return []string{PriorityUrgent, PriorityNormal, PriorityLow}
}

// ValidKinds returns the list of valid kind values.
func ValidKinds() []string {
	return []string{KindBrainstorm, KindReviewRequest, KindReviewResponse, KindQuestion, KindAnswer, KindDecision, KindStatus, KindTodo, KindEvent}
}

// ValidKindsList returns a comma-joined string of valid kind values for usage messages.
func ValidKindsList() string {
	return strings.Join(ValidKinds(), ", ")
}

// DefaultPriority is the priority a message of the given kind carries when
// the sender names none. status is low: progress reports must not compete
// with review requests, questions and decisions in a peer's inbox. Every
// other kind is normal. An empty kind has no default.
func DefaultPriority(kind string) string {
	switch kind {
	case "":
		return ""
	case KindStatus, KindEvent:
		return PriorityLow
	default:
		return PriorityNormal
	}
}

// IsValidPriority returns true if the priority is valid or empty.
func IsValidPriority(p string) bool {
	if p == "" {
		return true
	}
	for _, v := range validPriorities() {
		if p == v {
			return true
		}
	}
	return false
}

// IsValidKind returns true if the kind is valid or empty.
func IsValidKind(k string) bool {
	if k == "" {
		return true
	}
	for _, v := range ValidKinds() {
		if k == v {
			return true
		}
	}
	return false
}

func (m Message) Marshal() ([]byte, error) {
	return m.marshal(false)
}

// MarshalPreserveBody keeps the exact body, including a missing final newline.
// Use it when the body is evidence rather than ordinary Markdown.
func (m Message) MarshalPreserveBody() ([]byte, error) {
	return m.marshal(true)
}

func (m Message) marshal(preserveBody bool) ([]byte, error) {
	if m.Header.Schema == 0 {
		m.Header.Schema = CurrentSchema
	}
	if m.Header.Created == "" {
		m.Header.Created = time.Now().UTC().Format(time.RFC3339Nano)
	}
	b, err := json.MarshalIndent(m.Header, "", "  ")
	if err != nil {
		return nil, err
	}
	body := m.Body
	if !preserveBody && body != "" && !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	out := make([]byte, 0, len(frontmatterStart)+len(b)+len(frontmatterEnd)+len(body))
	out = append(out, frontmatterStart...)
	out = append(out, b...)
	out = append(out, frontmatterEnd...)
	out = append(out, body...)
	return out, nil
}

func ParseMessage(data []byte) (Message, error) {
	headerBytes, body, err := splitFrontmatter(data)
	if err != nil {
		return Message{}, err
	}
	header, err := decodeHeaderBytes(headerBytes)
	if err != nil {
		return Message{}, err
	}
	return Message{Header: header, Body: string(body)}, nil
}

func ParseHeader(data []byte) (Header, error) {
	headerBytes, _, err := splitFrontmatter(data)
	if err != nil {
		return Header{}, err
	}
	return decodeHeaderBytes(headerBytes)
}

// decodeHeaderBytes is the one decoder of header bytes. Every decoder goes
// through it — the stream reader in ReadHeader, the byte decoders behind
// ParseHeader and ParseMessage — so the repeated-context-key fact survives
// on every route a reader takes. The fact is recorded in context only: a
// repeated key anywhere inside context is the ambiguity that folds two
// decisions; a duplicate of an unrelated envelope key is not attributed to
// context.
func decodeHeaderBytes(headerBytes []byte) (Header, error) {
	var header Header
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return Header{}, fmt.Errorf("parse frontmatter: %w", err)
	}
	header.ContextError = FirstDuplicateContextKey(headerBytes)
	return header, nil
}

func ReadMessageFile(path string) (Message, error) {
	file, info, err := fsq.OpenRegularNoFollow(path)
	if err != nil {
		return Message{}, err
	}
	defer func() { _ = file.Close() }()
	if info.Size() > MaxMessageSize {
		return Message{}, fmt.Errorf("%w: %d bytes", ErrMessageTooLarge, info.Size())
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxMessageSize+1))
	if err != nil {
		return Message{}, err
	}
	return ParseMessage(data)
}

// ReadMessageBytesRoot reads a root-relative message and its exact bytes
// through the pinned DeliveryRoot. The stat and bounded reader both enforce
// MaxMessageSize before an oversize body can be allocated.
func ReadMessageBytesRoot(root *fsq.DeliveryRoot, name string) ([]byte, Message, error) {
	file, info, err := root.OpenRegularNoFollow(name)
	if err != nil {
		return nil, Message{}, err
	}
	defer func() { _ = file.Close() }()
	if info.Size() > MaxMessageSize {
		return nil, Message{}, fmt.Errorf("%w: %d bytes", ErrMessageTooLarge, info.Size())
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxMessageSize+1))
	if err != nil {
		return nil, Message{}, err
	}
	if len(data) > MaxMessageSize {
		return nil, Message{}, fmt.Errorf("%w: more than %d bytes", ErrMessageTooLarge, MaxMessageSize)
	}
	msg, err := ParseMessage(data)
	if err != nil {
		return nil, Message{}, err
	}
	return data, msg, nil
}

// ReadMessageFileRoot reads a root-relative message file through the pinned
// DeliveryRoot (VerifyBase + os.SameFile), refusing symlinks and detecting
// replacement during open. Use this instead of ReadMessageFile when a pinned
// root is available, so reads stay attached to the authorized physical root.
func ReadMessageFileRoot(root *fsq.DeliveryRoot, name string) (Message, error) {
	_, msg, err := ReadMessageBytesRoot(root, name)
	return msg, err
}

// ReadHeaderFileRoot reads the header of a root-relative message file
// through the pinned DeliveryRoot, as ReadMessageFileRoot reads the message.
func ReadHeaderFileRoot(root *fsq.DeliveryRoot, name string) (Header, error) {
	file, _, err := root.OpenRegularNoFollow(name)
	if err != nil {
		return Header{}, err
	}
	defer func() { _ = file.Close() }()
	return ReadHeader(file)
}

func ReadHeaderFile(path string) (Header, error) {
	file, _, err := fsq.OpenRegularNoFollow(path)
	if err != nil {
		return Header{}, err
	}
	defer func() { _ = file.Close() }()
	return ReadHeader(file)
}

func ReadHeader(r io.Reader) (Header, error) {
	lr := io.LimitReader(r, MaxMessageSize)
	br := bufio.NewReader(lr)
	line, err := br.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return Header{}, err
	}
	line = strings.TrimRight(line, "\r\n")
	if line != frontmatterStartLine {
		return Header{}, ErrMissingFrontmatterStart
	}
	if errors.Is(err, io.EOF) {
		return Header{}, ErrMissingFrontmatterEnd
	}

	rawFrontmatter := &bytes.Buffer{}
	tee := io.TeeReader(br, rawFrontmatter)
	dec := json.NewDecoder(tee)
	var header Header
	decodeErr := dec.Decode(&header)
	frontmatterBytes := rawFrontmatter.Bytes()
	rawFrontmatter.Reset()
	if decodeErr != nil {
		var fieldErr *json.UnmarshalTypeError
		if !errors.As(decodeErr, &fieldErr) || fieldErr.Field != "notify" {
			return Header{}, fmt.Errorf("parse frontmatter: %w", decodeErr)
		}
	}
	rest := io.MultiReader(dec.Buffered(), br)
	if err := consumeFrontmatterEnd(bufio.NewReader(rest)); err != nil {
		return Header{}, err
	}
	// The raw frontmatter is the only place a repeated key still exists; a
	// map decode keeps the last one silently. Record the first repeat the
	// same walk the write path refuses, and leave the header readable: the
	// consumer decides what the fact costs, this parse does not.
	header.ContextError = FirstDuplicateContextKey(frontmatterBytes)
	if decodeErr != nil {
		// Hooks can still announce the identified message. Consumers must
		// treat the error as malformed frontmatter and keep their DLQ path.
		return header, fmt.Errorf("parse frontmatter: %w", decodeErr)
	}
	return header, nil
}

func splitFrontmatter(data []byte) ([]byte, []byte, error) {
	if len(data) > MaxMessageSize {
		return nil, nil, fmt.Errorf("%w: %d bytes", ErrMessageTooLarge, len(data))
	}
	if !bytes.HasPrefix(data, []byte(frontmatterStartLine)) {
		return nil, nil, ErrMissingFrontmatterStart
	}
	prefixLength := len(frontmatterStartLine)
	switch {
	case bytes.HasPrefix(data[prefixLength:], []byte("\n")):
		prefixLength++
	case bytes.HasPrefix(data[prefixLength:], []byte("\r\n")):
		prefixLength += 2
	default:
		return nil, nil, ErrMissingFrontmatterStart
	}
	payload := data[prefixLength:]
	dec := json.NewDecoder(bytes.NewReader(payload))
	var header json.RawMessage
	if err := dec.Decode(&header); err != nil {
		return nil, nil, fmt.Errorf("parse frontmatter json: %w", err)
	}
	rest := payload[dec.InputOffset():]
	rest = bytes.TrimLeft(rest, frontmatterSpace)
	if !bytes.HasPrefix(rest, []byte("---")) {
		return nil, nil, ErrMissingFrontmatterEnd
	}
	// The end marker may carry trailing spaces and tabs.
	rest = bytes.TrimLeft(rest[len("---"):], " \t\r")
	if !bytes.HasPrefix(rest, []byte("\n")) {
		return nil, nil, ErrMissingFrontmatterEnd
	}
	body := rest[len("\n"):]
	return header, body, nil
}

func consumeFrontmatterEnd(br *bufio.Reader) error {
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				return ErrMissingFrontmatterEnd
			}
			return err
		}
		line = strings.Trim(line, frontmatterSpace)
		if line == "" {
			continue
		}
		if line == "---" {
			return nil
		}
		return ErrMissingFrontmatterEnd
	}
}

// HasContextKeyFold reports whether ctx contains any key matching target case-insensitively.
func HasContextKeyFold(ctx map[string]any, target string) bool {
	for k := range ctx {
		if strings.EqualFold(k, target) {
			return true
		}
	}
	return false
}

// Timestamped is implemented by types that have a Created timestamp and ID for sorting.
type Timestamped interface {
	GetCreated() string
	GetID() string
	GetRawTime() time.Time
}

// SortByTimestamp sorts a slice of Timestamped items by time, then by ID for stability.
// Items with a parsed time sort before items without one, so the order stays
// transitive when only some items carry a parsed time.
func SortByTimestamp[T Timestamped](items []T) {
	sort.Slice(items, func(i, j int) bool {
		ti, tj := items[i].GetRawTime(), items[j].GetRawTime()
		if ti.IsZero() != tj.IsZero() {
			return !ti.IsZero()
		}
		if !ti.IsZero() {
			if ti.Equal(tj) {
				return items[i].GetID() < items[j].GetID()
			}
			return ti.Before(tj)
		}
		ci, cj := items[i].GetCreated(), items[j].GetCreated()
		if ci == cj {
			return items[i].GetID() < items[j].GetID()
		}
		return ci < cj
	})
}
