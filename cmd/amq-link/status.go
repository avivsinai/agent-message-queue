//go:build darwin || linux

package main

import (
	"cmp"
	"context"
	"crypto/tls"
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
	maxStatusBytes      = 64 << 10
	maxGenBytes         = 64
	statusMaxAge        = 15 * time.Second
	maxStatusConns      = 256
	memberStatusName    = "status.json"
	relayStatusName     = "relay-status.json"
)

// statusSnapshot is the bounded runtime state written by a running `up` or
// `relay` process and read by `amq-link status`.
type statusSnapshot struct {
	SchemaVersion    int               `json:"schema_version"`
	Mode             string            `json:"mode"`
	PeerID           string            `json:"peer_id"`
	PID              int               `json:"pid"`
	Generation       int64             `json:"generation"`
	ConfigGeneration int64             `json:"config_generation"`
	StartedAt        time.Time         `json:"started_at"`
	ObservedAt       time.Time         `json:"observed_at"`
	Ready            bool              `json:"ready"`
	Connections      []connObservation `json:"connections"`
	Resources        statusResources   `json:"resources"`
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

func stringPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// statusReport is the JSON output of `amq-link status --json`.
type statusReport struct {
	SchemaVersion    int               `json:"schema_version"`
	Mode             string            `json:"mode"`
	Running          bool              `json:"running"`
	Health           string            `json:"health"`
	Reason           string            `json:"reason,omitempty"`
	PQC              string            `json:"pqc"`
	RequirePQC       bool              `json:"require_pqc"`
	PeerID           string            `json:"peer_id,omitempty"`
	Generation       int64             `json:"generation,omitempty"`
	ConfigGeneration int64             `json:"config_generation,omitempty"`
	StartedAt        *time.Time        `json:"started_at,omitempty"`
	ObservedAt       *time.Time        `json:"observed_at,omitempty"`
	Connections      []connObservation `json:"connections"`
	Resources        *statusResources  `json:"resources,omitempty"`
}

// secTracker records the negotiated security parameters of every live libp2p
// connection upgraded by a node.
type secTracker struct {
	mu       sync.Mutex
	active   map[*trackedSecureConn]connObservation
	onChange func()
}

func newSecTracker() *secTracker {
	return &secTracker{active: make(map[*trackedSecureConn]connObservation)}
}

func (t *secTracker) setOnChange(fn func()) {
	t.mu.Lock()
	t.onChange = fn
	t.mu.Unlock()
}

func (t *secTracker) wrap(inner sec.SecureTransport) sec.SecureTransport {
	return &observingSecurity{inner: inner, tracker: t}
}

func (t *secTracker) snapshot(layerOf func(peer.ID, string) string) []connObservation {
	t.mu.Lock()
	out := make([]connObservation, 0, len(t.active))
	for _, obs := range t.active {
		if layerOf != nil {
			if id, err := peer.Decode(obs.Peer); err == nil {
				obs.Layer = layerOf(id, obs.Layer)
			}
		}
		out = append(out, obs)
	}
	t.mu.Unlock()
	slices.SortFunc(out, func(a, b connObservation) int {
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
	if len(out) > maxStatusConns {
		out = out[:maxStatusConns]
	}
	return out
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
	return o.record(insecure, sc, "inbound"), nil
}

func (o *observingSecurity) SecureOutbound(ctx context.Context, insecure net.Conn, p peer.ID) (sec.SecureConn, error) {
	sc, err := o.inner.SecureOutbound(ctx, insecure, p)
	if err != nil {
		return nil, err
	}
	return o.record(insecure, sc, "outbound"), nil
}

func (o *observingSecurity) record(insecure net.Conn, sc sec.SecureConn, direction string) sec.SecureConn {
	obs := connObservation{
		Peer:             sc.RemotePeer().String(),
		Direction:        direction,
		Layer:            detectLayer(insecure),
		SecurityProtocol: string(o.inner.ID()),
		ObservedAt:       time.Now().UTC(),
	}
	if tc, ok := sc.(interface{ ConnectionState() tls.ConnectionState }); ok {
		cs := tc.ConnectionState()
		obs.TLSVersion = stringPtr(tlsVersionName(cs.Version))
		obs.TLSCurve = stringPtr(tlsCurveName(cs.CurveID))
	}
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
	cb := o.tracker.onChange
	o.tracker.mu.Unlock()
	if cb != nil {
		cb()
	}
	return wrapped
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
		cb := c.tracker.onChange
		c.tracker.mu.Unlock()
		if cb != nil {
			cb()
		}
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

func isPQCCurve(name string) bool {
	return strings.Contains(name, "MLKEM")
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
	dir       string
	name      string
	genName   string
	gen       int64
	startedAt time.Time

	mu     sync.Mutex
	closed bool
}

func genFileName(statusName string) string {
	return strings.TrimSuffix(statusName, ".json") + ".gen"
}

func newStatusWriter(dir, name string) (*statusWriter, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	genName := genFileName(name)
	prev, err := readGeneration(dir, genName)
	if err != nil {
		return nil, err
	}
	gen := prev + 1
	if err := writeAtomicPrivate(dir, genName, []byte(strconv.FormatInt(gen, 10)+"\n")); err != nil {
		return nil, err
	}
	return &statusWriter{
		dir:       dir,
		name:      name,
		genName:   genName,
		gen:       gen,
		startedAt: time.Now().UTC(),
	}, nil
}

func readGeneration(dir, genName string) (int64, error) {
	data, err := linkipc.ReadOwned(dir, genName, maxGenBytes, 0o600)
	if err != nil {
		return 0, err
	}
	if data == nil {
		return 0, nil
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("malformed generation file %s", genName)
	}
	return v, nil
}

func (w *statusWriter) write(snap statusSnapshot) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	// Refuse to overwrite a newer process generation.
	if cur, err := readGeneration(w.dir, w.genName); err == nil && cur > w.gen {
		return
	}
	snap.SchemaVersion = statusSchemaVersion
	snap.PID = os.Getpid()
	snap.Generation = w.gen
	snap.StartedAt = w.startedAt
	if snap.ObservedAt.IsZero() {
		snap.ObservedAt = time.Now().UTC()
	}
	if snap.Connections == nil {
		snap.Connections = []connObservation{}
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return
	}
	data = append(data, '\n')
	_ = writeAtomicPrivate(w.dir, w.name, data)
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
	if cur, err := readGeneration(w.dir, w.genName); err == nil && cur > w.gen {
		return
	}
	_ = os.Remove(filepath.Join(w.dir, w.name))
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
	var dir, name, mode string
	if configPath != "" {
		abs, err := filepath.Abs(configPath)
		if err != nil {
			return err
		}
		dir, name, mode = filepath.Dir(abs), relayStatusName, "relay"
	} else {
		var err error
		dir, err = linkipc.Dir()
		if err != nil {
			return err
		}
		name, mode = memberStatusName, "member"
	}
	report, healthy := readStatus(dir, name, mode, requirePQC, time.Now().UTC())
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

func readStatus(dir, name, mode string, requirePQC bool, now time.Time) (statusReport, bool) {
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
	if snap.Generation <= 0 || snap.PID <= 0 || snap.ObservedAt.IsZero() {
		return unknown("malformed state")
	}
	if recordedGen, err := readGeneration(dir, genFileName(name)); err != nil {
		return unknown("malformed generation state")
	} else if recordedGen > 0 && snap.Generation < recordedGen {
		return unknown("older process generation")
	}
	if !processAlive(snap.PID) {
		return unknown("not running")
	}
	if now.Sub(snap.ObservedAt) > statusMaxAge || snap.ObservedAt.Sub(now) > statusMaxAge {
		return unknown("stale state")
	}

	conns := snap.Connections
	if conns == nil {
		conns = []connObservation{}
	}
	pqcState := evaluatePQC(conns)

	started := snap.StartedAt
	observed := snap.ObservedAt
	res := snap.Resources
	report := statusReport{
		SchemaVersion:    statusSchemaVersion,
		Mode:             snap.Mode,
		Running:          true,
		Health:           "healthy",
		PQC:              pqcState,
		RequirePQC:       requirePQC,
		PeerID:           snap.PeerID,
		Generation:       snap.Generation,
		ConfigGeneration: snap.ConfigGeneration,
		StartedAt:        &started,
		ObservedAt:       &observed,
		Connections:      conns,
		Resources:        &res,
	}

	if !snap.Ready {
		report.Health = "unhealthy"
		report.Reason = "not ready"
		return report, false
	}
	if requirePQC {
		switch pqcState {
		case "verified":
			return report, true
		case "fallback":
			report.Health = "unhealthy"
			report.Reason = "pqc fallback connection observed"
			return report, false
		default:
			report.Health = "unknown"
			report.Reason = "no active connections to verify pqc"
			return report, false
		}
	}
	return report, true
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
		r.Mode, r.Health, r.PQC, r.Generation, len(r.Connections), extra)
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
