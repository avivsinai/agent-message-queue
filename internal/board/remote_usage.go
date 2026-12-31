package board

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

const (
	usageSnapshotSchema = 1
	// UsageSnapshotLimit bounds the bytes one computer can send.
	UsageSnapshotLimit = 16 << 20
	// usageSnapshotMaxCount bounds the sum of all counts of one reading, so
	// the totals of any number of computers cannot overflow.
	usageSnapshotMaxCount = 1 << 53
	usageSnapshotMaxAhead = 5 * time.Minute
	remoteUsageInterval   = 5 * time.Minute
	remoteUsageStaleAfter = 30 * time.Minute
)

// ErrUsageSnapshotSize refuses an answer over UsageSnapshotLimit.
var ErrUsageSnapshotSize = fmt.Errorf("the answer is larger than %d MiB; give usage-snapshot a shorter --window", UsageSnapshotLimit>>20)

// UsageSnapshot is the token use of one computer, as `amq-board
// usage-snapshot` prints it for another computer of the same owner.
type UsageSnapshot struct {
	Schema     int       `json:"schema"`
	SourceTime time.Time `json:"source_time"`
	// CoversSince is set when older usage was left out.
	CoversSince *time.Time `json:"covers_since,omitempty"`
	// Partial says that the computer has not read all its session files.
	Partial bool               `json:"partial,omitempty"`
	Rows    []UsageSnapshotRow `json:"rows"`
}

// UsageSnapshotRow sums one hour of one session, model and project.
type UsageSnapshotRow struct {
	Time       time.Time `json:"time"`
	Harness    string    `json:"harness"`
	Model      string    `json:"model,omitempty"`
	Session    string    `json:"session,omitempty"` // hash; equal for equal sessions on every computer
	Subagent   bool      `json:"subagent,omitempty"`
	Project    string    `json:"project"`
	Input      int64     `json:"input,omitempty"`
	Output     int64     `json:"output,omitempty"`
	CacheRead  int64     `json:"cache_read,omitempty"`
	CacheWrite int64     `json:"cache_write,omitempty"`
	Unpriced   int64     `json:"unpriced,omitempty"`
	CostUSD    *float64  `json:"cost_usd,omitempty"` // list price
}

// RemoteUsage is what this computer holds of one configured computer. Snapshot
// is its last good reading; Error says why the last attempt gave none.
type RemoteUsage struct {
	Name          string         `json:"name"`
	Error         string         `json:"error,omitempty"`
	NextAttemptAt time.Time      `json:"next_attempt_at"`
	Snapshot      *UsageSnapshot `json:"snapshot,omitempty"`
}

// Due says whether to run the command of this computer now. Only an unattended
// caller waits after a failure.
func (r RemoteUsage) Due(now time.Time, unattended bool) bool {
	return !now.Before(r.NextAttemptAt) || r.NextAttemptAt.Sub(now) > remoteUsageInterval || r.Error != "" && !unattended
}

// Record returns r after an attempt at now. A failed attempt keeps the last
// good reading.
func (r RemoteUsage) Record(snapshot *UsageSnapshot, err error, now time.Time) RemoteUsage {
	r.Error, r.NextAttemptAt = "", now.Add(remoteUsageInterval)
	if err != nil {
		r.Error = err.Error()
	} else {
		r.Snapshot = snapshot
	}
	return r
}

// usageSessionHash hides a session id. It has no key, because two computers
// must give the same session the same hash.
func usageSessionHash(harness, session string) string {
	if session == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("amq-usage-session\x00" + harness + "\x00" + session))
	return hex.EncodeToString(sum[:8])
}

var (
	// homeFolder matches the home folder of any user, whose name is a user name.
	homeFolder  = regexp.MustCompile(`(?i)^(/?[^/]+){0,2}/(users|home)/[^/]+$|^(/var)?/root$`)
	addressLike = regexp.MustCompile(`[^\s@]@[^\s@]`)
)

// lastPart is what one computer tells another of a path: its last part.
func lastPart(label string) string {
	label = path.Base(clean(strings.ReplaceAll(label, "\\", "/")))
	if label == "." || label == ".." || label == "/" {
		return ""
	}
	return label
}

// sharedProject is the project label that leaves a computer or enters one.
func sharedProject(label string) string {
	if label = lastPart(label); label == "" || addressLike.MatchString(label) {
		return "Other projects"
	}
	return label
}

// NewUsageSnapshot sums the saved history of this computer for window. It holds
// project labels and session hashes, never a path or a session id.
func NewUsageSnapshot(view usage.HistoryViewSnapshot, window string) (UsageSnapshot, error) {
	labelKey, err := loadBoardLabelKey()
	if err != nil {
		return UsageSnapshot{}, err
	}
	stats := view.Merge.Stats
	out := UsageSnapshot{Schema: usageSnapshotSchema, SourceTime: view.SourceTime.UTC(), Rows: []UsageSnapshotRow{},
		Partial: stats.More || stats.Pending || stats.Full}
	start := machineHistoryStart(window, view.SourceTime)
	if start != nil {
		// The reader can hold a history that is a little older than this one.
		start = machineHistoryTime(start.Add(-time.Hour))
	}
	projects, sessions := map[string]string{}, map[[2]string]string{}
	index := map[UsageSnapshotRow]int{}
	for _, bucket := range view.Merge.Buckets {
		hour := bucket.Time.UTC().Truncate(time.Hour)
		if start != nil && hour.Before(*start) {
			out.CoversSince = start
			continue
		}
		project, ok := projects[bucket.Cwd]
		if !ok {
			project = "Home"
			if !homeFolder.MatchString(path.Clean(strings.ReplaceAll(bucket.Cwd, "\\", "/"))) {
				project = sharedProject(historyProjectBase(bucket.Cwd, labelKey))
			}
			projects[bucket.Cwd] = project
		}
		id := [2]string{bucket.Harness, bucket.Session}
		session, ok := sessions[id]
		if !ok {
			session = usageSessionHash(bucket.Harness, bucket.Session)
			sessions[id] = session
		}
		key := UsageSnapshotRow{Time: hour, Harness: bucket.Harness, Model: lastPart(bucket.Model), Session: session, Subagent: bucket.Subagent, Project: project}
		i, ok := index[key]
		if !ok {
			i = len(out.Rows)
			index[key] = i
			out.Rows = append(out.Rows, key)
		}
		row, counts := &out.Rows[i], bucket.Counts
		row.Input += counts.In
		row.Output += counts.Out
		row.CacheRead += counts.CacheRead
		row.CacheWrite += counts.CacheWrite
		row.Unpriced += counts.Unpriced
		if counts.Cost != nil {
			cost := *counts.Cost
			if row.CostUSD != nil {
				cost += *row.CostUSD
			}
			row.CostUSD = &cost
		}
	}
	return out, nil
}

// DecodeUsageSnapshot accepts the answer of another computer. Its error is a
// fixed text, so nothing that the other program wrote reaches a page.
func DecodeUsageSnapshot(data []byte, now time.Time) (*UsageSnapshot, error) {
	var out UsageSnapshot
	if err := json.Unmarshal(data, &out); err != nil || out.Schema == 0 || out.SourceTime.IsZero() {
		return nil, errors.New("the answer is not a usage snapshot")
	}
	if out.Schema != usageSnapshotSchema {
		return nil, fmt.Errorf("the answer has format %d and this computer reads format %d; use the same AMQ release on both", out.Schema, usageSnapshotSchema)
	}
	if ahead := out.SourceTime.Sub(now); ahead > usageSnapshotMaxAhead {
		return nil, fmt.Errorf("its clock is %s ahead of this computer", ahead.Round(time.Minute))
	}
	var sum int64
	var cost float64
	for i := range out.Rows {
		row := &out.Rows[i]
		if row.Time.Sub(now) > usageSnapshotMaxAhead {
			return nil, errors.New("the answer has usage of a future hour")
		}
		for _, n := range []int64{row.Input, row.Output, row.CacheRead, row.CacheWrite, row.Unpriced} {
			if n < 0 || n > usageSnapshotMaxCount-sum {
				return nil, errors.New("the answer has counts that cannot be added")
			}
			sum += n
		}
		if row.CostUSD != nil {
			cost += *row.CostUSD
			if *row.CostUSD < 0 || cost > usageSnapshotMaxCount {
				return nil, errors.New("the answer has costs that cannot be added")
			}
		}
		tokens := row.Input + row.Output + row.CacheRead + row.CacheWrite
		if row.Unpriced > tokens || tokens > 0 && row.Unpriced == 0 && row.CostUSD == nil {
			return nil, errors.New("the answer has costs that do not match its tokens")
		}
		row.Harness, row.Model, row.Project = clean(row.Harness), lastPart(row.Model), sharedProject(row.Project)
	}
	return &out, nil
}

// buckets gives the rows the form of the local history. The project names the
// computer, because equal names on two computers can be different work.
func (r RemoteUsage) buckets(localSessions map[string]string) []usage.HistoryBucket {
	if r.Snapshot == nil {
		return nil
	}
	out := make([]usage.HistoryBucket, 0, len(r.Snapshot.Rows))
	for _, row := range r.Snapshot.Rows {
		bucket := usage.HistoryBucket{Time: row.Time, Harness: row.Harness, Model: row.Model, Session: row.Session, Subagent: row.Subagent,
			Cwd: row.Project + " (" + r.Name + ")",
			Counts: usage.Counts{In: row.Input, Out: row.Output, CacheRead: row.CacheRead, CacheWrite: row.CacheWrite,
				Unpriced: row.Unpriced, Cost: row.CostUSD}}
		if row.CostUSD != nil {
			bucket.CostKind, bucket.Counts.CostKind = usage.ListPrice, usage.ListPrice
		}
		if row.Session == "" {
			// Rows without a session are never two copies of one session.
			bucket.Session = "(" + r.Name + ")"
		} else if id, ok := localSessions[row.Session]; ok {
			bucket.Session = id
		}
		out = append(out, bucket)
	}
	return out
}

// mergeUsage joins the rows of several computers. A session that was copied is
// counted once: for each hour, model and session the computer with the larger
// count wins and all its rows stay; the first computer wins a tie. The result
// has the winning rows of each computer. The second result marks computers
// that share a bucket: unequal cumulative counts cannot prove that one copy
// contains the other, so the merged total is only a lower bound.
func mergeUsage(computers [][]usage.HistoryBucket) ([][]usage.HistoryBucket, []bool) {
	type key struct {
		hour                    time.Time
		harness, model, session string
		subagent                bool
	}
	type best struct {
		computer int
		tokens   int64
	}
	keyOf := func(b usage.HistoryBucket) key {
		// The other computers send the last part of a model name.
		return key{b.Time.UTC().Truncate(time.Hour), b.Harness, lastPart(b.Model), b.Session, b.Subagent}
	}
	winners := map[key]best{}
	seen := map[key]int{}
	overlap := make([]bool, len(computers))
	for i, rows := range computers {
		sums := make(map[key]int64, len(rows))
		for _, b := range rows {
			sums[keyOf(b)] += b.Counts.In + b.Counts.Out + b.Counts.CacheRead + b.Counts.CacheWrite
		}
		for k, tokens := range sums {
			if first, ok := seen[k]; ok {
				overlap[first] = true
				overlap[i] = true
			} else {
				seen[k] = i
			}
			if held, ok := winners[k]; !ok || tokens > held.tokens {
				winners[k] = best{computer: i, tokens: tokens}
			}
		}
	}
	out := make([][]usage.HistoryBucket, len(computers))
	for i, rows := range computers {
		for _, b := range rows {
			if winners[keyOf(b)].computer == i {
				out[i] = append(out[i], b)
			}
		}
	}
	return out, overlap
}

// MachineHistoryHost is one computer of the total. Usage is the part of the
// total that this computer gives, so the rows add up to the total.
type MachineHistoryHost struct {
	Host       string             `json:"host"`
	Status     string             `json:"status"` // "ok", "stale" or "unreachable"; the state of a missing history for this computer
	AgeSeconds *int64             `json:"age_seconds"`
	Error      string             `json:"error,omitempty"`
	Usage      MachineHistoryPart `json:"usage"`
}

const (
	thisComputer = "This computer"
	// remoteLoginNote is true for the plan windows of every login.
	remoteLoginNote = "A login that several computers use counts only this computer's part in the login lines."
)

// joinedMachineHistory projects the saved history of this computer together
// with the last readings of the other ones.
func joinedMachineHistory(m Model, window string) MachineHistory {
	local := usage.HistoryViewSnapshot{}
	if m.MachineHistoryData != nil {
		local = *m.MachineHistoryData
	}
	project := func(merge usage.HistoryMerge, now time.Time) MachineHistory {
		return projectMachineHistory(merge, local.Pass, now, window, UsageMapping(m.Conversations), readTeam(m.Roster, m.Stations, nil), m.Dir, m.labelKey)
	}
	if len(m.RemoteUsage) == 0 {
		return project(local.Merge, local.SourceTime)
	}
	sessions := map[string]string{}
	for _, b := range local.Merge.Buckets {
		sessions[usageSessionHash(b.Harness, b.Session)] = b.Session
	}
	own := RemoteUsage{Name: thisComputer}
	if m.MachineHistoryData != nil {
		stats := local.Merge.Stats
		own.Snapshot = &UsageSnapshot{SourceTime: local.SourceTime, Partial: stats.More || stats.Pending || stats.Full}
	}
	readings := append([]RemoteUsage{own}, m.RemoteUsage...)
	now := local.SourceTime
	computers := [][]usage.HistoryBucket{local.Merge.Buckets}
	for _, r := range m.RemoteUsage {
		computers = append(computers, r.buckets(sessions))
		if r.Snapshot != nil && r.Snapshot.SourceTime.After(now) {
			now = r.Snapshot.SourceTime
		}
	}
	winners, overlap := mergeUsage(computers)
	merge := local.Merge
	merge.Buckets = slices.Concat(winners...)
	out := project(merge, now)
	out.SourceTime = machineHistoryTime(local.SourceTime)
	start, latest := machineHistoryStart(window, now), m.GeneratedAt
	if now.After(latest) {
		latest = now
	}
	for i, r := range readings {
		var sum machineAggregate
		for _, b := range winners[i] {
			if inMachineHistoryWindow(b.Time, start, now) {
				sum.add(b)
			}
		}
		row := MachineHistoryHost{Host: r.Name, Status: string(StatusOK), Error: r.Error, Usage: machinePart(sum, r.Snapshot != nil)}
		warn := func(text string) { out.HostWarnings = append(out.HostWarnings, r.Name+": "+text) }
		if overlap[i] {
			warn("a session bucket also has usage on another computer; only the larger copy is counted, which can leave out work done on both.")
		}
		if r.Snapshot == nil {
			row.Status = "unreachable"
			warn("no usage is stored yet.")
			out.Hosts = append(out.Hosts, row)
			continue
		}
		age := latest.Sub(r.Snapshot.SourceTime)
		seconds := int64(age / time.Second)
		row.AgeSeconds = &seconds
		if r.Error != "" || age > remoteUsageStaleAfter {
			row.Status = "stale"
			warn("the reading is " + machineAge(seconds) + " old.")
		}
		if since := r.Snapshot.CoversSince; since != nil && (start == nil || start.Before(*since)) {
			warn("the reading covers only the time since " + pageTime(*since) + ".")
		}
		if r.Snapshot.Partial {
			warn("not all session files are read yet.")
		}
		out.Hosts = append(out.Hosts, row)
	}
	return out
}
