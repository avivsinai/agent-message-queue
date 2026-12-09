// Package agentidentity reads the observation record an agent leaves in its
// mailbox: <delivery root>/agents/<handle>/identity.json. The record says
// which harness last ran under the handle. It is discovery metadata only and
// never an authorization input.
package agentidentity

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// FileName is the record's name inside an agent mailbox directory.
const FileName = "identity.json"

// Schema is the only record schema this package accepts.
const Schema = 1

// maxRecordBytes bounds a read; a valid record is far smaller.
const maxRecordBytes = 16 << 10

// LaunchFacts are declaration metadata carried by a managed seat. They are
// observations of the launch command, not authority or proven config values.
type LaunchFacts struct {
	Role  string `json:"role,omitempty"`
	Cwd   string `json:"cwd,omitempty"`
	Model string `json:"model,omitempty"`
}

// Validate checks only the record shape. It does not inspect harness config.
func (f *LaunchFacts) Validate() error {
	if f == nil {
		return nil
	}
	if f.Role != "" {
		if err := fsq.ValidateHandle(f.Role); err != nil {
			return fmt.Errorf("launch role: %w", err)
		}
	}
	if f.Cwd != "" && !filepath.IsAbs(f.Cwd) {
		return fmt.Errorf("launch cwd must be absolute")
	}
	if len(f.Model) > 256 || strings.ContainsAny(f.Model, "\r\n\x00") {
		return fmt.Errorf("launch model is invalid")
	}
	return nil
}

// Record is one observation: the last publication wins, so it holds the most
// recently published start or attach, not a history.
type Record struct {
	Schema     int          `json:"schema"`
	Handle     string       `json:"handle"`
	Harness    string       `json:"harness"`
	Wrapper    string       `json:"wrapper,omitempty"`
	UserAlias  string       `json:"user_alias,omitempty"`
	Launch     *LaunchFacts `json:"launch,omitempty"`
	ObservedAt string       `json:"observed_at"`
}

// New builds the record for one start or attach observed at now.
func New(handle, harness, wrapper string, now time.Time) Record {
	return Record{Schema: Schema, Handle: handle, Harness: harness, Wrapper: wrapper, ObservedAt: now.UTC().Format(time.RFC3339Nano)}
}

// Publish replaces the record in the existing mailbox of rec.Handle below
// root; the last publication wins. It never creates the mailbox: a missing
// agents/ or mailbox directory is an error, so a cleaned mailbox stays
// cleaned. The mailbox directory is pinned before the write, so a mailbox
// removed or replaced meanwhile never receives it.
func Publish(root *fsq.DeliveryRoot, rec Record) error {
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	sanitized, err := Parse(data, rec.Handle)
	if err != nil {
		return err
	}
	if sanitized.Launch != nil && *sanitized.Launch == (LaunchFacts{}) {
		sanitized.Launch = nil
	}
	// Publish the parsed record, not the pre-validation bytes. In particular,
	// an invalid model must not leave a file that Read's size bound refuses.
	data, err = json.MarshalIndent(sanitized, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > maxRecordBytes {
		return fmt.Errorf("%s: sanitized record is %d bytes; maximum is %d", FileName, len(data), maxRecordBytes)
	}
	if err := fsq.ValidateHandle(rec.Handle); err != nil {
		return err
	}
	agents, err := root.OpenDirectChild("agents")
	if err != nil {
		return err
	}
	defer func() { _ = agents.Close() }()
	mailbox, err := agents.OpenDirectChild(rec.Handle)
	if err != nil {
		return err
	}
	defer func() { _ = mailbox.Close() }()
	_, err = mailbox.WriteFileAtomic(".", FileName, data, 0o600)
	return err
}

// ReadPinned reads a bounded, no-follow identity record through already-open
// directory capabilities. Callers authenticate the session pin before reading.
func ReadPinned(root *fsq.DeliveryRoot, handle string) (Record, error) {
	if err := fsq.ValidateHandle(handle); err != nil {
		return Record{}, err
	}
	agents, err := root.OpenDirectChild("agents")
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = agents.Close() }()
	mailbox, err := agents.OpenDirectChild(handle)
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = mailbox.Close() }()
	file, info, err := mailbox.OpenRegularNoFollow(FileName)
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = file.Close() }()
	if info.Size() > maxRecordBytes {
		return Record{}, fmt.Errorf("%s: %d bytes exceeds %d", FileName, info.Size(), maxRecordBytes)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxRecordBytes+1))
	if err != nil {
		return Record{}, err
	}
	if len(data) > maxRecordBytes {
		return Record{}, fmt.Errorf("%s exceeds %d bytes", FileName, maxRecordBytes)
	}
	return Parse(data, handle)
}

// Path returns the record path for handle below a delivery root.
func Path(root, handle string) string {
	return filepath.Join(root, "agents", handle, FileName)
}

// afterAmbientReadForTest is a named fault seam for out-of-package root-swap
// regression tests. It is nil in production and is never called by ReadPinned.
var afterAmbientReadForTest func()

// SetAmbientReadFaultForTest schedules fn after an ambient identity read and
// before parsing. It permits a deterministic root swap for filesystem-order
// regression tests. Tests using this process-wide seam must not run in parallel.
func SetAmbientReadFaultForTest(fn func()) (restore func()) {
	previous := afterAmbientReadForTest
	afterAmbientReadForTest = fn
	return func() { afterAmbientReadForTest = previous }
}

// Read reads and validates the record for handle below root. A missing file
// passes the lstat error through, so os.IsNotExist reports "no record"; every
// other error means the record exists but cannot be trusted.
func Read(root, handle string) (Record, error) {
	data, err := fsq.ReadRegularNoFollowBounded(Path(root, handle), maxRecordBytes)
	if err != nil {
		return Record{}, err
	}
	if afterAmbientReadForTest != nil {
		afterAmbientReadForTest()
	}
	return Parse(data, handle)
}

// Parse validates record bytes read for handle by the caller, for callers
// that read through an authenticated root capability.
func Parse(data []byte, handle string) (Record, error) {
	var rec Record
	// Keep the optional display projection separate from the identity wire
	// record. A type error there cannot reject otherwise valid mailbox data.
	type coreRecord Record
	raw := struct {
		*coreRecord
		Launch json.RawMessage `json:"launch"`
	}{coreRecord: (*coreRecord)(&rec)}
	if err := json.Unmarshal(data, &raw); err != nil {
		return Record{}, fmt.Errorf("invalid %s: %w", FileName, err)
	}
	if len(raw.Launch) > 0 {
		if err := json.Unmarshal(raw.Launch, &rec.Launch); err != nil {
			rec.Launch = nil
		}
	}
	if rec.Schema != Schema {
		return Record{}, fmt.Errorf("invalid %s: schema %d, want %d", FileName, rec.Schema, Schema)
	}
	if rec.Handle != handle {
		return Record{}, fmt.Errorf("invalid %s: handle %q does not match mailbox %q", FileName, rec.Handle, handle)
	}
	if err := fsq.ValidateLegacyHandleForInspection(rec.Harness); err != nil {
		return Record{}, fmt.Errorf("invalid %s: harness: %w", FileName, err)
	}
	if rec.Wrapper != "" {
		if err := fsq.ValidateLegacyHandleForInspection(rec.Wrapper); err != nil {
			return Record{}, fmt.Errorf("invalid %s: wrapper: %w", FileName, err)
		}
	}
	if _, err := time.Parse(time.RFC3339Nano, rec.ObservedAt); err != nil {
		return Record{}, fmt.Errorf("invalid %s: observed_at: %w", FileName, err)
	}
	// Launch is display-only data. A bad value loses the facts, never the
	// mailbox's otherwise valid identity or its registration and wake reads.
	if rec.Launch != nil && (len(rec.Launch.Model) > 256 || strings.ContainsAny(rec.Launch.Model, "\r\n\x00")) {
		facts := *rec.Launch
		facts.Model = ""
		rec.Launch = &facts
	}
	if err := rec.Launch.Validate(); err != nil {
		rec.Launch = nil
	}
	return rec, nil
}
