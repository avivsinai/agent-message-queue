package ipc

import (
	"net"
	"testing"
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

// #2585 review F10: a later probe must retain its target's generation.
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
	server.captureMu.Lock()
	consented := server.captureConsentedLocked(again, first)
	server.captureMu.Unlock()
	if !consented {
		t.Fatal("another target changed the first target's connection generation")
	}
	server.captureConnMu.Lock()
	defer server.captureConnMu.Unlock()
	if len(server.captureConns) != 3 || server.captureConns[connections[first.TargetID]].key != captureRequestKey(first) ||
		server.captureConns[connections[second.TargetID]].key != captureRequestKey(second) || server.captureConns[again].key != captureRequestKey(first) {
		t.Fatalf("one target's consent displaced another: %#v", server.captureConns)
	}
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
