package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
)

const (
	upDialDebounce   = time.Second
	upDialMaxBackoff = 5 * time.Minute
)

type upDialSchedulerConfig struct {
	root     string
	peers    []string
	debounce time.Duration
	now      func() time.Time
	load     func(string, string) (bridge.DialConfig, error)
	dial     func(context.Context, string, string, bridge.DialConfig) error
	logf     func(string, ...any)
	// onPeersChanged runs while the scheduler holds its mutex whenever the
	// scheduled set gains its first peer or loses its last one. The up loop
	// uses it to run the dial ticker only while a dial record exists.
	onPeersChanged func(hasPeers bool)
}

type upDialPeer struct {
	lastErr    string
	lastRecord string
	pullAt     time.Time
	retryAt    time.Time
	txAt       time.Time
	backoff    time.Duration
	busyDelay  time.Duration
	running    bool
	cancel     context.CancelFunc
}

type upDialScheduler struct {
	// scan reads the configured routes for this transport in one pass.
	scan           func(report func(string, error)) error
	retryDelay     func(time.Duration) time.Duration
	mailWaiting    func(string) bool
	root           string
	peers          map[string]*upDialPeer
	debounce       time.Duration
	now            func() time.Time
	load           func(string, string) (bridge.DialConfig, error)
	dial           func(context.Context, string, string, bridge.DialConfig) error
	logf           func(string, ...any)
	onPeersChanged func(bool)
	mu             sync.Mutex
	closed         bool
	wg             sync.WaitGroup
	lastRefusals   map[string]string
	lastPeerErr    string
}

func newUpDialScheduler(cfg upDialSchedulerConfig) *upDialScheduler {
	if cfg.now == nil {
		cfg.now = time.Now
	}
	if cfg.debounce <= 0 {
		cfg.debounce = upDialDebounce
	}
	if cfg.load == nil {
		cfg.load = bridge.LoadDialConfig
	}
	if cfg.logf == nil {
		cfg.logf = func(format string, args ...any) { fmt.Fprintf(os.Stderr, "amq-bridge: "+format+"\n", args...) }
	}
	s := &upDialScheduler{
		root: cfg.root, peers: map[string]*upDialPeer{}, debounce: cfg.debounce,
		now: cfg.now, load: cfg.load, dial: cfg.dial, logf: cfg.logf,
		onPeersChanged: cfg.onPeersChanged, lastRefusals: map[string]string{},
		retryDelay:  rand.N[time.Duration],
		mailWaiting: func(name string) bool { return mailWaiting(cfg.root, name) },
	}
	s.scan = s.scanCommands
	for _, peer := range cfg.peers {
		s.peers[peer] = &upDialPeer{}
	}
	return s
}

// notifyPeersChanged runs the ticker hook after the scheduled set changes.
// Callers hold s.mu; the hook must not call back into the scheduler.
func (s *upDialScheduler) notifyPeersChanged() {
	if s.onPeersChanged != nil {
		s.onPeersChanged(len(s.peers) > 0)
	}
}

func (s *upDialScheduler) txChanged(name string) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if peer := s.peers[name]; peer != nil && peer.txAt.IsZero() {
		peer.txAt = now.Add(s.debounce)
		// A new transfer must not sit behind an idle peer's long retry.
		if peer.retryAt.After(peer.txAt) {
			peer.retryAt = peer.txAt
		}
	}
}

func (s *upDialScheduler) tick(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	setChanged := false
	for name, peer := range s.peers {
		if peer.running || now.Before(peer.retryAt) {
			continue
		}
		pending := !peer.txAt.IsZero()
		txDue := pending && !now.Before(peer.txAt)
		retryDue := !peer.retryAt.IsZero() && !now.Before(peer.retryAt)
		pullDue := !now.Before(peer.pullAt)
		if !txDue && !retryDue && !pullDue {
			continue
		}
		// The dial record is fully hot: every attempt reloads the whole
		// record and execs what it says now. A new or changed record dials
		// on the next attempt; a cleared record stops dialing.
		cfg, err := s.load(s.root, name)
		if errors.Is(err, bridge.ErrDialNotConfigured) {
			s.logf("dial peer=%s record cleared; not dialing", name)
			delete(s.peers, name)
			setChanged = true
			continue
		}
		if err != nil {
			// Refuse and drop: the rescan re-reads the record every 5 s
			// at most, and the refusal line repeats only on a state
			// change (refusal text or recovery). The dedupe map
			// outlives the dropped peer.
			s.recordRefusal(name, err)
			delete(s.peers, name)
			setChanged = true
			continue
		}
		s.recordRecovery(name)
		// One line per record change, as the README promises: the next
		// attempt already dials what the record says now.
		if fingerprint := dialRecordFingerprint(cfg); fingerprint != peer.lastRecord {
			if peer.lastRecord != "" {
				s.logf("dial peer=%s record changed; applying on this attempt", name)
			}
			peer.lastRecord = fingerprint
		}
		peer.txAt = time.Time{}
		peer.pullAt = now.Add(cfg.Interval)
		peer.running = true
		ctx, cancel := context.WithCancel(context.Background())
		peer.cancel = cancel
		s.wg.Add(1)
		go s.run(ctx, name, peer, cfg, pending)
	}
	if setChanged {
		s.notifyPeersChanged()
	}
}

func (s *upDialScheduler) nextRetry(now time.Time, delay time.Duration) time.Time {
	if delay > 0 {
		delay = s.retryDelay(delay)
	}
	return now.Add(delay)
}

// A transfer name is enough to shorten a retry. The round itself
// validates the contents. Do not read every queued payload on each failure.
func mailWaiting(root, peer string) bool {
	dir, err := os.Open(filepath.Join(root, "bridge", "tx", peer))
	if err != nil {
		return false
	}
	defer func() { _ = dir.Close() }()
	for {
		names, err := dir.Readdirnames(32)
		for _, name := range names {
			if _, err := xferv3.ParseID(name); err == nil {
				return true
			}
		}
		if err != nil {
			return false
		}
	}
}

func (s *upDialScheduler) run(ctx context.Context, name string, peer *upDialPeer, cfg bridge.DialConfig, pending bool) {
	defer s.wg.Done()
	err := s.dial(ctx, cfg.Root, name, cfg)
	// Check the queue outside the scheduler lock. A transfer can predate
	// startup or survive an attempt that consumed the filesystem event.
	waiting := err != nil && s.mailWaiting(name)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	now := s.now()
	peer.running, peer.cancel = false, nil
	// A remote capacity refusal can persist. Give the peer more time
	// without counting it as an outage. A local lock stays a short retry.
	remoteBusy := errors.Is(err, linkipc.RefusalBusy)
	if !remoteBusy {
		peer.busyDelay = 0
	}
	if remoteBusy || errors.Is(err, errExchangeBusy) {
		if remoteBusy {
			if peer.busyDelay == s.debounce {
				s.logf("dial peer=%s is busy; retrying", name)
			}
			peer.busyDelay = min(5*time.Second, max(s.debounce, 2*peer.busyDelay))
			// Jitter only the second half so repeated collisions cannot
			// produce an unbounded series of immediate retries.
			half := peer.busyDelay / 2
			peer.retryAt = s.nextRetry(now.Add(half), peer.busyDelay-half)
		} else {
			peer.retryAt = s.nextRetry(now, s.debounce)
		}
		// The lock prevented the send. An incoming round can clear
		// retryAt, so keep the send scheduled independently.
		if (pending || waiting) && peer.txAt.IsZero() {
			peer.txAt = peer.retryAt
		}
		s.mu.Unlock()
		return
	}
	if err != nil {
		previous := peer.backoff
		if peer.backoff == 0 {
			peer.backoff = upDialDebounce
		} else {
			peer.backoff *= 2
		}
		if peer.backoff > upDialMaxBackoff {
			peer.backoff = upDialMaxBackoff
		}
		delay := peer.backoff
		if waiting || !peer.txAt.IsZero() {
			delay = min(delay, 15*time.Second)
		}
		peer.retryAt = s.nextRetry(now, delay)
		// One line per state change: first failure of an outage, or the
		// failure changing kind while capped. Not one line per attempt.
		text := err.Error()
		if previous == 0 || text != peer.lastErr {
			s.logf("dial peer=%s failed; next=%s: %v", name, peer.retryAt.Format(time.RFC3339), err)
			peer.lastErr = text
		}
	} else {
		s.recovered(name, peer)
	}
	s.mu.Unlock()
}

// A successful round in either direction proves the link. The caller
// holds s.mu. Preserve the next periodic pull and any concurrent send.
func (s *upDialScheduler) recovered(name string, peer *upDialPeer) {
	if peer.backoff != 0 {
		s.logf("dial peer=%s recovered", name)
	}
	peer.backoff = 0
	peer.busyDelay = 0
	peer.lastErr = ""
	peer.retryAt = time.Time{}
	if !peer.txAt.IsZero() {
		peer.txAt = s.now()
	}
}

func (s *upDialScheduler) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.wg.Wait()
		return
	}
	s.closed = true
	for _, peer := range s.peers {
		if peer.cancel != nil {
			peer.cancel()
		}
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *upDialScheduler) hasPeers() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.peers) > 0
}

var newUpDialer = func(root string) (*upDialScheduler, error) {
	logf := func(format string, args ...any) { fmt.Fprintf(os.Stderr, "amq-bridge: "+format+"\n", args...) }
	s := newUpDialScheduler(upDialSchedulerConfig{root: root, dial: runScheduledDialExchange, logf: logf})
	s.mu.Lock()
	listed, _, _ := s.configuredPeers()
	for _, name := range listed {
		s.peers[name] = &upDialPeer{}
	}
	s.mu.Unlock()
	return s, nil
}

// rescan picks up dial records the operator added or re-set while up runs,
// on the owed-mail interval. The dial record is fully hot: a record found
// here dials on the next tick, with the transport the record holds then.
// A peer already scheduled reloads a changed record on its next attempt.
// A confirmed removal retires an idle peer so a later record starts fresh;
// an unreadable listing removes nothing and a running exchange keeps its
// peer and context until it finishes.
func (s *upDialScheduler) rescan() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	setChanged := false
	listed, refused, listedOK := s.configuredPeers()
	present := make(map[string]bool, len(listed)+len(refused))
	for _, name := range listed {
		present[name] = true
	}
	for name, p := range s.peers {
		if !listedOK || present[name] || refused[name] || p.running {
			continue
		}
		delete(s.peers, name)
		delete(s.lastRefusals, name)
		s.logf("dial peer=%s record removed; not dialing", name)
		setChanged = true
	}
	for _, name := range listed {
		if _, ok := s.peers[name]; ok {
			continue
		}
		s.logf("dial peer=%s record added; dialing on the next tick", name)
		s.peers[name] = &upDialPeer{}
		setChanged = true
	}
	if setChanged {
		s.notifyPeersChanged()
	}
}

// recordRefusal and recordRecovery keep tick and rescan on the same raw
// error key. Callers hold s.mu.
func (s *upDialScheduler) recordRefusal(name string, err error) {
	text := err.Error()
	if text != s.lastRefusals[name] {
		s.logf("dial peer=%s config refused; not dialing: %v", name, err)
		s.lastRefusals[name] = text
	}
}

func (s *upDialScheduler) recordRecovery(name string) {
	if s.lastRefusals[name] != "" {
		s.logf("dial peer=%s config recovered", name)
		delete(s.lastRefusals, name)
	}
}

// scanCommands lists pinned peers and loads their dial records without
// creating the user home. A link courier scans its own service map instead.
func (s *upDialScheduler) scanCommands(report func(string, error)) error {
	peers, err := xferv3.ListPeers(s.root)
	if err != nil {
		return err
	}
	for _, peer := range peers {
		name := peer.Host().String()
		_, err := bridge.LoadDialConfig(s.root, name)
		if !errors.Is(err, bridge.ErrDialNotConfigured) {
			report(name, err)
		}
	}
	return nil
}

// configuredPeers separates readable records and per-record refusals. A
// failed listing is not a successful empty listing and confirms no absence.
// Callers hold s.mu.
func (s *upDialScheduler) configuredPeers() ([]string, map[string]bool, bool) {
	var names []string
	refused := make(map[string]bool)
	err := s.scan(func(name string, err error) {
		if err != nil {
			s.recordRefusal(name, err)
			refused[name] = true
			return
		}
		s.recordRecovery(name)
		names = append(names, name)
	})
	if err != nil {
		if text := "dial peers not listed; not dialing: " + err.Error(); text != s.lastPeerErr {
			s.logf("%s", text)
			s.lastPeerErr = text
		}
		return nil, nil, false
	}
	s.lastPeerErr = ""
	return names, refused, true
}

func upDialPeerName(eventPath, root string) string {
	rel, err := filepath.Rel(filepath.Join(root, "bridge", "tx"), eventPath)
	if err != nil {
		return ""
	}
	peer, file, _ := strings.Cut(rel, string(filepath.Separator))
	if file == "" || strings.HasSuffix(file, ".no") || strings.HasSuffix(file, ".tmp") {
		return ""
	}
	if _, err := xferv3.ParseID(file); err != nil {
		return ""
	}
	return peer
}

func runScheduledDialExchange(ctx context.Context, root, peerName string, cfg bridge.DialConfig) error {
	host, err := xferv3.ParseHost(peerName)
	if err != nil {
		return err
	}
	if err := requirePairing(root, host); err != nil {
		return err
	}
	lock, err := acquireExchangeLock(root, peerName)
	if err != nil {
		return err
	}
	defer lock.Close()
	return runDialExchangeContext(ctx, root, peerName, cfg)
}

// dialRecordFingerprint summarizes the parts of a record the dialer acts
// on, so a changed record can log exactly once.
func dialRecordFingerprint(cfg bridge.DialConfig) string {
	return strings.Join([]string{cfg.RemoteRoot, cfg.RemoteBin, cfg.Path, strings.Join(cfg.Argv, "\x00"), cfg.Timeout.String(), cfg.Interval.String()}, "\x00")
}
