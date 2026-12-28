package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/link"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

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
		if err := checkLinkRoot(p); err != nil {
			return bridge.DialConfig{}, err
		}
		b, err := p.Binding(linkipc.Mail, name)
		if err == nil {
			err = checkPeer(b)
		}
		return bridge.DialConfig{Root: root, Peer: name, Timeout: defaultExchangeTimeout, Interval: defaultExchangeInterval}, err
	}
	dial := func(ctx context.Context, _, peer string, cfg bridge.DialConfig) error {
		err := sendLinkMail(ctx, p, peer, time.Now(), cfg.Timeout)
		if errors.Is(err, linkipc.RefusalBusy) {
			return errExchangeBusy
		}
		return err
	}
	s := newUpDialScheduler(upDialSchedulerConfig{root: p.Path, load: load, dial: dial})
	// Two couriers can both hold their own exchange lock while trying
	// to open the other end. Identical retries would keep them in step.
	s.retryDelay = rand.N[time.Duration]
	s.mailWaiting = func(name string) bool { return linkMailWaiting(p.Path, name) }
	empty := false
	s.scan = func(report func(string, error)) error {
		if err := checkLinkRoot(p); err != nil {
			return err
		}
		bindings, err := p.ScanBindings(linkipc.Mail)
		if err != nil && len(bindings) == 0 {
			// The registry reported the cause. A bad map is not an
			// instruction to create another link.
			empty = false
			return nil
		}
		if len(bindings) == 0 && !empty {
			s.logf("%v", movedLink(p, missingLink(p.Path, "HOST")))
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

func checkLinkRoot(p *link.Provider) error {
	err := p.VerifyRoot()
	if errors.Is(err, os.ErrNotExist) {
		return movedLink(p, err)
	}
	return err
}

// A courier may still hold the original root or have just opened its
// new path. Only an absent recorded path for this physical queue can be
// retired without inspecting another queue.
func movedLink(p *link.Provider, cause error) error {
	table, err := linkipc.ReadBindings()
	if err != nil {
		return cause
	}
	for _, b := range table.Bindings(linkipc.Mail) {
		if b.RootID != p.ID {
			continue
		}
		if _, err := os.Lstat(b.Root); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		host, err := xferv3.ParseHost(b.Host)
		if err == nil {
			return fmt.Errorf("link root %q moved or was deleted; run amq-bridge dial unlink --root %s --peer %s, then link the new queue", b.Root, shellQuoteDialArg(b.Root), host)
		}
	}
	return cause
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
	if err := checkLinkRoot(p); err != nil {
		return nil, err
	}
	return zapgate.AcquireWriterLeaseContext(ctx, p.Path)
}
