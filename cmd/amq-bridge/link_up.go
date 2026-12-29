package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/link"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// checkLinkCommands names each trusted host that has a saved command but no
// link, so that a change to --link does not silently stop its mail. It only
// warns: the same start follows an unattended upgrade, and the linked hosts
// must stay served. It returns the hosts already named, and reports new ones.
func checkLinkCommands(root string, bindings []linkipc.Binding, previous map[string]bool) (map[string]bool, error) {
	saved, err := bridge.SavedDials(root)
	if err != nil {
		return previous, fmt.Errorf("cannot list saved commands: %w", err)
	}
	linked := make(map[string]bool, len(bindings))
	for _, b := range bindings {
		linked[b.Host] = true
	}
	current := make(map[string]bool)
	var added []error
	for _, dial := range saved {
		if linked[dial.Peer] {
			continue
		}
		host, err := xferv3.ParseHost(dial.Peer)
		if err != nil {
			return previous, err
		}
		_, err = xferv3.LoadPeer(root, host)
		if errors.Is(err, xferv3.ErrNoPeer) {
			continue // A removed peer can leave a saved command behind.
		}
		if err != nil {
			if previous[dial.Peer] {
				current[dial.Peer] = true
			}
			added = append(added, fmt.Errorf("check saved command for %s: %w", dial.Peer, err))
			continue
		}
		current[dial.Peer] = true
		if !previous[dial.Peer] {
			added = append(added, fmt.Errorf("mail to %s waits: it has a saved command but no link, and up --link does not run saved commands. Add the link with amq-bridge link add, use amq-bridge up without --link, or remove a retired command: amq-bridge dial clear --root %s --peer %s",
				dial.Peer, shellQuoteDialArg(dial.Root), dial.Peer))
		}
	}
	return current, errors.Join(added...)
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
	empty := false
	var warned map[string]bool
	var lastCommandError, lastRefreshError string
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
		// Another writer may hold the map. The next scan retries.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err = p.RefreshBindings(ctx)
		cancel()
		if err == nil {
			lastRefreshError = ""
		} else if err.Error() != lastRefreshError {
			lastRefreshError = err.Error()
			s.logf("incoming link exchanges wait: cannot record the queue's new volume number: %v", err)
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
