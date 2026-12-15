package board

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLoopbackProofBindsListenerAddress(t *testing.T) {
	token := strings.Repeat("a", 32)
	nonce := strings.Repeat("1", 64)
	v6 := (&net.TCPAddr{IP: net.IPv6loopback, Port: 4242}).String()
	v4 := (&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 4242}).String()
	if LoopbackProof(token, v6, nonce) == LoopbackProof(token, v4, nonce) {
		t.Fatal("proof is not bound to the listener address")
	}
	request := httptest.NewRequest(http.MethodGet, LoopbackProofPath+"?"+nonce, nil)
	request = request.WithContext(context.WithValue(request.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv6loopback, Port: 4242}))
	response := httptest.NewRecorder()
	ServeLoopbackProof(response, request, token)
	if response.Code != http.StatusOK || response.Body.String() != LoopbackProof(token, v6, nonce) {
		t.Fatalf("proof response = %d %q", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), token) {
		t.Fatal("proof response contains the token")
	}
}
