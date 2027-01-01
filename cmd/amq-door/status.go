package main

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

const (
	statusSchemaVersion = 1
	statusFileName      = "status.json"
	upLockName          = ".up"
	maxStatusFileBytes  = 64 << 10
	maxLockFileBytes    = 256
	maxStatusAge        = 3*pollInterval + 5*time.Second
	maxFutureSkew       = 5 * time.Second
	maxObservedTuples   = 16
	upLockRetryWindow   = time.Second
	upLockRetryInterval = 10 * time.Millisecond
)

const (
	tlsModeDirect = "direct"
	tlsModeProxy  = "proxy"

	tlsUnknown = "unknown"

	pqcStatusVerified = "pqc"
	pqcStatusNonPQC   = "non_pqc"
	pqcStatusUnknown  = "unknown"

	stateHealthy    = "healthy"
	stateUnhealthy  = "unhealthy"
	stateNotRunning = "not_running"
	stateUnknown    = "unknown"
)

// tlsObservation summarizes observed connections for one negotiated (version, curve)
// tuple within the current process generation.
type tlsObservation struct {
	TLSVersion     string    `json:"tls_version"`
	Curve          string    `json:"curve"`
	PQC            bool      `json:"pqc"`
	Active         int       `json:"active"`
	Total          uint64    `json:"total"`
	LastObservedAt time.Time `json:"last_observed_at"`
}

// resourceUsage reports one bounded concurrency or rate resource.
// Headroom is derived only when both used and limit are known.
type resourceUsage struct {
	Used     *int64 `json:"used"`
	Limit    *int64 `json:"limit"`
	Unit     string `json:"unit"`
	Headroom *int64 `json:"headroom"`
}

func newResourceUsage(used, limit int64, unit string) resourceUsage {
	headroom := max(int64(0), limit-used)
	return resourceUsage{
		Used:     &used,
		Limit:    &limit,
		Unit:     unit,
		Headroom: &headroom,
	}
}

// doorResources reports Door concurrency and rate limits with fixed cardinality.
// Counters reset across process generations.
type doorResources struct {
	InFlightRequests        resourceUsage `json:"in_flight_requests"`
	MailboxInFlightRequests resourceUsage `json:"mailbox_in_flight_requests"`
	AMQProcesses            resourceUsage `json:"amq_processes"`
	MailboxRate             resourceUsage `json:"mailbox_rate"`
	RefusedBearersRate      resourceUsage `json:"refused_bearers_rate"`
	OAuthRate               resourceUsage `json:"oauth_rate"`
}

// doorStateSnapshot is the private runtime state file written atomically by
// a running amq-door process. It carries no tokens, webhook URLs, message text,
// queue roots, or mailbox names.
type doorStateSnapshot struct {
	SchemaVersion    int              `json:"schema_version"`
	Generation       string           `json:"generation"`
	ConfigGeneration uint64           `json:"config_generation"`
	PID              int              `json:"pid"`
	StartedAt        time.Time        `json:"started_at"`
	ObservedAt       time.Time        `json:"observed_at"`
	TLSMode          string           `json:"tls_mode"`
	Connections      []tlsObservation `json:"connections"`
	Resources        *doorResources   `json:"resources"`
}

// statusReport is the evaluated output of amq-door status --json.
type statusReport struct {
	SchemaVersion    int              `json:"schema_version"`
	State            string           `json:"state"`
	Healthy          bool             `json:"healthy"`
	Running          bool             `json:"running"`
	Reason           string           `json:"reason,omitempty"`
	RequirePQC       bool             `json:"require_pqc"`
	PQCStatus        string           `json:"pqc_status"`
	Generation       string           `json:"generation,omitempty"`
	ConfigGeneration uint64           `json:"config_generation,omitempty"`
	PID              int              `json:"pid,omitempty"`
	StartedAt        *time.Time       `json:"started_at,omitempty"`
	ObservedAt       *time.Time       `json:"observed_at,omitempty"`
	TLSMode          string           `json:"tls_mode,omitempty"`
	Connections      []tlsObservation `json:"connections"`
	Resources        *doorResources   `json:"resources,omitempty"`
}

type tlsKey struct {
	version string
	curve   string
}

type tlsStats struct {
	pqc            bool
	active         int
	total          uint64
	lastObservedAt time.Time
}

// doorMetrics tracks bounded runtime observations and limiters for one
// amq-door process generation.
type doorMetrics struct {
	generation string
	startedAt  time.Time
	tlsMode    string
	configGen  atomic.Uint64

	requests       limiter
	authorizeLimit limiter
	tokenLimit     limiter
	registerLimit  limiter
	inFlight       gate
	total          gate

	mu     sync.Mutex
	conns  map[net.Conn]tlsKey
	tuples map[tlsKey]*tlsStats
}

func (m *doorMetrics) init(generation string, startedAt time.Time, endsTLS bool) {
	mode := tlsModeProxy
	if endsTLS {
		mode = tlsModeDirect
	}
	m.generation = generation
	m.startedAt = startedAt.UTC()
	m.tlsMode = mode
	m.configGen.Store(1)
}

func newGeneration() string {
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

func tlsVersionName(v uint16) string {
	if v == 0 {
		return tlsUnknown
	}
	return tls.VersionName(v)
}

func curveName(id tls.CurveID) string {
	if id == 0 {
		return tlsUnknown
	}
	return id.String()
}

func isPQCCurveName(curve string) bool {
	switch curve {
	case "X25519MLKEM768", "SecP256r1MLKEM768", "SecP384r1MLKEM1024":
		return true
	default:
		return false
	}
}

func isPQCObservation(version, curve string) bool {
	return version == "TLS 1.3" && isPQCCurveName(curve)
}

// connState observes real negotiated TLS state for connections accepted by
// http.Server. In proxy mode (plain loopback TCP), TLS is recorded as unknown.
func (m *doorMetrics) connState(c net.Conn, st http.ConnState) {
	switch st {
	case http.StateActive, http.StateIdle:
		key := tlsKey{version: tlsUnknown, curve: tlsUnknown}
		if m.tlsMode == tlsModeDirect {
			tc, ok := c.(*tls.Conn)
			if !ok {
				return
			}
			cs := tc.ConnectionState()
			if !cs.HandshakeComplete {
				return
			}
			key = tlsKey{version: tlsVersionName(cs.Version), curve: curveName(cs.CurveID)}
		}
		m.observeConn(c, key, time.Now().UTC())
	case http.StateClosed, http.StateHijacked:
		m.closeConn(c)
	}
}

func (m *doorMetrics) observeConn(c net.Conn, key tlsKey, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conns == nil {
		m.conns = map[net.Conn]tlsKey{}
	}
	if m.tuples == nil {
		m.tuples = map[tlsKey]*tlsStats{}
	}
	if _, seen := m.conns[c]; seen {
		if stats := m.tuples[key]; stats != nil {
			stats.lastObservedAt = now
		}
		return
	}
	stats, exists := m.tuples[key]
	if !exists {
		if len(m.tuples) >= maxObservedTuples {
			key = tlsKey{version: tlsUnknown, curve: tlsUnknown}
			stats, exists = m.tuples[key]
		}
		if !exists {
			stats = &tlsStats{pqc: isPQCObservation(key.version, key.curve)}
			m.tuples[key] = stats
		}
	}
	m.conns[c] = key
	stats.active++
	stats.total++
	stats.lastObservedAt = now
}

func (m *doorMetrics) closeConn(c net.Conn) {
	m.mu.Lock()
	key, seen := m.conns[c]
	if seen {
		delete(m.conns, c)
		if stats := m.tuples[key]; stats != nil && stats.active > 0 {
			stats.active--
		}
	}
	m.mu.Unlock()
}

func (m *doorMetrics) snapshot(now time.Time, cfg *config, amqUsed int, refusedUsed int) doorStateSnapshot {
	now = now.UTC()
	m.mu.Lock()
	observations := make([]tlsObservation, 0, len(m.tuples))
	for k, st := range m.tuples {
		observations = append(observations, tlsObservation{
			TLSVersion:     k.version,
			Curve:          k.curve,
			PQC:            st.pqc,
			Active:         st.active,
			Total:          st.total,
			LastObservedAt: st.lastObservedAt,
		})
	}
	m.mu.Unlock()
	slices.SortFunc(observations, func(a, b tlsObservation) int {
		if c := strings.Compare(a.TLSVersion, b.TLSVersion); c != 0 {
			return c
		}
		return strings.Compare(a.Curve, b.Curve)
	})

	reqPerMin := defaultPerMinute
	if cfg != nil && cfg.RequestsPerMinute > 0 {
		reqPerMin = cfg.RequestsPerMinute
	}
	oauthUsed := max(
		m.authorizeLimit.maxCount(now),
		m.tokenLimit.maxCount(now),
		m.registerLimit.maxCount(now),
	)
	return doorStateSnapshot{
		SchemaVersion:    statusSchemaVersion,
		Generation:       m.generation,
		ConfigGeneration: m.configGen.Load(),
		PID:              os.Getpid(),
		StartedAt:        m.startedAt,
		ObservedAt:       now,
		TLSMode:          m.tlsMode,
		Connections:      observations,
		Resources: &doorResources{
			InFlightRequests:        newResourceUsage(int64(m.total.count("")), maxRequests, "requests"),
			MailboxInFlightRequests: newResourceUsage(int64(m.inFlight.maxCount()), maxMailboxRequests, "requests"),
			AMQProcesses:            newResourceUsage(int64(amqUsed), maxProcesses, "processes"),
			MailboxRate:             newResourceUsage(int64(m.requests.maxCount(now)), int64(reqPerMin), "requests/min"),
			RefusedBearersRate:      newResourceUsage(int64(refusedUsed), maxRefusedPerMinute, "requests/min"),
			OAuthRate:               newResourceUsage(int64(oauthUsed), maxLoginsPerMinute, "requests/min"),
		},
	}
}

func (d *door) writeStatus(now time.Time) error {
	amqUsed := 0
	if d.amq != nil {
		amqUsed = d.amq.inFlightCount()
	}
	snap := d.metrics.snapshot(now, d.config.Load(), amqUsed, d.bearers.currentRefused(now))
	return writePrivate(d.state.dir, statusFileName, snap)
}

// acquireUpLock takes the exclusive .up lock and records the running process
// generation inside the lock file. It retries briefly so a transient shared
// probe from amq-door status does not refuse startup or self-upgrade.
func acquireUpLock(lockPath, generation string) (release func(), ok bool, err error) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("open lock file: %w", err)
	}
	deadline := time.Now().Add(upLockRetryWindow)
	for {
		ok, err = lock.TryLock(f)
		if err != nil {
			_ = f.Close()
			return nil, false, fmt.Errorf("acquire lock: %w", err)
		}
		if ok {
			break
		}
		if !time.Now().Before(deadline) {
			_ = f.Close()
			return nil, false, nil
		}
		time.Sleep(upLockRetryInterval)
	}
	if err := f.Truncate(0); err != nil {
		_ = lock.Unlock(f)
		_ = f.Close()
		return nil, false, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = lock.Unlock(f)
		_ = f.Close()
		return nil, false, err
	}
	if _, err := io.WriteString(f, generation+"\n"); err != nil {
		_ = lock.Unlock(f)
		_ = f.Close()
		return nil, false, err
	}
	if err := f.Sync(); err != nil {
		_ = lock.Unlock(f)
		_ = f.Close()
		return nil, false, err
	}
	return func() {
		_ = lock.Unlock(f)
		_ = f.Close()
	}, true, nil
}

// readUpLock probes the .up lock without creating any files. When an active
// amq-door up process holds the exclusive lock, running is true and generation
// is the live process generation recorded in the lock file.
func readUpLock(lockPath string) (running bool, generation string, err error) {
	info, err := os.Lstat(lockPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	if err := ownedfile.ValidatePathOwnership("file", lockPath, info); err != nil {
		return false, "", err
	}
	if !info.Mode().IsRegular() {
		return false, "", errors.New("lock file is not a regular file")
	}
	f, err := os.Open(lockPath)
	if err != nil {
		return false, "", err
	}
	defer func() { _ = f.Close() }()
	held, err := lock.TryLockShared(f)
	if err != nil {
		return false, "", err
	}
	if held {
		_ = lock.Unlock(f)
		return false, "", nil
	}
	data, err := fsq.ReadRegularNoFollowBounded(lockPath, maxLockFileBytes)
	if err != nil {
		return true, "", err
	}
	return true, strings.TrimSpace(string(data)), nil
}

func readStatusFile(path string) (doorStateSnapshot, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return doorStateSnapshot{}, err
	}
	if err := ownedfile.ValidatePathOwnership("file", path, info); err != nil {
		return doorStateSnapshot{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return doorStateSnapshot{}, errors.New("state file must be a regular file with mode 0600")
	}
	data, err := fsq.ReadRegularNoFollowBounded(path, maxStatusFileBytes)
	if err != nil {
		return doorStateSnapshot{}, err
	}
	var snap doorStateSnapshot
	if err := decodeStrict(data, &snap); err != nil {
		return doorStateSnapshot{}, err
	}
	return snap, nil
}

func evaluateStatus(dir string, now time.Time, requirePQC bool) (statusReport, int) {
	base := statusReport{
		SchemaVersion: statusSchemaVersion,
		State:         stateUnknown,
		Healthy:       false,
		Running:       false,
		RequirePQC:    requirePQC,
		PQCStatus:     pqcStatusUnknown,
		Connections:   []tlsObservation{},
	}

	dirInfo, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		base.State = stateNotRunning
		base.Reason = "not running"
		return base, exitcode.ExitActionRequired
	}
	if err != nil {
		base.Reason = fmt.Sprintf("read door state directory: %v", err)
		return base, exitcode.ExitActionRequired
	}
	if !dirInfo.IsDir() || dirInfo.Mode().Perm()&0o077 != 0 {
		base.Reason = "door state directory must have mode 0700"
		return base, exitcode.ExitActionRequired
	}
	if err := ownedfile.ValidatePathOwnership("directory", dir, dirInfo); err != nil {
		base.Reason = err.Error()
		return base, exitcode.ExitActionRequired
	}

	running, liveGen, err := readUpLock(filepath.Join(dir, "locks", upLockName))
	if err != nil {
		base.Reason = fmt.Sprintf("check running process: %v", err)
		return base, exitcode.ExitActionRequired
	}
	if !running {
		base.State = stateNotRunning
		base.Reason = "not running"
		return base, exitcode.ExitActionRequired
	}
	base.Running = true
	if liveGen == "" {
		base.Reason = "running process generation is missing"
		return base, exitcode.ExitActionRequired
	}

	snap, err := readStatusFile(filepath.Join(dir, statusFileName))
	if errors.Is(err, os.ErrNotExist) {
		base.Reason = "state file missing"
		return base, exitcode.ExitActionRequired
	}
	if err != nil {
		base.Reason = fmt.Sprintf("malformed state file: %v", err)
		return base, exitcode.ExitActionRequired
	}
	if snap.SchemaVersion != statusSchemaVersion {
		base.Reason = fmt.Sprintf("unsupported schema version %d", snap.SchemaVersion)
		return base, exitcode.ExitActionRequired
	}
	if err := validateSnapshot(snap, now); err != nil {
		base.Reason = fmt.Sprintf("malformed state file: %v", err)
		return base, exitcode.ExitActionRequired
	}
	if snap.Generation != liveGen {
		base.Reason = "state file belongs to an older process generation"
		return base, exitcode.ExitActionRequired
	}
	age := now.Sub(snap.ObservedAt)
	if age > maxStatusAge || age < -maxFutureSkew {
		base.Reason = "stale observation"
		return base, exitcode.ExitActionRequired
	}

	conns := make([]tlsObservation, len(snap.Connections))
	for i, c := range snap.Connections {
		c.PQC = snap.TLSMode == tlsModeDirect && isPQCObservation(c.TLSVersion, c.Curve)
		conns[i] = c
	}

	pqcStatus := classifyPQC(snap.TLSMode, conns)
	started := snap.StartedAt.UTC()
	observed := snap.ObservedAt.UTC()
	res := *snap.Resources

	report := statusReport{
		SchemaVersion:    snap.SchemaVersion,
		State:            stateHealthy,
		Healthy:          true,
		Running:          true,
		RequirePQC:       requirePQC,
		PQCStatus:        pqcStatus,
		Generation:       snap.Generation,
		ConfigGeneration: snap.ConfigGeneration,
		PID:              snap.PID,
		StartedAt:        &started,
		ObservedAt:       &observed,
		TLSMode:          snap.TLSMode,
		Connections:      conns,
		Resources:        &res,
	}

	if requirePQC && pqcStatus != pqcStatusVerified {
		report.Healthy = false
		switch {
		case pqcStatus == pqcStatusNonPQC:
			report.State = stateUnhealthy
			report.Reason = "pqc required: non-PQC connection observed"
		case snap.TLSMode == tlsModeProxy:
			report.State = stateUnknown
			report.Reason = "pqc required: TLS terminated by proxy (unknown)"
		case len(conns) == 0:
			report.State = stateUnknown
			report.Reason = "pqc required: no TLS connection observed"
		default:
			report.State = stateUnknown
			report.Reason = "pqc required: TLS state unknown"
		}
		return report, exitcode.ExitActionRequired
	}

	return report, exitcode.ExitSuccess
}

func validateSnapshot(snap doorStateSnapshot, now time.Time) error {
	if snap.Generation == "" || snap.ConfigGeneration == 0 || snap.PID <= 0 {
		return errors.New("missing process or config identity")
	}
	if snap.StartedAt.IsZero() || snap.ObservedAt.IsZero() {
		return errors.New("missing timestamps")
	}
	if snap.StartedAt.After(snap.ObservedAt.Add(maxFutureSkew)) || snap.StartedAt.After(now.Add(maxFutureSkew)) {
		return errors.New("invalid started_at timestamp")
	}
	if snap.TLSMode != tlsModeDirect && snap.TLSMode != tlsModeProxy {
		return errors.New("invalid tls_mode")
	}
	if snap.Connections == nil {
		return errors.New("missing connections list")
	}
	for _, c := range snap.Connections {
		if c.TLSVersion == "" || c.Curve == "" || c.Active < 0 || c.Total == 0 || c.LastObservedAt.IsZero() {
			return errors.New("incomplete connection observation")
		}
	}
	if snap.Resources == nil {
		return errors.New("missing resources")
	}
	for _, r := range []resourceUsage{
		snap.Resources.InFlightRequests,
		snap.Resources.MailboxInFlightRequests,
		snap.Resources.AMQProcesses,
		snap.Resources.MailboxRate,
		snap.Resources.RefusedBearersRate,
		snap.Resources.OAuthRate,
	} {
		if r.Used == nil || *r.Used < 0 || r.Limit == nil || *r.Limit <= 0 || r.Unit == "" || r.Headroom == nil || *r.Headroom < 0 {
			return errors.New("incomplete resource entry")
		}
	}
	return nil
}

func classifyPQC(tlsMode string, conns []tlsObservation) string {
	if len(conns) == 0 || tlsMode == tlsModeProxy {
		return pqcStatusUnknown
	}
	var hasPQC, hasUnknown, hasNonPQC bool
	for _, c := range conns {
		switch {
		case c.TLSVersion == "" || c.TLSVersion == tlsUnknown || c.Curve == "" || c.Curve == tlsUnknown:
			hasUnknown = true
		case isPQCObservation(c.TLSVersion, c.Curve):
			hasPQC = true
		default:
			hasNonPQC = true
		}
	}
	switch {
	case hasNonPQC:
		return pqcStatusNonPQC
	case hasUnknown:
		return pqcStatusUnknown
	case hasPQC:
		return pqcStatusVerified
	default:
		return pqcStatusUnknown
	}
}

func formatStatusText(r statusReport, now time.Time) string {
	var b strings.Builder
	if !r.Running && r.State == stateNotRunning {
		fmt.Fprintf(&b, "amq-door: not running\n")
		return b.String()
	}
	if r.ObservedAt == nil {
		fmt.Fprintf(&b, "amq-door: %s (%s)\n", r.State, r.Reason)
		return b.String()
	}
	age := max(time.Duration(0), now.Sub(*r.ObservedAt)).Round(time.Second)
	if r.Reason != "" {
		fmt.Fprintf(&b, "amq-door: %s (%s; tls=%s pqc=%s generation=%s config=%d observed=%s ago)\n",
			r.State, r.Reason, r.TLSMode, r.PQCStatus, r.Generation, r.ConfigGeneration, age)
	} else {
		fmt.Fprintf(&b, "amq-door: %s (tls=%s pqc=%s generation=%s config=%d observed=%s ago)\n",
			r.State, r.TLSMode, r.PQCStatus, r.Generation, r.ConfigGeneration, age)
	}
	if len(r.Connections) == 0 {
		fmt.Fprintf(&b, "  connections: none observed (unknown)\n")
	} else {
		parts := make([]string, 0, len(r.Connections))
		for _, c := range r.Connections {
			pqcLabel := "non-pqc"
			if c.PQC {
				pqcLabel = "pqc"
			} else if c.TLSVersion == tlsUnknown || c.Curve == tlsUnknown {
				pqcLabel = "unknown"
			}
			parts = append(parts, fmt.Sprintf("%s/%s (%s, active=%d, total=%d)", c.TLSVersion, c.Curve, pqcLabel, c.Active, c.Total))
		}
		fmt.Fprintf(&b, "  connections: %s\n", strings.Join(parts, ", "))
	}
	if r.Resources != nil {
		res := r.Resources
		fmt.Fprintf(&b, "  resources: in_flight=%s, mailbox_in_flight=%s, amq_processes=%s, mailbox_rate=%s, refused_bearers=%s, oauth_rate=%s\n",
			formatResource(res.InFlightRequests),
			formatResource(res.MailboxInFlightRequests),
			formatResource(res.AMQProcesses),
			formatResource(res.MailboxRate),
			formatResource(res.RefusedBearersRate),
			formatResource(res.OAuthRate),
		)
	}
	return b.String()
}

func formatResource(r resourceUsage) string {
	used := "unknown"
	if r.Used != nil {
		used = fmt.Sprintf("%d", *r.Used)
	}
	limit := "unknown"
	if r.Limit != nil {
		limit = fmt.Sprintf("%d", *r.Limit)
	}
	return fmt.Sprintf("%s/%s %s", used, limit, r.Unit)
}

func runStatus(stdout io.Writer, asJSON, requirePQC bool) int {
	home, err := amqhome.Dir()
	now := time.Now().UTC()
	var report statusReport
	var code int
	if err != nil {
		report = statusReport{
			SchemaVersion: statusSchemaVersion,
			State:         stateUnknown,
			Healthy:       false,
			Running:       false,
			Reason:        err.Error(),
			RequirePQC:    requirePQC,
			PQCStatus:     pqcStatusUnknown,
			Connections:   []tlsObservation{},
		}
		code = exitcode.ExitActionRequired
	} else {
		report, code = evaluateStatus(filepath.Join(home, "door"), now, requirePQC)
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
	} else {
		_, _ = io.WriteString(stdout, formatStatusText(report, now))
	}
	return code
}
