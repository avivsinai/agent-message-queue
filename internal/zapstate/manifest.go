// Package zapstate describes an offline queue family without importing local authority.
package zapstate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/followup"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/receipt"
)

const Schema = "amq/zap-root/v1"
const MaxMetadata = 16 << 20

type Manifest struct {
	Schema      string    `json:"schema"`
	Env         string    `json:"env"`
	Incarnation string    `json:"incarnation"`
	Roots       []Root    `json:"roots"`
	Entries     []Entry   `json:"entries"`
	Handoffs    []Handoff `json:"handoffs,omitempty"`
}

// Handoff binds a seat to one message in a particular family root.
// An explicit waiver identifies the same mailbox but has no message ID.
type Handoff struct {
	Seat   string `json:"seat"`
	Root   string `json:"root"`
	ID     string `json:"id,omitempty"`
	Waived bool   `json:"waived,omitempty"`
}

type Root struct {
	Key       string   `json:"key"`
	Namespace string   `json:"namespace"`
	Host      string   `json:"host,omitempty"`
	Mailboxes []string `json:"mailboxes"`
}
type Entry struct {
	Root   string  `json:"root"`
	Path   string  `json:"path"`
	Class  string  `json:"class"`
	Length int64   `json:"length"`
	SHA256 string  `json:"sha256"`
	Origin *Origin `json:"origin,omitempty"`
}
type Origin struct {
	Mailbox          string   `json:"mailbox"`
	Leaf             string   `json:"leaf"`
	ID               string   `json:"id"`
	Namespace        string   `json:"namespace"`
	Host             string   `json:"host,omitempty"`
	From             string   `json:"from"`
	To               []string `json:"to"`
	CaptureNamespace string   `json:"capture_namespace,omitempty"`
}

func digest(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

func Safe(name string) bool {
	return fs.ValidPath(name) && name != "." && utf8.ValidString(name) && !strings.ContainsAny(name, "\\:") && strings.IndexFunc(name, unicode.IsControl) < 0
}

func Session(name string) bool {
	return name != "" && name != "threads" && !fsq.BaseOwnsDirName(name) && strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789_-") == ""
}

func validTime(value string) bool { _, err := time.Parse(time.RFC3339Nano, value); return err == nil }
func validJSON(data []byte, v any) bool {
	return utf8.Valid(data) && format.RejectDuplicateJSONKeysFold(data, "") == nil && json.Unmarshal(data, v) == nil
}

func Roster(data []byte) (config.Config, error) {
	var cfg config.Config
	var fields map[string]json.RawMessage
	if !validJSON(data, &fields) || len(fields) != 3 || fields["version"] == nil || fields["agents"] == nil || fields["created_utc"] == nil ||
		json.Unmarshal(data, &cfg) != nil || cfg.Version != format.CurrentVersion || !validTime(cfg.CreatedUTC) {
		return cfg, fmt.Errorf("use a plain roster without policy or extra fields")
	}
	seen := map[string]bool{}
	for _, a := range cfg.Agents {
		if fsq.ValidateHandle(a) != nil || seen[a] {
			return cfg, fmt.Errorf("repair invalid or duplicate roster handle")
		}
		seen[a] = true
	}
	return cfg, nil
}

// Classifier validates one physical path and its bytes for an archive.
type Classifier func(root Root, name string, data []byte) (Entry, error)

// Classify applies the same rules to live bytes and to archive blobs.
func Classify(root Root, name string, data []byte) (Entry, error) {
	return classify(root, name, data, "")
}

// ClassifyRetainedConflict classifies a retained conflict after the caller has
// validated its physical name and recovered the original capture filename.
func ClassifyRetainedConflict(root Root, name string, data []byte, original string) (Entry, error) {
	if original == "" {
		return Entry{}, fmt.Errorf("missing original capture filename")
	}
	return classify(root, name, data, original)
}

func classify(root Root, name string, data []byte, original string) (Entry, error) {
	e := Entry{Root: root.Key, Path: name, Length: int64(len(data)), SHA256: digest(data)}
	bad := fmt.Errorf("UNSUPPORTED_STATE: %q: restore valid portable data or use a supported queue", name)
	if !Safe(name) {
		return e, bad
	}
	if name == "meta/config.json" {
		e.Class = "roster"
		if _, err := Roster(data); err != nil {
			return e, fmt.Errorf("UNSUPPORTED_STATE: %s: %w", name, err)
		}
		return e, nil
	}
	if name == displayid.SidecarPath {
		if root.Key != "base" {
			return e, bad
		}
		if _, err := displayid.Decode(data); err != nil {
			return e, fmt.Errorf("UNSUPPORTED_STATE: %s: %v; use an updated reader or restore valid alias state", name, err)
		}
		e.Class = "display_alias"
		return e, nil
	}
	parts := strings.Split(name, "/")
	if len(parts) < 4 || parts[0] != "agents" || fsq.ValidateHandle(parts[1]) != nil {
		return e, bad
	}
	agent, leaf, file := parts[1], strings.Join(parts[2:len(parts)-1], "/"), path.Base(name)
	switch leaf {
	case string(fsq.MailboxInboxNew), string(fsq.MailboxInboxCur), string(fsq.MailboxOutboxSent):
		filename := file
		if original != "" {
			filename = original
		}
		h, err := format.ReadHeader(bytes.NewReader(data))
		if err != nil || len(data) > format.MaxMessageSize || h.ContextError != "" || h.Schema != format.CurrentSchema || h.ID == "" || h.ID+".md" != filename || fsq.ValidateMessageFilename(filename) != nil || h.From == "" || len(h.To) == 0 || h.Thread == "" || !validTime(h.Created) {
			return e, bad
		}
		e.Class = "message"
		e.Origin = &Origin{Mailbox: agent, Leaf: leaf, ID: h.ID, Namespace: root.Namespace, Host: root.Host, From: h.From, To: h.To}
		if capture, ok := h.Context["owner_input"].(map[string]any); ok {
			source, _ := capture["source"].(map[string]any)
			e.Origin.CaptureNamespace, _ = source["root_namespace"].(string)
		}
	case string(fsq.MailboxReceipts):
		var r receipt.Receipt
		if !validJSON(data, &r) || r.Schema != format.CurrentSchema || r.Consumer != agent || r.MsgID == "" || r.Sender == "" || !validTime(r.EmittedAt) || (r.Stage != receipt.StageDrained && r.Stage != receipt.StageDLQ) || receipt.Filename(r.MsgID, r.Consumer, r.Stage) != file {
			return e, bad
		}
		e.Class = "receipt"
	case "remote-files":
		return e, fmt.Errorf("UNSUPPORTED_STATE: %q: pictures stay on their host; remove unreferenced pictures with 'amq cleanup --history-older-than <duration>' and stale staging with 'amq cleanup --tmp-older-than <duration>'", name)
	case string(fsq.MailboxFollowUps):
		if _, err := followup.DecodeTimer(file, data); err != nil {
			return e, bad
		}
		e.Class = "timer"
	case string(fsq.MailboxAckSent), string(fsq.MailboxAckReceived):
		var a struct {
			Schema                     int
			ID                         string `json:"msg_id"`
			From, To, Thread, Received string
		}
		if !validJSON(data, &a) || a.Schema != format.CurrentSchema || a.ID == "" || a.ID+".json" != file || !validTime(a.Received) || a.Thread == "" || fsq.ValidateHandle(a.From) != nil || fsq.ValidateHandle(a.To) != nil || (leaf == string(fsq.MailboxAckSent) && a.From != agent) || (leaf == string(fsq.MailboxAckReceived) && a.To != agent) {
			return e, bad
		}
		e.Class = "ack"
	case string(fsq.MailboxDLQNew), string(fsq.MailboxDLQCur):
		env, header, _, err := fsq.DecodeDLQEnvelope(data)
		if err != nil || format.RejectDuplicateJSONKeysFold(header, "") != nil || (env.SourceDir != fsq.BoxCur && env.SourceDir != fsq.BoxNew) || env.Schema != fsq.DLQSchemaVersion || env.ID == "" || env.ID+".md" != file || fsq.ValidateMessageFilename(env.OriginalFile) != nil || env.FailureReason == "" || !validTime(env.FailureTime) {
			return e, bad
		}
		if env.RetryState != fsq.RetryStateReady && env.RetryState != fsq.RetryStateDelivered {
			return e, fmt.Errorf("UNSETTLED_STATE: %q: reconcile retry evidence before export", name)
		}
		e.Class = "dlq"
	default:
		return e, bad
	}
	return e, nil
}

func (m *Manifest) index() (map[string][]Entry, map[string]Root, error) {
	bad := fmt.Errorf("invalid family membership")
	if m.Schema != Schema || m.Env == "" || m.Incarnation == "" || len(m.Roots) == 0 || m.Roots[0].Key != "base" {
		return nil, nil, bad
	}
	roots := map[string]Root{}
	for i, r := range m.Roots {
		if r.Namespace == "" || i > 0 && (!strings.HasPrefix(r.Key, "session/") || !Session(strings.TrimPrefix(r.Key, "session/")) || r.Key <= m.Roots[i-1].Key) {
			return nil, nil, bad
		}
		for j, a := range r.Mailboxes {
			if fsq.ValidateHandle(a) != nil || j > 0 && a <= r.Mailboxes[j-1] {
				return nil, nil, bad
			}
		}
		roots[r.Key] = r
	}
	for i, h := range m.Handoffs {
		if i > 0 {
			prev := m.Handoffs[i-1]
			if h.Root < prev.Root || h.Root == prev.Root && h.Seat <= prev.Seat {
				return nil, nil, bad
			}
		}
		if _, ok := slices.BinarySearch(roots[h.Root].Mailboxes, h.Seat); !ok {
			return nil, nil, bad
		}
		if h.Waived != (h.ID == "") || !h.Waived && fsq.ValidateMessageFilename(h.ID+".md") != nil {
			return nil, nil, bad
		}
	}
	blobs := map[string][]Entry{}
	claims := map[string]bool{}
	prev := ""
	for _, e := range m.Entries {
		r, ok := roots[e.Root]
		k := e.Root + "\x00" + e.Path
		if !ok || !Safe(e.Path) || k <= prev || e.Length < 0 || e.Length > MaxMetadata || len(e.SHA256) != 64 {
			return nil, nil, bad
		}
		prev = k
		if e.Path == displayid.SidecarPath {
			if e.Root != "base" || e.Class != "display_alias" {
				return nil, nil, bad
			}
		} else if e.Path != "meta/config.json" {
			p := strings.Split(e.Path, "/")
			if len(p) < 4 {
				return nil, nil, bad
			}
			if _, ok := slices.BinarySearch(r.Mailboxes, p[1]); !ok {
				return nil, nil, bad
			}
			if p[2] == "inbox" || p[2] == "dlq" {
				claim := e.Root + "/" + p[1] + "/" + p[2] + "/" + path.Base(e.Path)
				if claims[claim] {
					return nil, nil, fmt.Errorf("UNSETTLED_STATE: %q: reconcile competing claims", e.Path)
				}
				claims[claim] = true
			}
		}
		blobs[e.SHA256] = append(blobs[e.SHA256], e)
	}
	return blobs, roots, nil
}

func checkBlob(entries []Entry, roots map[string]Root, data []byte, classify Classifier) error {
	for _, entry := range entries {
		got, err := classify(roots[entry.Root], entry.Path, data)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, entry) {
			return fmt.Errorf("invalid entry or origin for %q", entry.Path)
		}
	}
	return nil
}
