package adapter

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

// claudePrintQuotaBinding requires evidence for exactly one login across the
// whole transcript. A tail alone cannot rule out an earlier owner. Keep only
// a digest in the private log name, never a provider account or organization.
func claudePrintQuotaBinding(home, transcript, uuid string, now time.Time) (string, time.Time) {
	root, err := filepath.EvalSymlinks(home)
	if err != nil || !filepath.IsAbs(root) {
		return "", time.Time{}
	}
	resolved, err := filepath.EvalSymlinks(transcript)
	slug := filepath.Base(filepath.Dir(transcript))
	if err != nil || resolved != filepath.Join(root, "projects", slug, uuid+".jsonl") {
		return "", time.Time{}
	}
	data, err := fsq.ReadRegularNoFollowBounded(transcript, 8<<20)
	if err != nil {
		return "", time.Time{}
	}
	var account, org string
	var first time.Time
	for line := range bytes.Lines(data) {
		var row struct {
			Type      string          `json:"type"`
			Session   string          `json:"sessionId"`
			Account   string          `json:"accountUuid"`
			Org       string          `json:"organizationUuid"`
			Timestamp json.RawMessage `json:"timestamp"`
		}
		if json.Unmarshal(line, &row) != nil {
			return "", time.Time{}
		}
		// A session-owner marker often has no timestamp. Check its owner
		// immediately, then date it from the next matching transcript row.
		if row.Type == "session-owner" || row.Account != "" || row.Org != "" {
			if row.Type != "user" && row.Type != "session-owner" || row.Session != uuid || row.Account == "" || row.Org == "" {
				return "", time.Time{}
			}
			if account != "" && (account != row.Account || org != row.Org) {
				return "", time.Time{}
			}
			account, org = row.Account, row.Org
		}
		if account != "" && first.IsZero() && row.Session == uuid && len(row.Timestamp) != 0 &&
			(row.Type == "user" || row.Type == "assistant" || row.Type == "session-owner") {
			if json.Unmarshal(row.Timestamp, &first) != nil {
				return "", time.Time{}
			}
		}
	}
	if first.IsZero() || first.After(now) {
		return "", time.Time{}
	}
	key := fmt.Appendf(nil, "%q %q %q %q %q %s", root, resolved, uuid, account, org, first.UTC().Format(time.RFC3339Nano))
	return fmt.Sprintf("%x", sha256.Sum256(key)), first
}

func privateClaudePrintPath(info os.FileInfo) bool {
	owner, known := ownedfile.FileOwnerUID(info)
	user, ok := ownedfile.CurrentUID()
	return known && ok && owner == user && info.Mode().Perm()&0o077 == 0
}

// The child can append after the one-shot injector exits on replay. Read
// only the last MiB. Send complete observations as one batch so the cache
// can keep the newest reading of each window with a single write.
func (c ClaudePrint) recoverClaudeQuota(path, home, transcript, uuid string, since, start, end time.Time) {
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil || !dir.IsDir() || !privateClaudePrintPath(dir) {
		return
	}
	f, info, err := fsq.OpenRegularNoFollowBounded(path, 0)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	if !privateClaudePrintPath(info) {
		return
	}
	// Include the preceding byte so a newline immediately before the tail
	// preserves its first complete record.
	const limit = 1 << 20
	offset := max(0, info.Size()-limit-1)
	tail := make([]byte, info.Size()-offset)
	if _, err := f.ReadAt(tail, offset); err != nil {
		return
	}
	if info.Size() > limit {
		_, tail, _ = bytes.Cut(tail, []byte("\n"))
	}

	type observation struct {
		line []byte
		at   time.Time
	}
	var events []observation
	observed := start
	for line := range bytes.Lines(tail) {
		if line[len(line)-1] != '\n' {
			break
		}
		var row struct {
			Type      string          `json:"type"`
			Session   string          `json:"session_id"`
			Timestamp json.RawMessage `json:"timestamp"`
		}
		if json.Unmarshal(line, &row) != nil {
			continue
		}
		if row.Session != "" && row.Session != uuid {
			return
		}
		if row.Type == "rate_limit_event" && !observed.Before(since) && observed.Before(end) {
			events = append(events, observation{bytes.TrimSpace(line), observed})
		}
		var at time.Time
		if len(row.Timestamp) != 0 && json.Unmarshal(row.Timestamp, &at) == nil && !at.IsZero() {
			observed = at.UTC()
		}
	}
	if len(events) > 0 {
		_ = c.RecordRateLimitEvent(home, transcript, func(yield func(time.Time, []byte) bool) {
			for _, event := range events {
				if !yield(event.at, event.line) {
					return
				}
			}
		})
	}
}
