//go:build darwin || linux

package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/core/sec"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

const (
	statusSchemaVersion = 1
	statusFormatMarker  = "amq-link-status"
	genFilePrefix       = "amq-link-gen: "
	maxStatusBytes      = 64 << 10
	maxGenBytes         = 64
	statusMaxAge        = 15 * time.Second
	maxStatusConns      = 256
	memberStatusName    = "status.json"
)

func relayStatusFileName(configName string) string {
	base := filepath.Base(configName)
	if base == "" || base == "." || base == ".." {
		base = "relay.json"
	}
	return base + ".status.json"
}

// statusSnapshot is the bounded runtime state written by a running `up` or
// `relay` process and read by `amq-link status`.
type statusSnapshot struct {
	Format               string            `json:"format"`
	SchemaVersion        int               `json:"schema_version"`
	Mode                 string            `json:"mode"`
	ConfigName           string            `json:"config_name,omitempty"`
	InstanceID           string            `json:"instance_id,omitempty"`
	PeerID               string            `json:"peer_id"`
	PID                  int               `json:"pid"`
	Generation           int64             `json:"generation"`
	ConfigGeneration     int64             `json:"config_generation"`
	StartedAt            time.Time         `json:"started_at"`
	ObservedAt           time.Time         `json:"observed_at"`
	Ready                *bool             `json:"ready"`
	PQC                  string            `json:"pqc"`
	ConnectionsTotal     *int              `json:"connections_total"`
	ConnectionsTruncated bool              `json:"connections_truncated,omitempty"`
	Connections          []connObservation `json:"connections"`
	Resources            *statusResources  `json:"resources"`
}

// connObservation records the security protocol and TLS parameters negotiated
// for one live connection.
type connObservation struct {
	Peer                string    `json:"peer"`
	Direction           string    `json:"direction"`
	Layer               string    `json:"layer"`
	SecurityProtocol    string    `json:"security_protocol"`
	TLSVersion          *string   `json:"tls_version"`
	TLSCurve            *string   `json:"tls_curve"`
	TransportTLSVersion *string   `json:"transport_tls_version,omitempty"`
	TransportTLSCurve   *string   `json:"transport_tls_curve,omitempty"`
	PQC                 bool      `json:"pqc"`
	ObservedAt          time.Time `json:"observed_at"`
}

// statusResources carries typed {used, limit, unit} counts per resource.
type statusResources struct {
	Circuits      *resourceUsage `json:"circuits,omitempty"`
	Reservations  *resourceUsage `json:"reservations,omitempty"`
	OpenExchanges *resourceUsage `json:"open_exchanges,omitempty"`
	CircuitBytes  *resourceUsage `json:"circuit_bytes,omitempty"`
}

// resourceUsage reports one bounded resource. Headroom is derived only when
// both used and limit are known.
type resourceUsage struct {
	Used     *int64 `json:"used"`
	Limit    *int64 `json:"limit"`
	Unit     string `json:"unit"`
	Headroom *int64 `json:"headroom"`
}

func newResource(used, limit *int64, unit string) *resourceUsage {
	r := &resourceUsage{Used: used, Limit: limit, Unit: unit}
	if used != nil && limit != nil {
		h := max(*limit-*used, 0)
		r.Headroom = &h
	}
	return r
}

func int64Ptr(v int64) *int64 { return &v }
func intPtr(v int) *int       { return &v }
func boolPtr(v bool) *bool    { return &v }

func stringPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// statusReport is the JSON output of `amq-link status --json`.
type statusReport struct {
	SchemaVersion        int               `json:"schema_version"`
	Mode                 string            `json:"mode"`
	Running              bool              `json:"running"`
	Health               string            `json:"health"`
	Reason               string            `json:"reason,omitempty"`
	PQC                  string            `json:"pqc"`
	RequirePQC           bool              `json:"require_pqc"`
	PeerID               string            `json:"peer_id,omitempty"`
	Generation           int64             `json:"generation,omitempty"`
	ConfigGeneration     int64             `json:"config_generation,omitempty"`
	StartedAt            *time.Time        `json:"started_at,omitempty"`
	ObservedAt           *time.Time        `json:"observed_at,omitempty"`
	ConnectionsTotal     int               `json:"connections_total"`
	ConnectionsTruncated bool              `json:"connections_truncated,omitempty"`
	Connections          []connObservation `json:"connections"`
	Resources            *statusResources  `json:"resources,omitempty"`
}

// secTracker records the negotiated security parameters of every live libp2p
// connection upgraded by a node.
type secTracker struct {
	mu     sync.Mutex
	active map[*trackedSecureConn]connObservation
}

func newSecTracker() *secTracker {
	return &secTracker{active: make(map[*trackedSecureConn]connObservation)}
}

func (t *secTracker) wrap(inner sec.SecureTransport) sec.SecureTransport {
	return &observingSecurity{inner: inner, tracker: t}
}

// snapshot returns the bounded connection list, the true total count, the
// full-set PQC classification computed across every live connection before
// truncation, and whether the list was truncated.
func (t *secTracker) snapshot(layerOf func(peer.ID, string) string) (conns []connObservation, total int, fullPQC string, truncated bool) {
	t.mu.Lock()
	all := make([]connObservation, 0, len(t.active))
	for _, obs := range t.active {
		if layerOf != nil {
			if id, err := peer.Decode(obs.Peer); err == nil {
				obs.Layer = layerOf(id, obs.Layer)
			}
		}
		all = append(all, obs)
	}
	t.mu.Unlock()
	total = len(all)
	fullPQC = evaluatePQC(all)
	slices.SortFunc(all, func(a, b connObservation) int {
		if c := cmp.Compare(a.Peer, b.Peer); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Direction, b.Direction); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Layer, b.Layer); c != 0 {
			return c
		}
		return cmp.Compare(a.SecurityProtocol, b.SecurityProtocol)
	})
	if len(all) > maxStatusConns {
		all = all[:maxStatusConns]
		truncated = true
	}
	return all, total, fullPQC, truncated
}

type observingSecurity struct {
	inner   sec.SecureTransport
	tracker *secTracker
}

var _ sec.SecureTransport = (*observingSecurity)(nil)

func (o *observingSecurity) ID() protocol.ID { return o.inner.ID() }

func (o *observingSecurity) SecureInbound(ctx context.Context, insecure net.Conn, p peer.ID) (sec.SecureConn, error) {
	sc, err := o.inner.SecureInbound(ctx, insecure, p)
	if err != nil {
		return nil, err
	}
	return o.record(insecure, sc, "inbound")
}

func (o *observingSecurity) SecureOutbound(ctx context.Context, insecure net.Conn, p peer.ID) (sec.SecureConn, error) {
	sc, err := o.inner.SecureOutbound(ctx, insecure, p)
	if err != nil {
		return nil, err
	}
	return o.record(insecure, sc, "outbound")
}

func (o *observingSecurity) record(insecure net.Conn, sc sec.SecureConn, direction string) (sec.SecureConn, error) {
	// Check the inner stream before returning it to libp2p. A secure relay
	// connection alone says nothing about the peer-to-peer negotiation.
	tc, ok := sc.(interface{ ConnectionState() tls.ConnectionState })
	if !ok {
		_ = sc.Close()
		return nil, errors.New("peer TLS negotiation unavailable")
	}
	cs := tc.ConnectionState()
	if !cs.HandshakeComplete || cs.Version != tls.VersionTLS13 || cs.CurveID != tls.X25519MLKEM768 {
		_ = sc.Close()
		return nil, errors.New("peer requires TLS 1.3 with X25519MLKEM768")
	}
	obs := connObservation{
		Peer:             sc.RemotePeer().String(),
		Direction:        direction,
		Layer:            detectLayer(insecure),
		SecurityProtocol: string(o.inner.ID()),
		ObservedAt:       time.Now().UTC(),
	}
	obs.TLSVersion = stringPtr(tlsVersionName(cs.Version))
	obs.TLSCurve = stringPtr(tlsCurveName(cs.CurveID))
	if wsConn, ok := insecure.(interface{ NetConn() net.Conn }); ok {
		if tc, ok := wsConn.NetConn().(interface{ ConnectionState() tls.ConnectionState }); ok {
			cs := tc.ConnectionState()
			obs.TransportTLSVersion = stringPtr(tlsVersionName(cs.Version))
			obs.TransportTLSCurve = stringPtr(tlsCurveName(cs.CurveID))
		}
	}
	obs.PQC = isConnPQC(obs)
	wrapped := &trackedSecureConn{SecureConn: sc, tracker: o.tracker}
	o.tracker.mu.Lock()
	o.tracker.active[wrapped] = obs
	o.tracker.mu.Unlock()
	return wrapped, nil
}

type trackedSecureConn struct {
	sec.SecureConn
	tracker *secTracker
	once    sync.Once
}

func (c *trackedSecureConn) Close() error {
	c.once.Do(func() {
		c.tracker.mu.Lock()
		delete(c.tracker.active, c)
		c.tracker.mu.Unlock()
	})
	return c.SecureConn.Close()
}

func detectLayer(insecure net.Conn) string {
	if mc, ok := insecure.(interface{ RemoteMultiaddr() ma.Multiaddr }); ok {
		if viaRelay(mc.RemoteMultiaddr()) != "" {
			return "circuit"
		}
	}
	return "direct"
}

func tlsVersionName(v uint16) string {
	if v == 0 {
		return ""
	}
	return tls.VersionName(v)
}

func tlsCurveName(id tls.CurveID) string {
	if id == 0 {
		return ""
	}
	return id.String()
}

// isPQCCurve matches exact TLS 1.3 hybrid ML-KEM named groups only.
func isPQCCurve(name string) bool {
	switch name {
	case "X25519MLKEM768", "SecP256r1MLKEM768", "SecP384r1MLKEM1024":
		return true
	default:
		return false
	}
}

func isConnPQC(c connObservation) bool {
	if c.SecurityProtocol != "/tls/1.0.0" {
		return false
	}
	if c.TLSVersion == nil || *c.TLSVersion != "TLS 1.3" {
		return false
	}
	if c.TLSCurve == nil || !isPQCCurve(*c.TLSCurve) {
		return false
	}
	if c.TransportTLSVersion != nil || c.TransportTLSCurve != nil {
		if c.TransportTLSVersion == nil || *c.TransportTLSVersion != "TLS 1.3" {
			return false
		}
		if c.TransportTLSCurve == nil || !isPQCCurve(*c.TransportTLSCurve) {
			return false
		}
	}
	return true
}

// statusWriter owns the state file and monotonic generation counter for one
// running `up` or `relay` process.
type statusWriter struct {
	dir        string
	name       string
	genName    string
	gen        int64
	instanceID string
	startedAt  time.Time
	protected  map[string]bool
	warn       func(error)

	mu     sync.Mutex
	closed bool
	wrote  bool
	warned string
}

func genFileName(statusName string) string {
	return strings.TrimSuffix(statusName, ".json") + ".gen"
}

func newInstanceID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func newStatusWriter(dir, name string, protected []string, warn func(error)) (*statusWriter, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	genName := genFileName(name)
	prot := make(map[string]bool, len(protected))
	for _, p := range protected {
		if base := filepath.Base(p); base != "" && base != "." && base != ".." {
			prot[base] = true
		}
	}
	if prot[name] {
		return nil, fmt.Errorf("status file %q collides with a configured file", name)
	}
	if prot[genName] {
		return nil, fmt.Errorf("status generation file %q collides with a configured file", genName)
	}
	if err := checkOwnedStatusPath(dir, name); err != nil {
		return nil, err
	}
	prev, _, err := readGeneration(dir, genName)
	if err != nil {
		return nil, err
	}
	gen := prev + 1
	if err := writeAtomicPrivate(dir, genName, []byte(genFilePrefix+strconv.FormatInt(gen, 10)+"\n")); err != nil {
		return nil, err
	}
	return &statusWriter{
		dir:        dir,
		name:       name,
		genName:    genName,
		gen:        gen,
		instanceID: newInstanceID(),
		startedAt:  time.Now().UTC(),
		protected:  prot,
		warn:       warn,
	}, nil
}

// checkOwnedStatusPath refuses to overwrite a symlink, non-regular file, or an
// existing regular file that is not a recognizable amq-link status file.
func checkOwnedStatusPath(dir, name string) error {
	path := filepath.Join(dir, name)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect %s: %w", name, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to overwrite non-regular file %s", name)
	}
	data, err := linkipc.ReadOwned(dir, name, maxStatusBytes, 0o600)
	if err != nil || data == nil {
		return fmt.Errorf("refusing to overwrite unowned file %s", name)
	}
	var existing statusSnapshot
	if err := linkipc.DecodeStrict(data, &existing); err != nil ||
		existing.Format != statusFormatMarker ||
		existing.SchemaVersion != statusSchemaVersion ||
		(existing.Mode != "relay" && existing.Mode != "member") {
		return fmt.Errorf("refusing to overwrite unrelated file %s", name)
	}
	return nil
}

func readGeneration(dir, genName string) (int64, bool, error) {
	path := filepath.Join(dir, genName)
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return 0, true, fmt.Errorf("refusing non-regular generation file %s", genName)
	}
	data, err := linkipc.ReadOwned(dir, genName, maxGenBytes, 0o600)
	if err != nil {
		return 0, false, err
	}
	if data == nil {
		return 0, false, nil
	}
	text := strings.TrimSpace(string(data))
	num, ok := strings.CutPrefix(text, genFilePrefix)
	if !ok {
		return 0, true, fmt.Errorf("malformed generation file %s", genName)
	}
	v, err := strconv.ParseInt(strings.TrimSpace(num), 10, 64)
	if err != nil || v <= 0 {
		return 0, true, fmt.Errorf("malformed generation file %s", genName)
	}
	return v, true, nil
}

func (w *statusWriter) warnOnce(err error) {
	if w.warn == nil {
		return
	}
	text := ""
	if err != nil {
		text = err.Error()
	}
	if text != "" && text != w.warned {
		w.warn(err)
	}
	w.warned = text
}

func (w *statusWriter) write(snap statusSnapshot, extraProtected ...string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	for _, p := range extraProtected {
		if base := filepath.Base(p); base == w.name || base == w.genName {
			w.warnOnce(fmt.Errorf("status file %q collides with a configured file", base))
			return
		}
	}
	if w.protected[w.name] || w.protected[w.genName] {
		return
	}
	// Refuse to overwrite a newer process generation.
	if cur, exists, err := readGeneration(w.dir, w.genName); err != nil || (exists && cur > w.gen) {
		return
	}
	if err := checkOwnedStatusPath(w.dir, w.name); err != nil {
		w.warnOnce(err)
		return
	}
	snap.Format = statusFormatMarker
	snap.SchemaVersion = statusSchemaVersion
	snap.InstanceID = w.instanceID
	snap.PID = os.Getpid()
	snap.Generation = w.gen
	snap.StartedAt = w.startedAt
	if snap.ObservedAt.IsZero() {
		snap.ObservedAt = time.Now().UTC()
	}
	if snap.Connections == nil {
		snap.Connections = []connObservation{}
	}
	if snap.ConnectionsTotal == nil {
		snap.ConnectionsTotal = intPtr(len(snap.Connections))
	}
	if snap.PQC == "" {
		snap.PQC = evaluatePQC(snap.Connections)
	}
	data, err := marshalBoundedStatus(snap, maxStatusBytes)
	if err != nil {
		return
	}
	if err := writeAtomicPrivate(w.dir, w.name, data); err != nil {
		w.warnOnce(err)
		return
	}
	w.wrote = true
	w.warnOnce(nil)
}

// marshalBoundedStatus encodes snap within limit bytes, truncating the
// connection slice if needed while preserving ConnectionsTotal and full-set PQC.
func marshalBoundedStatus(snap statusSnapshot, limit int) ([]byte, error) {
	for {
		data, err := json.Marshal(snap)
		if err != nil {
			return nil, err
		}
		data = append(data, '\n')
		if len(data) <= limit {
			return data, nil
		}
		if len(snap.Connections) == 0 {
			return nil, fmt.Errorf("status snapshot exceeds %d bytes", limit)
		}
		snap.Connections = snap.Connections[:len(snap.Connections)/2]
		snap.ConnectionsTruncated = true
	}
}

func (w *statusWriter) close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	w.closed = true
	if !w.wrote {
		return
	}
	if cur, exists, err := readGeneration(w.dir, w.genName); err != nil || (exists && cur > w.gen) {
		return
	}
	path := filepath.Join(w.dir, w.name)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	data, err := linkipc.ReadOwned(w.dir, w.name, maxStatusBytes, 0o600)
	if err != nil || data == nil {
		return
	}
	var existing statusSnapshot
	if err := linkipc.DecodeStrict(data, &existing); err != nil {
		return
	}
	if existing.Format != statusFormatMarker ||
		existing.PID != os.Getpid() ||
		existing.Generation != w.gen ||
		existing.InstanceID != w.instanceID {
		return
	}
	_ = os.Remove(path)
}

// writeAtomicPrivate writes data to a private mode-0600 file using
// temp-file write + fsync + rename in dir.
func writeAtomicPrivate(dir, name string, data []byte) (err error) {
	f, err := os.CreateTemp(dir, "."+name+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	if err = f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err = f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, name))
}

func runStatus(configPath string, jsonOut, requirePQC bool, stdout io.Writer) error {
	var dir, name, mode, configName string
	if configPath != "" {
		abs, err := filepath.Abs(configPath)
		if err != nil {
			return err
		}
		configName = filepath.Base(abs)
		dir, name, mode = filepath.Dir(abs), relayStatusFileName(configName), "relay"
	} else {
		var err error
		dir, err = linkipc.Dir()
		if err != nil {
			return err
		}
		name, mode = memberStatusName, "member"
	}
	report, healthy := readStatus(dir, name, mode, configName, requirePQC, time.Now().UTC())
	if jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return err
		}
	} else {
		writeStatusText(stdout, report)
	}
	if !healthy {
		return &exitcode.SilentExitError{Code: exitcode.ExitActionRequired}
	}
	return nil
}

func readStatus(dir, name, mode, expectedConfigName string, requirePQC bool, now time.Time) (statusReport, bool) {
	unknown := func(reason string) (statusReport, bool) {
		return statusReport{
			SchemaVersion: statusSchemaVersion,
			Mode:          mode,
			Running:       false,
			Health:        "unknown",
			Reason:        reason,
			PQC:           "unknown",
			RequirePQC:    requirePQC,
			Connections:   []connObservation{},
		}, false
	}

	data, err := linkipc.ReadOwned(dir, name, maxStatusBytes, 0o600)
	if err != nil {
		return unknown("unreadable state: " + err.Error())
	}
	if data == nil {
		return unknown("not running")
	}
	var snap statusSnapshot
	if err := linkipc.DecodeStrict(data, &snap); err != nil {
		return unknown("malformed state")
	}
	if snap.SchemaVersion != statusSchemaVersion {
		return unknown(fmt.Sprintf("unsupported schema version %d", snap.SchemaVersion))
	}
	if snap.Mode != mode {
		return unknown(fmt.Sprintf("state mode %q does not match %q", snap.Mode, mode))
	}
	if mode == "relay" && snap.ConfigName != expectedConfigName {
		return unknown("state config identity mismatch")
	}
	if !validateSnapshotCompleteness(&snap, mode) {
		return unknown("malformed state")
	}
	recordedGen, genExists, err := readGeneration(dir, genFileName(name))
	if err != nil {
		return unknown("malformed generation state")
	}
	if !genExists {
		return unknown("missing process generation")
	}
	if snap.Generation < recordedGen {
		return unknown("older process generation")
	}
	if snap.Generation != recordedGen {
		return unknown("mismatched process generation")
	}
	if !processAlive(snap.PID) {
		return unknown("not running")
	}
	if now.Sub(snap.ObservedAt) > statusMaxAge || snap.ObservedAt.Sub(now) > statusMaxAge {
		return unknown("stale state")
	}

	totalConns := *snap.ConnectionsTotal
	truncated := snap.ConnectionsTruncated || totalConns > len(snap.Connections)
	pqcState := snap.PQC
	if !truncated {
		evaluated := evaluatePQC(snap.Connections)
		if snap.PQC != evaluated {
			return unknown("malformed state")
		}
		pqcState = evaluated
	} else if evaluatePQC(snap.Connections) == "fallback" {
		pqcState = "fallback"
	}

	started := snap.StartedAt
	observed := snap.ObservedAt
	res := *snap.Resources
	report := statusReport{
		SchemaVersion:        statusSchemaVersion,
		Mode:                 snap.Mode,
		Running:              true,
		Health:               "healthy",
		PQC:                  pqcState,
		RequirePQC:           requirePQC,
		PeerID:               snap.PeerID,
		Generation:           snap.Generation,
		ConfigGeneration:     snap.ConfigGeneration,
		StartedAt:            &started,
		ObservedAt:           &observed,
		ConnectionsTotal:     totalConns,
		ConnectionsTruncated: truncated,
		Connections:          snap.Connections,
		Resources:            &res,
	}

	if !*snap.Ready {
		report.Health = "unhealthy"
		report.Reason = "not ready"
		return report, false
	}
	if requirePQC {
		if pqcState == "fallback" {
			report.Health = "unhealthy"
			report.Reason = "pqc fallback connection observed"
			return report, false
		}
		if truncated {
			report.Health = "unknown"
			report.PQC = "unknown"
			report.Reason = "truncated connection list cannot certify pqc"
			return report, false
		}
		if pqcState == "verified" {
			return report, true
		}
		report.Health = "unknown"
		report.Reason = "no active connections to verify pqc"
		return report, false
	}
	return report, true
}

func validateSnapshotCompleteness(snap *statusSnapshot, mode string) bool {
	if snap.Format != statusFormatMarker {
		return false
	}
	if snap.PeerID == "" || snap.PID <= 0 || snap.Generation <= 0 || snap.ConfigGeneration <= 0 {
		return false
	}
	if snap.StartedAt.IsZero() || snap.ObservedAt.IsZero() {
		return false
	}
	if snap.Ready == nil || snap.Connections == nil || snap.ConnectionsTotal == nil || snap.Resources == nil {
		return false
	}
	if *snap.ConnectionsTotal < len(snap.Connections) {
		return false
	}
	switch snap.PQC {
	case "verified", "fallback", "unknown":
	default:
		return false
	}
	for _, c := range snap.Connections {
		if c.Peer == "" || c.Layer == "" || c.SecurityProtocol == "" || c.ObservedAt.IsZero() {
			return false
		}
		if c.Direction != "inbound" && c.Direction != "outbound" {
			return false
		}
	}
	switch mode {
	case "relay":
		return validResource(snap.Resources.Circuits, "circuits", true) &&
			validResource(snap.Resources.Reservations, "reservations", true) &&
			validResource(snap.Resources.CircuitBytes, "bytes", false)
	case "member":
		if !validResource(snap.Resources.OpenExchanges, "exchanges", true) {
			return false
		}
		if snap.Resources.Reservations != nil && !validResource(snap.Resources.Reservations, "reservations", true) {
			return false
		}
		return true
	default:
		return false
	}
}

func validResource(r *resourceUsage, unit string, requireUsed bool) bool {
	if r == nil || r.Unit != unit {
		return false
	}
	if requireUsed && (r.Used == nil || r.Limit == nil || r.Headroom == nil) {
		return false
	}
	if r.Used != nil && *r.Used < 0 {
		return false
	}
	if r.Limit != nil && *r.Limit < 0 {
		return false
	}
	if r.Used != nil && r.Limit != nil {
		want := max(*r.Limit-*r.Used, 0)
		if r.Headroom == nil || *r.Headroom != want {
			return false
		}
	} else if r.Headroom != nil {
		return false
	}
	return true
}

func evaluatePQC(conns []connObservation) string {
	if len(conns) == 0 {
		return "unknown"
	}
	for _, c := range conns {
		if !isConnPQC(c) {
			return "fallback"
		}
	}
	return "verified"
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func writeStatusText(w io.Writer, r statusReport) {
	if !r.Running {
		if r.Reason != "" {
			_, _ = fmt.Fprintf(w, "amq-link %s: %s (health=%s)\n", r.Mode, r.Reason, r.Health)
		} else {
			_, _ = fmt.Fprintf(w, "amq-link %s: not running (health=%s)\n", r.Mode, r.Health)
		}
		return
	}
	extra := ""
	if r.Reason != "" {
		extra = ", reason=" + r.Reason
	}
	_, _ = fmt.Fprintf(w, "amq-link %s: %s (pqc=%s, gen=%d, conns=%d%s)\n",
		r.Mode, r.Health, r.PQC, r.Generation, r.ConnectionsTotal, extra)
	if r.Resources != nil {
		var parts []string
		if r.Resources.Circuits != nil {
			parts = append(parts, formatResource("circuits", r.Resources.Circuits))
		}
		if r.Resources.Reservations != nil {
			parts = append(parts, formatResource("reservations", r.Resources.Reservations))
		}
		if r.Resources.OpenExchanges != nil {
			parts = append(parts, formatResource("open_exchanges", r.Resources.OpenExchanges))
		}
		if len(parts) > 0 {
			_, _ = fmt.Fprintf(w, "  resources: %s\n", strings.Join(parts, " "))
		}
	}
	for _, c := range r.Connections {
		tlsPart := "tls=none"
		if c.TLSVersion != nil {
			curve := "unknown"
			if c.TLSCurve != nil {
				curve = *c.TLSCurve
			}
			tlsPart = fmt.Sprintf("tls=%s curve=%s", *c.TLSVersion, curve)
		}
		wssPart := ""
		if c.TransportTLSVersion != nil {
			curve := "unknown"
			if c.TransportTLSCurve != nil {
				curve = *c.TransportTLSCurve
			}
			wssPart = fmt.Sprintf(" wss=%s/%s", *c.TransportTLSVersion, curve)
		}
		_, _ = fmt.Fprintf(w, "  conn %s %s %s %s%s\n", c.Direction, c.Peer, c.SecurityProtocol, tlsPart, wssPart)
	}
}

func formatResource(name string, r *resourceUsage) string {
	used, limit := "unknown", "unknown"
	if r.Used != nil {
		used = strconv.FormatInt(*r.Used, 10)
	}
	if r.Limit != nil {
		limit = strconv.FormatInt(*r.Limit, 10)
	}
	return fmt.Sprintf("%s=%s/%s", name, used, limit)
}
