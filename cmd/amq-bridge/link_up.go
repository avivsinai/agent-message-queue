package main

import (
	"context"
	"errors"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/link"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func checkLinks(p *link.Provider) error {
	ctx, cancel := context.WithTimeout(context.Background(), link.Opening)
	defer cancel()
	if len(p.Bindings(linkipc.Mail)) == 0 {
		return errors.New("no linked mail peer in this root; run amq-bridge dial link")
	}
	for _, service := range []linkipc.Service{linkipc.Mail, linkipc.Who} {
		for _, b := range p.Bindings(service) {
			if err := p.Check(ctx, b); err != nil {
				return err
			}
		}
	}
	return nil
}

func newLinkDialer(p *link.Provider) *upDialScheduler {
	// Only the timing and root fields feed the existing scheduler. A link
	// peer need not have a command dial record at all.
	load := func(root, name string) (bridge.DialConfig, error) {
		_, err := p.Binding(linkipc.Mail, name)
		return bridge.DialConfig{Root: root, Peer: name, Timeout: defaultExchangeTimeout, Interval: defaultExchangeInterval}, err
	}
	dial := func(ctx context.Context, _, peer string, cfg bridge.DialConfig) error {
		return sendLinkMail(ctx, p, peer, time.Now(), cfg.Timeout)
	}
	s := newUpDialScheduler(upDialSchedulerConfig{root: p.Path, load: load, dial: dial})
	s.scan = func(report func(string, error)) error {
		for _, b := range p.Bindings(linkipc.Mail) {
			_, err := p.Project(b)
			report(b.Host, err)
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
