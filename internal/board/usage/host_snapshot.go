package usage

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	// HostUsageSchema is the wire schema of a per-host usage snapshot.
	HostUsageSchema = 1

	hostSessionKeyPrefix = "amq-host-session-v1"

	// DefaultRemoteHostTimeout bounds one remote snapshot command.
	DefaultRemoteHostTimeout = 15 * time.Second
	// MaxRemoteHostTimeout caps configured per-host scrape timeouts.
	MaxRemoteHostTimeout = 60 * time.Second
	// DefaultRemoteHostMaxAge marks remote snapshots stale after this age.
	DefaultRemoteHostMaxAge = 30 * time.Minute

	// RemoteHostPullInterval is the fixed minimum interval between successful
	// remote host pulls so sync does not open an ssh connection on every pass.
	RemoteHostPullInterval = 5 * time.Minute
	// MaxRemoteHostBackoff caps exponential backoff after consecutive failures.
	MaxRemoteHostBackoff = 30 * time.Minute
)

// RemoteHostConfig configures one remote host to pull usage snapshots from
// in the user's ~/.amq/board.json. Only user config may define Command, and
// Command must be a non-empty list of arguments run without a shell.
type RemoteHostConfig struct {
	Name    string
	Command []string
	Timeout time.Duration
	MaxAge  time.Duration
}

// HostUsageBucket is one deduplicated hourly usage bucket for a host.
// SessionKey is a one-way SHA-256 hash of (harness, native session ID) so
// cross-host deduplication works without exposing raw native session IDs.
// Project is a safe basename label, never a raw filesystem path.
type HostUsageBucket struct {
	Time       time.Time `json:"time"`
	Harness    string    `json:"harness"`
	Model      string    `json:"model"`
	Project    string    `json:"project"`
	SessionKey string    `json:"session_key"`
	Subagent   bool      `json:"subagent,omitempty"`
	Counts     Counts    `json:"counts"`
	CostKind   string    `json:"cost_kind,omitempty"`
}

// HostUsageSnapshot is a compact, counts-only rollup of one host's local usage
// history, transported over an already-authenticated channel such as the
// operator's own ssh.
type HostUsageSnapshot struct {
	Schema      int               `json:"schema"`
	HostID      string            `json:"host_id"`
	GeneratedAt time.Time         `json:"generated_at"`
	SourceTime  time.Time         `json:"source_time"`
	Revision    uint64            `json:"revision"`
	Partial     bool              `json:"partial,omitempty"`
	ErrorCodes  []string          `json:"error_codes,omitempty"`
	PricesAsOf  string            `json:"prices_as_of,omitempty"`
	Buckets     []HostUsageBucket `json:"buckets"`
}

// RemoteHostRecord stores the latest scrape result and pull-cadence state for
// one configured remote host inside the board's internal Snapshot.
type RemoteHostRecord struct {
	Name                string             `json:"name"`
	Status              string             `json:"status"` // "ok", "stale", "unreachable"
	FetchedAt           time.Time          `json:"fetched_at,omitzero"`
	NextAttemptAt       time.Time          `json:"next_attempt_at,omitzero"`
	ConsecutiveFailures int                `json:"consecutive_failures,omitempty"`
	MaxAge              time.Duration      `json:"max_age,omitzero"`
	Error               string             `json:"error,omitempty"`
	Snapshot            *HostUsageSnapshot `json:"snapshot,omitempty"`
}

// ShouldPullRemoteHost reports whether a remote host is due for a pull at now.
func ShouldPullRemoteHost(prev *RemoteHostRecord, now time.Time) bool {
	if prev == nil || prev.NextAttemptAt.IsZero() {
		return true
	}
	return !now.UTC().Before(prev.NextAttemptAt.UTC())
}

// RemoteHostNextAttempt computes the next pull time: 5 minutes after a good
// reading, doubling after consecutive failures (10m, 20m, capped at 30m).
func RemoteHostNextAttempt(now time.Time, consecutiveFailures int) time.Time {
	now = now.UTC()
	if consecutiveFailures <= 0 {
		return now.Add(RemoteHostPullInterval)
	}
	shift := min(consecutiveFailures, 3)
	wait := min(RemoteHostPullInterval<<shift, MaxRemoteHostBackoff)
	return now.Add(wait)
}

// HostSessionKey returns a deterministic, opaque 32-char hex identifier for
// (harness, sessionID). It allows cross-host deduplication when a transcript
// is copied between hosts without leaking raw native session IDs.
func HostSessionKey(harness, sessionID string) string {
	h := sha256.New()
	for _, part := range []string{hostSessionKeyPrefix, harness, sessionID} {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(part)))
		_, _ = h.Write(n[:])
		_, _ = h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// SafeHostProjectLabel turns a local directory path into a short, non-path
// project label for cross-host aggregation.
func SafeHostProjectLabel(cwd string) string {
	cleaned := strings.TrimSpace(cwd)
	if cleaned == "" || cleaned == "." {
		return "unknown"
	}
	cleaned = strings.TrimRight(cleaned, "/\\")
	if cleaned == "" {
		return "unknown"
	}
	base := filepath.Base(cleaned)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "unknown"
	}
	return base
}

// ValidRemoteHostName checks that a configured host name is lowercase,
// non-empty, <= 64 chars, and contains only [a-z0-9._-] without leading dash
// or dot, and is not reserved ("local").
func ValidRemoteHostName(name string) bool {
	if name == "" || len(name) > 64 || name == "local" {
		return false
	}
	for i, r := range name {
		isLower := r >= 'a' && r <= 'z'
		isDigit := r >= '0' && r <= '9'
		if i == 0 && !isLower && !isDigit {
			return false
		}
		if !isLower && !isDigit && r != '-' && r != '_' && r != '.' {
			return false
		}
	}
	return true
}

// BuildHostUsageSnapshot constructs a deterministic HostUsageSnapshot from a
// local HistoryViewSnapshot for the requested trailing window (5h, 7d, 30d, all).
func BuildHostUsageSnapshot(view HistoryViewSnapshot, hostID, pricesAsOf string, now time.Time, window string) (HostUsageSnapshot, error) {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return HostUsageSnapshot{}, errors.New("host usage snapshot: missing host_id")
	}
	if err := ValidateHistoryView(view); err != nil {
		return HostUsageSnapshot{}, fmt.Errorf("host usage snapshot: %w", err)
	}
	if now.IsZero() {
		now = view.SourceTime
	}
	now = now.UTC()
	var cutoff *time.Time
	if window != "all" {
		var dur time.Duration
		switch window {
		case "5h":
			dur = 5 * time.Hour
		case "30d":
			dur = 30 * 24 * time.Hour
		case "", "7d":
			dur = 7 * 24 * time.Hour
		default:
			return HostUsageSnapshot{}, fmt.Errorf("host usage snapshot: invalid window %q (want 5h, 7d, 30d, or all)", window)
		}
		t := now.Add(-dur).Truncate(time.Hour)
		cutoff = &t
	}
	currentHour := now.Truncate(time.Hour)
	buckets := make([]HostUsageBucket, 0, len(view.Merge.Buckets))
	for _, b := range view.Merge.Buckets {
		hour := b.Time.UTC().Truncate(time.Hour)
		if cutoff != nil && (hour.Before(*cutoff) || hour.After(currentHour)) {
			continue
		}
		buckets = append(buckets, HostUsageBucket{
			Time:       hour,
			Harness:    b.Harness,
			Model:      b.Model,
			Project:    SafeHostProjectLabel(b.Cwd),
			SessionKey: HostSessionKey(b.Harness, b.Session),
			Subagent:   b.Subagent,
			Counts:     b.Counts,
			CostKind:   b.CostKind,
		})
	}
	slices.SortFunc(buckets, compareHostUsageBuckets)
	codes := slices.Clone(view.ErrorCodes)
	slices.Sort(codes)
	codes = slices.Compact(codes)
	partial := view.Merge.Stats.Pending || view.Merge.Stats.More || view.Merge.Stats.Full || len(codes) > 0
	return HostUsageSnapshot{
		Schema:      HostUsageSchema,
		HostID:      hostID,
		GeneratedAt: now,
		SourceTime:  view.SourceTime.UTC(),
		Revision:    view.Merge.Stats.Revision,
		Partial:     partial,
		ErrorCodes:  codes,
		PricesAsOf:  pricesAsOf,
		Buckets:     buckets,
	}, nil
}

func compareHostUsageBuckets(a, b HostUsageBucket) int {
	if !a.Time.Equal(b.Time) {
		if a.Time.Before(b.Time) {
			return -1
		}
		return 1
	}
	if a.Harness != b.Harness {
		return strings.Compare(a.Harness, b.Harness)
	}
	if a.Model != b.Model {
		return strings.Compare(a.Model, b.Model)
	}
	if a.Project != b.Project {
		return strings.Compare(a.Project, b.Project)
	}
	if a.SessionKey != b.SessionKey {
		return strings.Compare(a.SessionKey, b.SessionKey)
	}
	if a.Subagent != b.Subagent {
		if !a.Subagent {
			return -1
		}
		return 1
	}
	return 0
}

// VerifyHostUsageSnapshot validates snapshot structure, token counts, and cost
// basis invariants.
func VerifyHostUsageSnapshot(snap HostUsageSnapshot) error {
	if snap.Schema != HostUsageSchema {
		return fmt.Errorf("host usage snapshot: unsupported schema %d", snap.Schema)
	}
	if strings.TrimSpace(snap.HostID) == "" {
		return errors.New("host usage snapshot: missing host_id")
	}
	if snap.SourceTime.IsZero() {
		return errors.New("host usage snapshot: missing source_time")
	}
	for i, b := range snap.Buckets {
		c := b.Counts
		if c.In < 0 || c.Out < 0 || c.CacheRead < 0 || c.CacheWrite < 0 ||
			c.CacheWrite1h < 0 || c.CacheWrite1h > c.CacheWrite || c.Unpriced < 0 {
			return fmt.Errorf("host usage snapshot: bucket %d has invalid token count", i)
		}
		if c.Cost != nil && (math.IsNaN(*c.Cost) || math.IsInf(*c.Cost, 0) || *c.Cost < 0) {
			return fmt.Errorf("host usage snapshot: bucket %d has invalid cost", i)
		}
		if b.CostKind != "" && b.CostKind != ListPrice {
			return fmt.Errorf("host usage snapshot: bucket %d has unsupported cost_kind %q", i, b.CostKind)
		}
		if c.CostKind != b.CostKind || (c.Cost != nil && b.CostKind != ListPrice) {
			return fmt.Errorf("host usage snapshot: bucket %d has ambiguous cost basis", i)
		}
	}
	return nil
}

// MergeRemoteHosts retains last-good remote snapshots as "stale" when a
// subsequent scrape fails, refuses to let an older snapshot replace a newer
// one, and drops hosts removed from configuration.
func MergeRemoteHosts(prev, next []RemoteHostRecord) []RemoteHostRecord {
	if len(next) == 0 {
		return nil
	}
	byName := make(map[string]RemoteHostRecord, len(prev))
	for _, r := range prev {
		byName[r.Name] = r
	}
	out := make([]RemoteHostRecord, len(next))
	for i, cur := range next {
		old, hasOld := byName[cur.Name]
		if cur.Snapshot == nil {
			if hasOld && old.Snapshot != nil {
				cur.Snapshot = old.Snapshot
				cur.Status = "stale"
			}
		} else if hasOld && old.Snapshot != nil {
			older := cur.Snapshot.SourceTime.Before(old.Snapshot.SourceTime) ||
				(cur.Snapshot.SourceTime.Equal(old.Snapshot.SourceTime) && cur.Snapshot.Revision < old.Snapshot.Revision)
			if older {
				cur.Snapshot = old.Snapshot
			}
		}
		out[i] = cur
	}
	return out
}
