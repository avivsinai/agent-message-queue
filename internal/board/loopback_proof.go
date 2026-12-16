package board

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"net/http"
)

// LoopbackProofPath answers a status identity challenge without the URL token.
const LoopbackProofPath = "/loopback-proof"

// LoopbackProof binds a random challenge to the URL token and to the local
// address the request reached. A listener without the token cannot answer,
// and a relay through the IPv4 listener answers for the wrong address.
func LoopbackProof(token, localAddr, nonce string) string {
	mac := hmac.New(sha256.New, []byte(token))
	_, _ = io.WriteString(mac, "amq-board loopback proof v1\x00"+localAddr+"\x00"+nonce)
	return hex.EncodeToString(mac.Sum(nil))
}

// ServeLoopbackProof answers GET LoopbackProofPath?<64 hex> on the board's
// listeners. Status sends no token, only a fresh random challenge.
func ServeLoopbackProof(w http.ResponseWriter, r *http.Request, token string) {
	local, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	nonce := r.URL.RawQuery
	if r.Method != http.MethodGet || local == nil || len(nonce) != 64 {
		http.NotFound(w, r)
		return
	}
	if _, err := hex.DecodeString(nonce); err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, LoopbackProof(token, local.String(), nonce))
}
