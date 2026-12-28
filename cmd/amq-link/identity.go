//go:build darwin || linux

package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
)

const (
	identityName = linkipc.IdentityName
	identityType = "PRIVATE KEY"
	maxIdentity  = 4 << 10
)

// loadIdentity reads the transport key that the operator supplied. Nothing
// here makes a new key when the present one is missing or refused: a new key
// is another host to every peer.
func loadIdentity(path string) (crypto.PrivKey, peer.ID, error) {
	data, err := linkipc.ReadOwned(filepath.Dir(path), filepath.Base(path), maxIdentity, 0o600)
	if err != nil {
		return nil, "", fmt.Errorf("transport identity: %w", err)
	}
	if data == nil {
		return nil, "", fmt.Errorf("no transport identity at %s; create one with amq-link identity --new", path)
	}
	bad := fmt.Errorf("transport identity %s must be one Ed25519 PKCS #8 key in PEM form", path)
	block, rest := pem.Decode(data)
	if block == nil || block.Type != identityType || len(rest) > 0 {
		return nil, "", bad
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, "", bad
	}
	private, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, "", bad
	}
	key, err := crypto.UnmarshalEd25519PrivateKey(private)
	if err != nil {
		return nil, "", bad
	}
	id, err := peer.IDFromPrivateKey(key)
	return key, id, err
}

// createIdentity writes a new key and refuses to touch an existing file. Only
// the operator's explicit command calls it.
func createIdentity(path string) error {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// A directory that cannot hold an identity gets no key.
	if _, err := linkipc.ReadOwned(filepath.Dir(path), filepath.Base(path), maxIdentity, 0o600); err != nil {
		return fmt.Errorf("create transport identity: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create transport identity: %w", err)
	}
	err = pem.Encode(f, &pem.Block{Type: identityType, Bytes: der})
	return errors.Join(err, f.Sync(), f.Close())
}
