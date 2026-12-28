package main

import (
	"context"
	"math/rand/v2"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/link"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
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
	empty := false
	s.scan = func(report func(string, error)) error {
		bindings := p.Bindings(linkipc.Mail)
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
