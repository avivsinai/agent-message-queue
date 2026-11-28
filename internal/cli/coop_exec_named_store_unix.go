//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const (
	coopNamedStoreClockSlack     = 2 * time.Second
	coopNamedTUIReadbackInterval = 500 * time.Millisecond
	cursorCreatedChatWaitTimeout = 30 * time.Second
)

var (
	coopNamedTUIReadbackTimeout = 5 * time.Second
	coopNamedReadbackSleep      = time.Sleep
	// Injectable so no test waits in real time.
	cursorCreatedChatWaitPolls = 60
)

type coopNamedStoreCandidate struct {
	storePath string
	name      string
	modTime   time.Time
}

type coopNamedStoreReader interface {
	locate(cwd string, execStart time.Time) (coopNamedStoreCandidate, error)
	readName(candidate coopNamedStoreCandidate) (string, error)
}

func coopNamedStoreReaderFor(binary string) (coopNamedStoreReader, bool) {
	switch launch.ProviderForExecutable(binary) {
	case launch.CursorProvider:
		return cursorNamedStoreReader{}, true
	default:
		return nil, false
	}
}

func selectCoopNamedStoreCandidate(candidates []coopNamedStoreCandidate, description string) (coopNamedStoreCandidate, error) {
	switch len(candidates) {
	case 0:
		return coopNamedStoreCandidate{}, fmt.Errorf("no new %s store candidate", description)
	case 1:
		return candidates[0], nil
	default:
		return coopNamedStoreCandidate{}, fmt.Errorf("%d new %s store candidates are ambiguous", len(candidates), description)
	}
}

type cursorChatMeta struct {
	Title       string          `json:"title"`
	CWD         string          `json:"cwd"`
	CreatedAt   json.RawMessage `json:"createdAt"`
	CreatedAtMs json.RawMessage `json:"createdAtMs"`
}

type cursorNamedStoreReader struct{}

// cursorNamedStoreRoot looks in the Cursor CLI's configured directory,
// rather than falling back to a second store that may hold another chat.
func cursorNamedStoreRoot() (string, error) {
	if dir := os.Getenv("CURSOR_CONFIG_DIR"); strings.TrimSpace(dir) != "" {
		return filepath.Join(dir, "chats"), nil
	}
	if dir := os.Getenv("XDG_CONFIG_HOME"); runtime.GOOS == "linux" && strings.TrimSpace(dir) != "" {
		return filepath.Join(dir, "cursor", "chats"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve Cursor home: %w", err)
	}
	return filepath.Join(home, ".cursor", "chats"), nil
}

func (cursorNamedStoreReader) locate(cwd string, execStart time.Time) (coopNamedStoreCandidate, error) {
	root, err := cursorNamedStoreRoot()
	if err != nil {
		return coopNamedStoreCandidate{}, err
	}
	windowStart := execStart.Add(-coopNamedStoreClockSlack)
	var candidates []coopNamedStoreCandidate
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || entry.Name() != "meta.json" || entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return infoErr
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		// A chat whose metadata cannot be read or parsed cannot be matched to
		// this cwd; skip it. The next poll sees it again once it is whole.
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil
		}
		var meta cursorChatMeta
		if err := json.Unmarshal(data, &meta); err != nil {
			return nil
		}
		if meta.CWD != cwd {
			return nil
		}
		createdAt, hasCreationTime, creationErr := cursorChatCreationTime(path, meta)
		if creationErr != nil {
			return fmt.Errorf("read Cursor chat creation time %q: %w", path, creationErr)
		}
		if !hasCreationTime || createdAt.Before(windowStart) {
			return nil
		}
		candidates = append(candidates, coopNamedStoreCandidate{
			storePath: path,
			name:      meta.Title,
			modTime:   info.ModTime(),
		})
		return nil
	})
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return coopNamedStoreCandidate{}, errors.New("cursor chat store is absent")
		}
		return coopNamedStoreCandidate{}, fmt.Errorf("scan Cursor chat store: %w", err)
	}
	return selectCoopNamedStoreCandidate(candidates, "Cursor chat")
}

func (cursorNamedStoreReader) readName(candidate coopNamedStoreCandidate) (string, error) {
	data, err := os.ReadFile(candidate.storePath)
	if err != nil {
		return "", err
	}
	var meta cursorChatMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return "", fmt.Errorf("decode Cursor metadata %q: %w", candidate.storePath, err)
	}
	return meta.Title, nil
}

// cursorCreatedChatLookup is what one poll of the store found for the id.
type cursorCreatedChatLookup struct {
	metaPath string
	// ambiguous is true when two chat directories carry the id: the wait
	// cannot pick one and nothing is typed.
	ambiguous bool
}

// cursorWaitForCreatedChat waits for exactly <store>/*/<id>/meta.json — the
// record the CLI itself writes when it opens the chat coop exec created —
// polling every coopNamedTUIReadbackInterval for at most 30 s. One glob on
// the id: no walk of other chats, and the record's cwd is not compared, the
// id is the binding.
func cursorWaitForCreatedChat(id string) (coopNamedStoreCandidate, cursorCreatedChatLookup, bool) {
	root, err := cursorNamedStoreRoot()
	if err != nil {
		return coopNamedStoreCandidate{}, cursorCreatedChatLookup{}, false
	}
	for poll := 0; poll < cursorCreatedChatWaitPolls; poll++ {
		lookup := cursorCreatedChatLookupPath(root, id)
		if lookup.ambiguous {
			return coopNamedStoreCandidate{}, lookup, false
		}
		if lookup.metaPath != "" {
			return coopNamedStoreCandidate{storePath: lookup.metaPath}, lookup, true
		}
		coopNamedReadbackSleep(coopNamedTUIReadbackInterval)
	}
	return coopNamedStoreCandidate{}, cursorCreatedChatLookup{}, false
}

// cursorCreatedChatLookupPath globs the id once. One match is the record;
// two or more are two Cursor chat records carrying the same id; none is a
// miss.
func cursorCreatedChatLookupPath(root, id string) cursorCreatedChatLookup {
	matches, err := filepath.Glob(filepath.Join(root, "*", id, "meta.json"))
	if err != nil {
		return cursorCreatedChatLookup{}
	}
	switch len(matches) {
	case 1:
		return cursorCreatedChatLookup{metaPath: matches[0]}
	default:
		if len(matches) > 1 {
			return cursorCreatedChatLookup{ambiguous: true}
		}
		return cursorCreatedChatLookup{}
	}
}

func cursorChatCreationTime(metaPath string, meta cursorChatMeta) (time.Time, bool, error) {
	for _, value := range []struct {
		field string
		raw   json.RawMessage
	}{
		{field: "createdAtMs", raw: meta.CreatedAtMs},
		{field: "createdAt", raw: meta.CreatedAt},
	} {
		if raw := bytes.TrimSpace(value.raw); len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
			continue
		}
		createdAt, err := parseCursorCreationValue(value.raw, value.field)
		if err != nil {
			return time.Time{}, false, err
		}
		return createdAt, true, nil
	}
	return cursorChatDirectoryBirthTime(metaPath)
}

func parseCursorCreationValue(raw json.RawMessage, field string) (time.Time, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) != 0 && raw[0] == '"' {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return time.Time{}, fmt.Errorf("decode %s: %w", field, err)
		}
		if createdAt, err := time.Parse(time.RFC3339Nano, value); err == nil {
			return createdAt, nil
		}
		millis, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("parse %s %q: %w", field, value, err)
		}
		return time.UnixMilli(millis), nil
	}
	var millis int64
	if err := json.Unmarshal(raw, &millis); err != nil {
		return time.Time{}, fmt.Errorf("decode %s: %w", field, err)
	}
	return time.UnixMilli(millis), nil
}
