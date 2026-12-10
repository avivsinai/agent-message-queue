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
	transport bridge.DialConfig
	timing    bridge.DialConfig
	configBad bool
	pullAt    time.Time
	retryAt   time.Time
	txAt      time.Time
	backoff   time.Duration
	running   bool
	cancel    context.CancelFunc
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
	if peer := s.peers[name]; peer != nil {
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
		cfg := peer.transport
		latest, err := s.load(s.root, name)
		if err == nil {
			peer.timing.Timeout, peer.timing.Interval = latest.Timeout, latest.Interval
		}
		cfg.Timeout, cfg.Interval = peer.timing.Timeout, peer.timing.Interval
		configBad := err != nil && !errors.Is(err, bridge.ErrDialNotConfigured)
		if configBad && !peer.configBad {
			s.logf("dial peer=%s config refused; keeping last good timing: %v", name, err)
		}
		if configBad != peer.configBad {
			if !configBad {
				s.logf("dial peer=%s config recovered", name)
			}
			peer.configBad = configBad
		}
		peer.txAt = time.Time{}
		peer.pullAt = now.Add(cfg.Interval)
		peer.running = true
		ctx, cancel := context.WithCancel(context.Background())
		peer.cancel = cancel
		s.wg.Add(1)
		go s.run(ctx, name, peer, cfg)
	}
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
		if previous != upDialMaxBackoff {
			s.logf("dial peer=%s failed; next=%s: %v", name, now.Add(peer.backoff).Format(time.RFC3339), err)
		}
	} else {
		if peer.backoff != 0 {
			s.logf("dial peer=%s recovered", name)
		}
		peer.backoff = 0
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

var newUpDialer = func(root string) (*upDialScheduler, error) {
	peers, records, err := configuredUpDialPeers(root)
	if err != nil {
		return nil, err
	}
	return newUpDialScheduler(upDialSchedulerConfig{root: root, peers: peers, records: records, dial: runScheduledDialExchange}), nil
}

func configuredUpDialPeers(root string) ([]string, map[string]bridge.DialConfig, error) {
	peers, err := xferv3.ListPeers(root)
	if err != nil {
		return nil, nil, err
	}
	names := make([]string, 0, len(peers))
	records := map[string]bridge.DialConfig{}
	for _, peer := range peers {
		if cfg, err := bridge.LoadDialConfig(root, peer.Host().String()); err == nil {
			names = append(names, peer.Host().String())
			records[peer.Host().String()] = cfg
		} else if !errors.Is(err, bridge.ErrDialNotConfigured) {
			return nil, nil, err
		}
	}
	return names, records, nil
}

func upDialPeerName(eventPath, root string) string {
	rel, err := filepath.Rel(filepath.Join(root, "bridge", "tx"), eventPath)
	if err != nil {
		return ""
	}
	peer, _, _ := strings.Cut(rel, string(filepath.Separator))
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
