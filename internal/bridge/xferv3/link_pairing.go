package xferv3

import (
	"crypto/rand"
	"io"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
)

// StateForPairing uses the authorized snapshot unchanged for the handshake
// and for mail delivery.
func StateForPairing(root string, pairing Pairing) (HostState, error) {
	hostID, err := bridge.LoadHostID(root)
	if err != nil {
		return HostState{}, err
	}
	local, err := ParseHost(hostID)
	if err != nil {
		return HostState{}, err
	}
	key, err := bridge.LoadIdentity(root)
	if err != nil {
		return HostState{}, err
	}
	static, err := StaticFromSeed(key.Private.Seed())
	if err != nil {
		return HostState{}, err
	}
	return HostState{
		Root:     root,
		Local:    local,
		LocalKey: key.Private,
		Static:   static,
		Snap: Snapshot{
			Local:   local,
			Peer:    pairing.Host,
			PeerKey: pairing.SigningKey,
			AllowIn: pairing.AllowIn,
			X25519:  pairing.X25519,
		},
	}, nil
}

// Handshake is the first traffic on an established transport.
func (state HostState) Handshake(rw io.ReadWriter, initiator bool) (*Session, error) {
	if initiator {
		return Dial(rw, state.Static, state.Snap.X25519, rand.Reader)
	}
	return Accept(rw, state.Static, state.Snap.X25519, rand.Reader)
}
