// Package gatelog appends the non-secret outcome of gate decisions. It never
// records tool input, command arguments, targets, reasons, or session paths.
package gatelog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const (
	Filename     = "gate-decisions.jsonl"
	MaxBytes     = 1 << 20
	rotatedName  = Filename + ".1"
	lockName     = Filename + ".lock"
	maxToolBytes = 160
	maxRuleBytes = 1024
)

type record struct {
	Time     string `json:"time"`
	Decision string `json:"decision"`
	RuleID   string `json:"rule_id,omitempty"`
	ToolName string `json:"tool_name"`
}

var failureOnce sync.Once

// Log records one outcome without affecting it. The first logging failure per
// process goes to private stderr; later failures stay quiet.
func Log(home, toolName string, result gate.Result) {
	if err := Append(home, toolName, result); err != nil {
		failureOnce.Do(func() {
			_, _ = fmt.Fprintf(os.Stderr, "gate decision log: %v\n", err)
		})
	}
}

// Append records one outcome. Callers that must not change their decision use
// Log. Append returns failures so tests and non-gate callers can inspect them.
func Append(home, toolName string, result gate.Result) error {
	return appendWithLimit(home, toolName, result, MaxBytes)
}

func appendWithLimit(home, toolName string, result gate.Result, maxBytes int64) error {
	if home == "" || !filepath.IsAbs(home) {
		return errors.New("gate decision log requires an absolute home")
	}
	if maxBytes <= 0 {
		return errors.New("gate decision log size cap must be positive")
	}
	switch result.Decision {
	case gate.Allow, gate.Ask, gate.Deny:
	default:
		return errors.New("gate decision has an unknown value")
	}
	if len(toolName) > maxToolBytes || strings.ContainsFunc(toolName, format.IsControl) {
		return errors.New("gate decision tool name is invalid")
	}
	if len(result.Action) > maxRuleBytes || strings.ContainsFunc(result.Action, format.IsControl) {
		return errors.New("gate decision rule id is invalid")
	}
	data, err := json.Marshal(record{
		Time: time.Now().UTC().Format(time.RFC3339Nano), Decision: result.Decision,
		RuleID: result.Action, ToolName: toolName,
	})
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if int64(len(data)) > maxBytes {
		return errors.New("gate decision record exceeds the size cap")
	}
	dir := amqhome.Under(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("AMQ home is not a plain directory")
	}
	return lock.WithExclusiveFileLock(filepath.Join(dir, lockName), func() error {
		return appendLocked(dir, data, maxBytes)
	})
}

func appendLocked(dir string, data []byte, maxBytes int64) error {
	path := filepath.Join(dir, Filename)
	info, err := os.Lstat(path)
	missing := errors.Is(err, fs.ErrNotExist)
	if err != nil && !missing {
		return err
	}
	if !missing {
		if err := validateLogFile(path, info); err != nil {
			return err
		}
		if info.Size()+int64(len(data)) > maxBytes {
			if err := rotate(dir, path, info.Size()); err != nil {
				return err
			}
			missing = true
		}
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	opened, statErr := file.Stat()
	if statErr != nil {
		_ = file.Close()
		return statErr
	}
	if err := validateLogFile(path, opened); err != nil {
		_ = file.Close()
		return err
	}
	if !missing && opened.Size()+int64(len(data)) > maxBytes {
		_ = file.Close()
		return errors.New("gate decision log changed during append")
	}
	if err := writeWhole(file, data, opened.Size()); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

type truncateWriter interface {
	Write([]byte) (int, error)
	Truncate(int64) error
}

func writeWhole(file truncateWriter, data []byte, previousSize int64) error {
	n, err := file.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err == nil {
		return nil
	}
	if rollbackErr := file.Truncate(previousSize); rollbackErr != nil {
		return errors.Join(err, fmt.Errorf("roll back partial gate decision: %w", rollbackErr))
	}
	return err
}

func rotate(dir, path string, size int64) error {
	data, err := fsq.ReadRegularNoFollowBounded(path, size)
	if err != nil {
		return err
	}
	if _, err := fsq.WriteFileAtomicFollowLinks(dir, rotatedName, data, 0o600); err != nil {
		return err
	}
	// If removal fails, current and rotated both hold the same complete old
	// records. A later append retries the rotation; no record is lost.
	return os.Remove(path)
}

func validateLogFile(path string, info os.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("gate decision log %s is not a regular file", path)
	}
	if info.Mode().Perm() != 0o600 {
		return fmt.Errorf("gate decision log %s mode is %04o, want 0600", path, info.Mode().Perm())
	}
	return nil
}
