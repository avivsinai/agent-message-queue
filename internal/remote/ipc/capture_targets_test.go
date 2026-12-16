package ipc

import (
	"net"
	"sync"
	"testing"
	"time"
)

func captureTestRequest(target, instance, native string) PromptRequest {
	return PromptRequest{TargetID: target, Instance: instance, NativeSession: native}
}

func captureTestConnections(t *testing.T, server *Server, requests ...PromptRequest) (map[string]net.Conn, map[string]net.Conn) {
	t.Helper()
	connections, peers := map[string]net.Conn{}, map[string]net.Conn{}
	for _, req := range requests {
		conn, peer := net.Pipe()
		if !server.confirmCaptureConnection(conn, req) {
			t.Fatalf("consent refused for %+v", req)
		}
		connections[req.TargetID] = conn
		peers[req.TargetID] = peer
	}
	t.Cleanup(func() {
		for _, conn := range peers {
			_ = conn.Close()
		}
		for _, conn := range connections {
			_ = conn.Close()
		}
	})
	return connections, peers
}

// #2585 review: a later probe must retain its target's generation.
func TestCaptureProbeFromAnotherTargetDoesNotRevokeConnections(t *testing.T) {
	server := &Server{}
	first := captureTestRequest("target-a", "one", "native-a")
	second := captureTestRequest("target-b", "two", "native-b")
	connections, _ := captureTestConnections(t, server, first, second)
	again, againPeer := net.Pipe()
	t.Cleanup(func() { _ = again.Close(); _ = againPeer.Close() })
	if !server.confirmCaptureConnection(again, first) {
		t.Fatal("later probe for the first target was refused")
	}
	if !server.captureConsented(again, first) {
		t.Fatal("another target changed the first target's connection generation")
	}
	server.captureConnMu.Lock()
	defer server.captureConnMu.Unlock()
	if len(server.captureConns) != 3 || server.captureConns[connections[first.TargetID]].key != captureRequestKey(first) ||
		server.captureConns[connections[second.TargetID]].key != captureRequestKey(second) || server.captureConns[again].key != captureRequestKey(first) {
		t.Fatalf("one target's consent displaced another: %#v", server.captureConns)
	}
}

// kqo2: one stalled target must not delay another target's content save.
func TestCaptureContentStallDoesNotDelayAnotherTarget(t *testing.T) {
	server := &Server{}
	saved := make(chan PromptRequest, 1)
	server.SetPromptHandler(func(req PromptRequest) PromptReply {
		if !req.CaptureProbe {
			saved <- req
		}
		return PromptReply{Capture: req.CaptureProbe, CaptureStatus: "captured"}
	})
	first := captureTestRequest("target-a", "one", "native-a")
	second := captureTestRequest("target-b", "two", "native-b")
	firstWaiting := make(chan struct{})
	firstDone := make(chan struct{})
	firstConn, firstPeer := net.Pipe()
	stalledConn := &captureStalledConn{Conn: firstConn, waiting: firstWaiting}
	if !server.confirmCaptureConnection(stalledConn, first) {
		t.Fatal("first target was refused")
	}
	t.Cleanup(func() { _ = stalledConn.Close(); _ = firstPeer.Close() })
	connections, peers := captureTestConnections(t, server, second)
	first.CaptureProbe = false
	go func() {
		defer close(firstDone)
		server.handleCaptureContent(stalledConn, first)
	}()
	defer func() {
		_ = firstPeer.Close()
		select {
		case <-firstDone:
		case <-time.After(time.Second):
			t.Error("stalled target did not stop after its connection closed")
		}
	}()
	select {
	case <-firstWaiting:
	case <-time.After(time.Second):
		t.Fatal("first target did not reach its content wait")
	}

	second.CaptureProbe = false
	second.Words = "saved independently"
	second.EventID = "event-b"
	second.ObservedAt = "2026-01-02T03:04:05Z"
	second.SourceBodySHA256 = "digest"
	data, err := promptFrame(second)
	if err != nil {
		t.Fatal(err)
	}
	secondConn := connections[second.TargetID]
	if err := secondConn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	go server.handleCaptureContent(secondConn, second)
	writeSecond := make(chan error, 1)
	go func() {
		_, err := peers[second.TargetID].Write(append(data, '\n'))
		writeSecond <- err
	}()
	defer func() { _ = peers[second.TargetID].Close() }()
	select {
	case got := <-saved:
		if got.TargetID != second.TargetID || got.Words != second.Words {
			t.Fatalf("saved content = %+v, want target B", got)
		}
	case <-time.After(time.Second):
		t.Fatal("second target was delayed by the first target's stalled content")
	}
	if err := <-writeSecond; err != nil {
		t.Fatal(err)
	}
}

// captureStalledConn reports the actual content-read barrier without a
// production hook or a timing assumption. Its peer remains open, so the
// stalled capture stays in readRecordLimit until the test closes it.
type captureStalledConn struct {
	net.Conn
	waiting chan struct{}
	once    sync.Once
}

func (c *captureStalledConn) Read(p []byte) (int, error) {
	c.once.Do(func() { close(c.waiting) })
	return c.Conn.Read(p)
}

func TestCaptureBindingChangeRevokesOnlySameTarget(t *testing.T) {
	for _, tc := range []struct {
		name       string
		newSession string
	}{
		{name: "new_instance", newSession: "native-a"},
		{name: "new_native_session", newSession: "native-new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &Server{}
			first := captureTestRequest("target-a", "one", "native-a")
			other := captureTestRequest("target-b", "other", "native-b")
			connections, _ := captureTestConnections(t, server, first, other)
			old := connections[first.TargetID]
			changed := captureTestRequest(first.TargetID, "two", tc.newSession)
			newConn, newPeer := net.Pipe()
			t.Cleanup(func() { _ = newConn.Close(); _ = newPeer.Close() })
			if !server.confirmCaptureConnection(newConn, changed) {
				t.Fatal("changed binding was refused")
			}
			server.captureConnMu.Lock()
			defer server.captureConnMu.Unlock()
			if _, ok := server.captureConns[old]; ok {
				t.Fatal("old connection for the same target survived a binding change")
			}
			if _, ok := server.captureConns[connections[other.TargetID]]; !ok {
				t.Fatal("another target lost its connection")
			}
			if _, ok := server.captureConns[newConn]; !ok {
				t.Fatal("new same-target connection is not consented")
			}
		})
	}
}
