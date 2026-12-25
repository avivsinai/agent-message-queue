// Package displayid reads stable display aliases for canonical message IDs.
// Aliases are indexes only: they carry no owner proof or execution authority.
package displayid

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	schema          = 1
	SidecarPath     = "meta/display-aliases.json"
	SidecarLockPath = "meta/display-aliases.lock"
	MaxSidecarSize  = 16 << 20 // Keep this within the archive metadata bound.
)

type Kind string

const (
	KindOwnerRecord   Kind = "owner_record"
	KindStandingOrder Kind = "standing_order"
)

var kinds = []Kind{KindOwnerRecord, KindStandingOrder}

type Target struct {
	Root string `json:"root"`
	ID   string `json:"id"`
}

var (
	ErrMalformed = errors.New("malformed display alias")
	ErrNotFound  = errors.New("display alias not found")
)

// Error gives callers a stable code and a machine-readable reason without
// making them parse the human-facing message.
type Error struct {
	Code   string
	Reason string
	Value  string
}

func (e *Error) Error() string {
	if e.Value == "" {
		return e.Code + ": " + e.Reason
	}
	return e.Code + ": " + e.Reason + ": " + e.Value
}

func (e *Error) Is(target error) bool {
	switch target {
	case ErrMalformed:
		return e.Code == "malformed"
	case ErrNotFound:
		return e.Code == "not_found"
	default:
		return false
	}
}

func ErrorCode(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func ErrorReason(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return ""
}

func errorf(code, reason, format string, args ...any) error {
	return &Error{Code: code, Reason: reason, Value: fmt.Sprintf(format, args...)}
}

// AliasIntent reports whether a bare ID must be parsed as an alias rather than
// fall through to a same-named canonical file. Qualified IDs are canonical.
func AliasIntent(value string) bool {
	value = strings.TrimLeftFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) })
	if value == "" || strings.Contains(value, "#") {
		return false
	}
	upper := strings.ToUpper(value)
	if strings.HasPrefix(upper, "OR-") {
		return true
	}
	if upper == "N" || upper == "S" {
		return true
	}
	if len(value) < 2 || (upper[0] != 'N' && upper[0] != 'S') {
		return false
	}
	r, _ := utf8.DecodeRuneInString(value[1:])
	return unicode.IsDigit(r) || r == '+' || r == '-'
}

// Parse returns the alias kind, positive number, and canonical display form.
func Parse(value string) (Kind, uint64, string, error) {
	bad := func() (Kind, uint64, string, error) {
		return "", 0, "", errorf("malformed", "invalid_alias", "%q", value)
	}
	var kind Kind
	var digits string
	switch {
	case strings.HasPrefix(value, "OR-"):
		kind, digits = KindOwnerRecord, strings.TrimPrefix(value, "OR-")
	case strings.HasPrefix(value, "S"):
		kind, digits = KindStandingOrder, strings.TrimPrefix(value, "S")
	default:
		return bad()
	}
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return bad()
	}
	if kind == KindStandingOrder && len(digits) > 1 && digits[0] == '0' {
		return bad()
	}
	number, err := strconv.ParseUint(digits, 10, 64)
	if err != nil || number == 0 {
		return bad()
	}
	if kind == KindOwnerRecord {
		return kind, number, fmt.Sprintf("OR-%04d", number), nil
	}
	return kind, number, fmt.Sprintf("S%d", number), nil
}

type numberedTarget struct {
	target Target
}

// Index is one validated sidecar snapshot. Its methods perform no I/O.
type Index struct {
	byNumber map[Kind]map[uint64]numberedTarget
	byTarget map[Kind]map[Target]string
}

func (i Index) Resolve(kind Kind, value string) (Target, error) {
	parsedKind, number, _, err := Parse(value)
	if err != nil {
		return Target{}, err
	}
	if parsedKind != kind {
		return Target{}, errorf("not_found", "wrong_kind", "%q", value)
	}
	entry, ok := i.byNumber[kind][number]
	if !ok {
		return Target{}, errorf("not_found", "unknown_alias", "%q", value)
	}
	return entry.target, nil
}

func (i Index) Lookup(kind Kind, target Target) (alias string, found bool) {
	alias, found = i.byTarget[kind][target]
	return alias, found
}

type document struct {
	Schema  int                        `json:"schema"`
	Aliases map[Kind]map[string]Target `json:"aliases"`
}

// Load reads one sidecar through an anchored delivery root and creates no
// file, lock, or directory.
func Load(root *fsq.DeliveryRoot) (Index, error) {
	data, err := Read(root)
	if err != nil {
		return Index{}, err
	}
	return Decode(data)
}

// Read returns the sidecar bytes without the alias lock. A writer can replace
// the file while it is opened, so an unreadable result gets one second look.
// The next replacement must first sync a new file under the lock.
func Read(root *fsq.DeliveryRoot) ([]byte, error) {
	data, err := readSidecar(root)
	if ErrorReason(err) == "unreadable" {
		return readSidecar(root)
	}
	return data, err
}

// readSidecar is the single strict read. Writers call it under the alias lock.
func readSidecar(root *fsq.DeliveryRoot) ([]byte, error) {
	file, info, err := root.OpenRegularNoFollow(SidecarPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errorf("unavailable", "not_initialized", "%s", SidecarPath)
	}
	if err != nil {
		return nil, errorf("unavailable", "unreadable", "%v", err)
	}
	defer func() { _ = file.Close() }()
	if info.Size() > MaxSidecarSize {
		return nil, errorf("unavailable", "too_large", "%s", SidecarPath)
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxSidecarSize+1))
	if err != nil {
		return nil, errorf("unavailable", "unreadable", "%v", err)
	}
	if len(data) > MaxSidecarSize {
		return nil, errorf("unavailable", "too_large", "%s", SidecarPath)
	}
	return data, nil
}

// Decode requires only schema and aliases. Unknown schema-1 fields are writer
// extensions and are ignored so a later release can add them safely.
func Decode(data []byte) (Index, error) {
	if !utf8.Valid(data) || format.RejectDuplicateJSONKeysFold(data, "") != nil {
		return Index{}, errorf("unavailable", "unreadable", "invalid sidecar JSON")
	}
	var doc document
	if err := json.Unmarshal(data, &doc); err != nil {
		return Index{}, errorf("unavailable", "unreadable", "%v", err)
	}
	if doc.Schema != schema {
		return Index{}, errorf("unavailable", "unsupported_schema", "%d", doc.Schema)
	}
	if doc.Aliases == nil {
		return Index{}, errorf("unavailable", "invalid_shape", "aliases are required")
	}
	index := Index{byNumber: map[Kind]map[uint64]numberedTarget{}, byTarget: map[Kind]map[Target]string{}}
	targetKinds := map[Target]Kind{}
	for _, kind := range kinds {
		index.byNumber[kind] = map[uint64]numberedTarget{}
		index.byTarget[kind] = map[Target]string{}
		for storedAlias, target := range doc.Aliases[kind] {
			parsedKind, number, alias, err := Parse(storedAlias)
			if err != nil || parsedKind != kind {
				return Index{}, errorf("unavailable", "invalid_alias", "%q", storedAlias)
			}
			if err := validateTarget(target); err != nil {
				return Index{}, err
			}
			if _, exists := index.byNumber[kind][number]; exists {
				return Index{}, errorf("collision", "duplicate_number", "%s", alias)
			}
			if previous, exists := targetKinds[target]; exists {
				return Index{}, errorf("collision", "duplicate_target", "%s and %s", previous, kind)
			}
			targetKinds[target] = kind
			index.byNumber[kind][number] = numberedTarget{target: target}
			index.byTarget[kind][target] = alias
		}
	}
	return index, nil
}

func validateTarget(target Target) error {
	if target.Root != "base" {
		name, ok := strings.CutPrefix(target.Root, "session/")
		if !ok || !validSession(name) {
			return errorf("unavailable", "invalid_target_root", "%q", target.Root)
		}
	}
	if target.ID == "" || strings.Contains(target.ID, "#") || strings.HasSuffix(target.ID, ".md") || fsq.ValidateMessageFilename(target.ID+".md") != nil {
		return errorf("unavailable", "invalid_target_id", "%q", target.ID)
	}
	return nil
}

func validSession(name string) bool {
	return name != "" && !fsq.BaseOwnsDirName(name) && strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789_-") == ""
}
