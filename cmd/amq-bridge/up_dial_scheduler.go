package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
)

const (
	upDialDebounce   = time.Second
	upDialMaxBackoff = 5 * time.Minute
)

type upDialSchedulerConfig struct {
	root     string
	peers    []string
	records  map[string]bridge.DialConfig
	debounce time.Duration
	now      func() time.Time
	load     func(string, string) (bridge.DialConfig, error)
	dial     func(context.Context, string, string, bridge.DialConfig) error
	logf     func(string, ...any)
}

type upDialPeer struct {
	transport  bridge.DialConfig
	timing     bridge.DialConfig
	configBad  bool
	lastErr    string
	changeWarn string
	pullAt     time.Time
	retryAt    time.Time
	txAt       time.Time
	backoff    time.Duration
	running    bool
	cancel     context.CancelFunc
}

type upDialScheduler struct {
	root     string
	peers    map[string]*upDialPeer
	debounce time.Duration
	now      func() time.Time
	load     func(string, string) (bridge.DialConfig, error)
	dial     func(context.Context, string, string, bridge.DialConfig) error
	logf     func(string, ...any)
	mu       sync.Mutex
	closed   bool
	wg       sync.WaitGroup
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
	s := &upDialScheduler{root: cfg.root, peers: map[string]*upDialPeer{}, debounce: cfg.debounce, now: cfg.now, load: cfg.load, dial: cfg.dial, logf: cfg.logf}
	for _, peer := range cfg.peers {
		transport, ok := cfg.records[peer]
		if !ok {
			var err error
			transport, err = cfg.load(cfg.root, peer)
			if err != nil {
				continue
			}
		}
		s.peers[peer] = &upDialPeer{transport: transport, timing: transport}
	}
	return s
}

func (s *upDialScheduler) txChanged(name string) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if peer := s.peers[name]; peer != nil && peer.txAt.IsZero() {
		peer.txAt = now.Add(s.debounce)
	}
}

func (s *upDialScheduler) tick(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	for name, peer := range s.peers {
		if peer.running || now.Before(peer.retryAt) {
			continue
		}
		txDue := !peer.txAt.IsZero() && !now.Before(peer.txAt)
		retryDue := !peer.retryAt.IsZero() && !now.Before(peer.retryAt)
		pullDue := !now.Before(peer.pullAt)
		if !txDue && !retryDue && !pullDue {
			continue
		}
		latest, err := s.load(s.root, name)
		if errors.Is(err, bridge.ErrDialNotConfigured) {
			// A cleared record means the operator no longer wants this
			// peer dialed; the pinned argv must not outlive it.
			s.logf("dial peer=%s record cleared; not dialing", name)
			delete(s.peers, name)
			continue
		}
		configBad := err != nil
		cfg := peer.transport
		if err == nil {
			peer.timing.Timeout, peer.timing.Interval = latest.Timeout, latest.Interval
			if changed := transportChange(peer.transport, latest); changed != "" && peer.changeWarn != changed {
				s.logf("dial peer=%s config changed; restart amq-bridge up to apply: %s", name, changed)
				peer.changeWarn = changed
			}
		} else if !peer.configBad {
			s.logf("dial peer=%s config refused; keeping last good timing: %v", name, err)
		}
		if configBad != peer.configBad {
			if !configBad {
				s.logf("dial peer=%s config recovered", name)
			}
			peer.configBad = configBad
		}
		cfg.Timeout, cfg.Interval = peer.timing.Timeout, peer.timing.Interval
		peer.txAt = time.Time{}
		peer.pullAt = now.Add(cfg.Interval)
		peer.running = true
		ctx, cancel := context.WithCancel(context.Background())
		peer.cancel = cancel
		s.wg.Add(1)
		go s.run(ctx, name, peer, cfg)
	}
}

// transportChange names the fields an up restart would have to apply. Timing
// reloads live, so only argv and PATH are transport changes.
func transportChange(pinned, latest bridge.DialConfig) string {
	var changed []string
	if strings.Join(pinned.Argv, " ") != strings.Join(latest.Argv, " ") {
		changed = append(changed, "argv")
	}
	if pinned.Path != latest.Path {
		changed = append(changed, "PATH")
	}
	return strings.Join(changed, ", ")
}

func (s *upDialScheduler) run(ctx context.Context, name string, peer *upDialPeer, cfg bridge.DialConfig) {
	defer s.wg.Done()
	err := s.dial(ctx, cfg.Root, name, cfg)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	now := s.now()
	peer.running, peer.cancel = false, nil
	if err != nil && errors.Is(err, errExchangeBusy) {
		// Another exchange (listen, manual sync, the peer dialing us) holds
		// the per-peer lock. That is not a failure: re-check after one
		// debounce and keep the backoff and the log quiet.
		peer.retryAt = now.Add(s.debounce)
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
		peer.retryAt = now.Add(peer.backoff)
		// One line per state change: first failure of an outage, or the
		// failure changing kind while capped. Not one line per attempt.
		text := err.Error()
		if previous == 0 || text != peer.lastErr {
			s.logf("dial peer=%s failed; next=%s: %v", name, now.Add(peer.backoff).Format(time.RFC3339), err)
			peer.lastErr = text
		}
	} else {
		if peer.backoff != 0 {
			s.logf("dial peer=%s recovered", name)
		}
		peer.backoff = 0
		peer.lastErr = ""
		peer.retryAt = time.Time{}
	}
	s.mu.Unlock()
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
	peers, records := configuredUpDialPeers(root, logf)
	return newUpDialScheduler(upDialSchedulerConfig{root: root, peers: peers, records: records, dial: runScheduledDialExchange, logf: logf}), nil
}

// rescan picks up dial records the operator added or re-set while up runs,
// on the owed-mail interval. argv and PATH stay pinned for existing peers.
func (s *upDialScheduler) rescan() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	names, records := configuredUpDialPeers(s.root, s.logf)
	for _, name := range names {
		if _, ok := s.peers[name]; ok {
			continue
		}
		s.logf("dial peer=%s record added; dialing on the next tick", name)
		s.peers[name] = &upDialPeer{transport: records[name], timing: records[name]}
	}
}

// configuredUpDialPeers reads the pinned peers and their dial records. A
// fault in the dial layer must not stop up: a refused record skips that one
// peer with a log line, and a peer-list failure dials nothing. Both keep up
// serving tx cleanup and status ticks.
func configuredUpDialPeers(root string, logf func(string, ...any)) ([]string, map[string]bridge.DialConfig) {
	peers, err := xferv3.ListPeers(root)
	if err != nil {
		logf("dial peers not listed; not dialing: %v", err)
		return nil, nil
	}
	names := make([]string, 0, len(peers))
	records := map[string]bridge.DialConfig{}
	for _, peer := range peers {
		name := peer.Host().String()
		cfg, err := bridge.LoadDialConfig(root, name)
		if errors.Is(err, bridge.ErrDialNotConfigured) {
			continue
		}
		if err != nil {
			logf("dial peer=%s config refused; not dialing: %v", name, err)
			continue
		}
		names = append(names, name)
		records[name] = cfg
	}
	return names, records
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
	if _, err := xferv3.LoadPeer(root, host); err != nil {
		return err
	}
	lock, err := acquireExchangeLock(root, peerName)
	if err != nil {
		return err
	}
	defer lock.Close()
	return runDialExchangeContext(ctx, root, peerName, cfg)
}
