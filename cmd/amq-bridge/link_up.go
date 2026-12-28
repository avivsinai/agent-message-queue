package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/link"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// At startup every command-only host needs a repair. Later scans report
// only new ones. An incomplete scan cannot confirm that a host was removed.
func checkLinkCommands(root string, bindings []linkipc.Binding, previous map[string]bool) (map[string]bool, error) {
	hosts, err := bridge.DialConfigHosts(root)
	if err != nil {
		return previous, fmt.Errorf("cannot list saved commands: %w", err)
	}
	if len(hosts) == 0 {
		return nil, nil
	}
	linked := make(map[string]bool, len(bindings))
	for _, b := range bindings {
		linked[b.Host] = true
	}
	current := make(map[string]bool)
	var added []string
	for _, name := range hosts {
		if linked[name] {
			continue
		}
		host, err := xferv3.ParseHost(name)
		if err != nil {
			return previous, err
		}
		_, err = xferv3.LoadPeer(root, host)
		if errors.Is(err, xferv3.ErrNoPeer) {
			continue // A removed peer can leave a saved command behind.
		}
		if err != nil {
			return previous, fmt.Errorf("check saved command for %s: %w", name, err)
		}
		current[name] = true
		if !previous[name] {
			added = append(added, name)
		}
	}
	if len(added) == 0 {
		return current, nil
	}
	return current, fmt.Errorf("up --link cannot dial hosts with only a saved command: %s. Run amq-bridge up without --link, link each host with amq-bridge link add, or remove a retired command with amq-bridge dial clear --root %s --peer HOST", strings.Join(added, ", "), shellQuoteDialArg(root))
}

func newLinkDialer(p *link.Provider) *upDialScheduler {
	// Only the timing and root fields feed the existing scheduler. A link
	// peer need not have a command dial record at all.
	// A scan checks local state only. Do not wait an exchange timeout for a
	// pairing being edited. The next scan retries that peer independently.
	checkPeer := func(b linkipc.Binding) error {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		return p.Check(ctx, b)
	}
	load := func(root, name string) (bridge.DialConfig, error) {
		if err := p.VerifyRoot(); err != nil {
			return bridge.DialConfig{}, err
		}
		b, err := p.Binding(linkipc.Mail, name)
		if err == nil {
			err = checkPeer(b)
		}
		return bridge.DialConfig{Root: root, Peer: name, Timeout: defaultExchangeTimeout, Interval: defaultExchangeInterval}, err
	}
	dial := func(ctx context.Context, _, peer string, cfg bridge.DialConfig) error {
		return sendLinkMail(ctx, p, peer, time.Now(), cfg.Timeout)
	}
	s := newUpDialScheduler(upDialSchedulerConfig{root: p.Path, load: load, dial: dial})
	// Two couriers can both hold their own exchange lock while trying
	// to open the other end. Identical retries would keep them in step.
	s.retryDelay = rand.N[time.Duration]
	s.mailWaiting = func(name string) bool { return linkMailWaiting(p.Path, name) }
	empty := false
	var warned map[string]bool
	var lastCommandError string
	s.scan = func(report func(string, error)) error {
		if err := p.VerifyRoot(); err != nil {
			return err
		}
		bindings, err := p.ScanBindings(linkipc.Mail)
		if err != nil && len(bindings) == 0 {
			// The registry reported the cause. A bad map is not an
			// instruction to create another link.
			empty = false
			return nil
		}
		warned, err = checkLinkCommands(p.Path, bindings, warned)
		if err == nil {
			lastCommandError = ""
		} else if err.Error() != lastCommandError {
			s.logf("%v", err)
			lastCommandError = err.Error()
		}
		if len(bindings) == 0 && !empty {
			s.logf("%v", missingLink(p.Path, "HOST"))
		}
		empty = len(bindings) == 0
		for _, b := range bindings {
			report(b.Host, checkPeer(b))
		}
		return nil
	}
	s.rescan()
	// Both ends pull. Offset the initial pulls so starting both couriers
	// together does not keep each other's per-peer lock busy. A new tx
	// still schedules an earlier exchange.
	for name, peer := range s.peers {
		if p.Host.String() > name {
			peer.pullAt = s.now().Add(defaultExchangeInterval / 2)
		}
	}
	return s
}

// A transfer name is enough to shorten a retry. The round itself
// validates the contents. Do not read every queued payload on each failure.
func linkMailWaiting(root, peer string) bool {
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

func (s *upDialScheduler) receivedMail(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if peer := s.peers[name]; peer != nil && !s.closed {
		s.recovered(name, peer)
	}
}

// Only startup and each individual controller operation need write
// admission. Waiting for a tick or the end of another round must not
// keep a registered queue from pausing.
func linkWriter(p *link.Provider) (*zapgate.WriterLease, error) {
	ctx, cancel := context.WithTimeout(context.Background(), link.Opening)
	defer cancel()
	if err := p.VerifyRoot(); err != nil {
		return nil, err
	}
	return zapgate.AcquireWriterLeaseContext(ctx, p.Path)
}
