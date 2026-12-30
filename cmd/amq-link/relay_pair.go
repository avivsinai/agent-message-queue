//go:build darwin || linux

package main

import (
	"context"
	"io"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/protocol"
)

const (
	inviteProtocol protocol.ID = "/amq/link/invite/1.0.0"
	joinProtocol   protocol.ID = "/amq/link/join/1.0.0"
	pairWithin                 = 30 * time.Second
)

// invite holds one outbound stream from the issuer until the matching
// disposable key arrives. No circuit reservation or queue data is involved.
func (s *relayServer) invite(stream network.Stream) {
	defer func() { _ = stream.Close() }()
	_ = stream.SetDeadline(time.Now().Add(openLimit))
	if !s.members.issuer(stream.Conn().RemotePeer()) {
		return
	}
	id, err := readTransport(stream)
	if err != nil || id == s.node.id {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), linkipc.PairLifetime)
	defer cancel()
	p := &rendezvous{conn: stream.Conn(), ctx: ctx, cancel: cancel, joined: make(chan network.Stream)}
	if !s.members.register(id, p) {
		return
	}
	defer func() {
		s.members.mu.Lock()
		delete(s.members.pending, id)
		s.members.mu.Unlock()
	}()
	if _, err := stream.Write([]byte{1}); err != nil {
		return
	}
	select {
	case <-ctx.Done():
		return
	case guest := <-p.joined:
		defer func() { _ = guest.Close() }()
		end := time.Now().Add(pairWithin)
		_ = stream.SetDeadline(end)
		_ = guest.SetDeadline(end)
		_ = pump(ctx, pairSide(stream), pairSide(guest))
	}
}

// Each direction has room for one TLS handshake and a pair of small frames.
func pairSide(s network.Stream) side {
	r := remoteSide{s}
	return limitedSide{r, io.LimitReader(r, 64<<10)}
}

type limitedSide struct {
	remoteSide
	read io.Reader
}

func (s limitedSide) Read(b []byte) (int, error) { return s.read.Read(b) }

func (s *relayServer) join(stream network.Stream) {
	if p := s.members.take(stream.Conn().RemotePeer()); p != nil {
		select {
		case p.joined <- stream:
			return // The invite handler owns both streams.
		case <-p.ctx.Done():
		}
	}
	_ = stream.Reset()
}
