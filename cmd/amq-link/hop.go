//go:build darwin || linux

package main

import (
	"bytes"
	"io"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	pb "github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/pb"
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/util"
)

// The relay's ACL sees peer IDs but neither the reserving connection nor
// the stream carrying a circuit. Observe the first HOP frame under the
// library's read deadline and replay it unchanged for its own validation.
func (h stopHost) SetStreamHandler(id protocol.ID, handle network.StreamHandler) {
	h.Host.SetStreamHandler(id, func(s network.Stream) {
		handle(&hopStream{Stream: s, members: h.members})
	})
}

type hopStream struct {
	network.Stream
	members  *relayMembers
	reader   io.Reader
	response *bytes.Buffer
}

func (s *hopStream) Read(p []byte) (int, error) {
	if s.reader == nil {
		var frame bytes.Buffer
		rd := util.NewDelimitedReader(io.TeeReader(s.Stream, &frame), 4096)
		defer rd.Close()
		var msg pb.HopMessage
		if err := rd.ReadMsg(&msg); err != nil {
			return 0, err
		}
		switch msg.GetType() {
		case pb.HopMessage_RESERVE:
			s.response = new(bytes.Buffer)
		case pb.HopMessage_CONNECT:
			s.members.track(s.Stream, peer.ID(msg.GetPeer().GetId()))
		}
		s.reader = io.MultiReader(&frame, s.Stream)
	}
	return s.reader.Read(p)
}

// A reservation is usable only when the relay accepts it. The delimited
// writer can send the length and the body in separate writes.
func (s *hopStream) Write(p []byte) (int, error) {
	if s.response != nil {
		s.response.Write(p)
		rd := util.NewDelimitedReader(bytes.NewReader(s.response.Bytes()), 4096)
		defer rd.Close()
		var msg pb.HopMessage
		if rd.ReadMsg(&msg) == nil {
			s.response = nil
			if msg.GetStatus() == pb.Status_OK {
				s.members.reserve(s.Conn())
			}
		}
	}
	return s.Stream.Write(p)
}

func (s *hopStream) Close() error {
	s.members.end(s.Stream)
	return s.Stream.Close()
}

func (s *hopStream) Reset() error {
	s.members.end(s.Stream)
	return s.Stream.Reset()
}

func (m *relayMembers) reserve(conn network.Conn) {
	m.mu.Lock()
	if conn.IsClosed() {
		m.mu.Unlock()
		return
	}
	if m.reserved == nil {
		m.reserved = make(map[peer.ID]network.Conn)
	}
	m.reserved[conn.RemotePeer()] = conn
	cb := m.onChange
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func (m *relayMembers) track(s network.Stream, dest peer.ID) {
	m.mu.Lock()
	if m.circuits == nil {
		m.circuits = make(map[network.Stream][2]peer.ID)
	}
	m.circuits[s] = [2]peer.ID{s.Conn().RemotePeer(), dest}
	cb := m.onChange
	m.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func (m *relayMembers) end(s network.Stream) {
	m.mu.Lock()
	_, existed := m.circuits[s]
	delete(m.circuits, s)
	cb := m.onChange
	m.mu.Unlock()
	if existed && cb != nil {
		cb()
	}
}

func (m *relayMembers) reservation(id peer.ID) network.Conn {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.reserved[id]
}
