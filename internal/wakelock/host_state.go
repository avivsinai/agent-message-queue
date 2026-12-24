package wakelock

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
)

const (
	// RestartFileName is the restart request of a running wake.
	RestartFileName = ".wake.restart"
	// TargetFileName names the terminal or injector that a wake writes to.
	TargetFileName = ".wake.target"
	// DialogFileName holds the open harness dialogs of a seat. It is one record,
	// or a directory with one record for each dialog.
	DialogFileName = ".wake.dialog"
	// DialogSingleEntry is the entry that keeps a single record in the directory.
	DialogSingleEntry = "legacy.json"
	// QuarantineTimestampLayout dates a wake file that was set aside.
	QuarantineTimestampLayout = "20060102T150405.000000000Z"
	// ControlSocketPrefix starts the name of a wake's control socket. Sixteen
	// lowercase hexadecimal digits follow it.
	ControlSocketPrefix = ".w."
)

// Submit records when a harness on this host last submitted its prompt.
type Submit struct {
	Host harnessidentity.HolderIdentity `json:"host"`
	TTY  string                         `json:"tty"`
	At   time.Time                      `json:"at"`
}

// DecodeSubmit decodes a complete submit record and refuses any other shape.
func DecodeSubmit(data []byte) (Submit, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var submit Submit
	if err := decoder.Decode(&submit); err != nil {
		return Submit{}, fmt.Errorf("parse wake submit: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return Submit{}, errors.New("wake submit has trailing data")
	}
	if submit.Host.PID <= 0 || submit.TTY == "" || submit.At.IsZero() {
		return Submit{}, errors.New("wake submit is incomplete")
	}
	return submit, nil
}

// QuarantineName names the copy of source that is set aside at the given time.
func QuarantineName(source string, at time.Time) string {
	return source + ".quarantined." + at.UTC().Format(QuarantineTimestampLayout)
}

// ParseQuarantineName reports when source was set aside under name. It accepts
// only the form that QuarantineName writes.
func ParseQuarantineName(source, name string) (time.Time, bool) {
	stamp, ok := strings.CutPrefix(name, source+".quarantined.")
	if !ok {
		return time.Time{}, false
	}
	at, err := time.Parse(QuarantineTimestampLayout, stamp)
	return at, err == nil && QuarantineName(source, at) == name
}

// IsControlSocketName reports the exact name form of a wake's control socket.
func IsControlSocketName(name string) bool {
	id, ok := strings.CutPrefix(name, ControlSocketPrefix)
	return ok && len(id) == 16 && strings.Trim(id, "0123456789abcdef") == ""
}

// IsDialogEntryName reports the exact name form of the entry that a Claude Code
// dialog writes: 32 lowercase hexadecimal digits and ".json".
func IsDialogEntryName(name string) bool {
	key, ok := strings.CutSuffix(name, ".json")
	return ok && len(key) == 32 && strings.Trim(key, "0123456789abcdef") == ""
}

// ValidDialogRecord reports a complete dialog record. Every writer sets the
// schema and the opening time; the other fields differ by harness and release.
func ValidDialogRecord(data []byte) bool {
	var record struct {
		Schema   int       `json:"schema"`
		OpenedAt time.Time `json:"opened_at"`
	}
	return json.Unmarshal(data, &record) == nil && record.Schema == 1 && !record.OpenedAt.IsZero()
}
