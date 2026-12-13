package xferv3

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapfence"
)

const (
	peersDirName        = "peers"
	maxOfflinePeerBytes = 1 << 20
	txDirName           = "tx"
)

var (
	ErrNoPeer = fmt.Errorf("xferv3: peer file is absent")
	ErrTxDiff = fmt.Errorf("xferv3: tx file has different bytes")
)

type Peer struct {
	host    Host
	allow   []Handle
	xPublic [32]byte
}

type peerFile struct {
	AllowIn []string `json:"allow_in"`
	// Ticket is read and ignored so peer files that carry one still load;
	// it is never written.
	Ticket       string `json:"ticket,omitempty"`
	X25519Public string `json:"x25519_public"`
}

func NewPeer(host Host, allow []Handle, xPublic [32]byte) (Peer, error) {
	if host.s == "" {
		return Peer{}, ErrName
	}
	seen := make(map[Handle]struct{}, len(allow))
	copied := make([]Handle, 0, len(allow))
	for _, handle := range allow {
		if handle.s == "" {
			return Peer{}, ErrName
		}
		if _, ok := seen[handle]; ok {
			return Peer{}, ErrName
		}
		seen[handle] = struct{}{}
		copied = append(copied, handle)
	}
	return Peer{host: host, allow: copied, xPublic: xPublic}, nil
}

func (p Peer) Host() Host             { return p.host }
func (p Peer) X25519Public() [32]byte { return p.xPublic }
func (p Peer) AllowIn() []Handle      { return append([]Handle(nil), p.allow...) }

// LoadPeerFromDeliveryRoot validates a local peer pin without reopening the
// authorized queue through an ambient path. The pin never becomes portable data.
func LoadPeerFromDeliveryRoot(root *fsq.DeliveryRoot, host Host) (Peer, error) {
	if host.s == "" {
		return Peer{}, ErrName
	}
	rel := filepath.Join("bridge", peersDirName, host.s+".json")
	file, _, err := root.OpenRegularNoFollow(rel)
	if err != nil {
		return Peer{}, err
	}
	defer func() { _ = file.Close() }()
	limited := &io.LimitedReader{R: file, N: maxOfflinePeerBytes + 1}
	peer, err := decodePeer(host, limited)
	if err != nil {
		return Peer{}, err
	}
	if limited.N == 0 {
		return Peer{}, fmt.Errorf("%w: peer %s exceeds the offline pin limit", ErrName, host)
	}
	return peer, nil
}

func LoadPeer(root string, host Host) (Peer, error) {
	if host.s == "" {
		return Peer{}, ErrName
	}
	file, _, err := fsq.OpenRegularNoFollowBounded(peerPath(root, host), 0)
	if errors.Is(err, os.ErrNotExist) {
		return Peer{}, ErrNoPeer
	}
	if errors.Is(err, fsq.ErrNotRegularFile) {
		return Peer{}, fmt.Errorf("%w: peer %s is not a regular file", ErrName, host)
	}
	if err != nil {
		return Peer{}, err
	}
	defer func() { _ = file.Close() }()
	return decodePeer(host, file)
}

func decodePeer(host Host, input io.Reader) (Peer, error) {
	dec := json.NewDecoder(input)
	dec.DisallowUnknownFields()
	var wire peerFile
	if err := dec.Decode(&wire); err != nil {
		return Peer{}, fmt.Errorf("%w: peer %s: %v", ErrName, host, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return Peer{}, fmt.Errorf("%w: peer %s has trailing JSON", ErrName, host)
	}
	allow := make([]Handle, 0, len(wire.AllowIn))
	for _, name := range wire.AllowIn {
		handle, err := ParseHandle(name)
		if err != nil {
			return Peer{}, err
		}
		allow = append(allow, handle)
	}
	raw, err := hex.DecodeString(wire.X25519Public)
	if err != nil || len(raw) != 32 || wire.X25519Public != hex.EncodeToString(raw) {
		return Peer{}, fmt.Errorf("%w: peer %s x25519_public", ErrName, host)
	}
	var xPublic [32]byte
	copy(xPublic[:], raw)
	return NewPeer(host, allow, xPublic)
}

func StorePeer(root string, peer Peer) error {
	if peer.host.s == "" {
		return ErrName
	}
	allow := make([]string, 0, len(peer.allow))
	for _, handle := range peer.allow {
		allow = append(allow, handle.s)
	}
	body, err := json.Marshal(peerFile{
		AllowIn:      allow,
		X25519Public: hex.EncodeToString(peer.xPublic[:]),
	})
	if err != nil {
		return err
	}
	body = append(body, '\n')
	release, gateErr := zapfence.Guard(root)
	if gateErr != nil {
		return gateErr
	}
	defer release()
	return commitBytes(root, peer.host.s+".json", body)
}

func RemovePeer(root string, host Host) error {
	if host.s == "" {
		return ErrName
	}
	path := peerPath(root, host)
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ErrNoPeer
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: peer %s is a symlink", ErrName, host)
	}
	release, gateErr := zapfence.Guard(root)
	if gateErr != nil {
		return gateErr
	}
	defer release()
	return os.Remove(path)
}

func ListPeers(root string) ([]Peer, error) {
	dir := filepath.Join(root, "bridge", peersDirName)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var peers []Peer
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		host, err := ParseHost(strings.TrimSuffix(name, ".json"))
		if err != nil {
			return nil, err
		}
		peer, err := LoadPeer(root, host)
		if err != nil {
			return nil, err
		}
		peers = append(peers, peer)
	}
	return peers, nil
}

func peerPath(root string, host Host) string {
	return filepath.Join(root, "bridge", peersDirName, host.s+".json")
}

// commitBytes atomically replaces the peer file name below root.
func commitBytes(root, name string, body []byte) error {
	if name == "" || name != filepath.Base(name) || name == "." || name == ".." {
		return ErrName
	}
	_, err := fsq.WriteStateFile(root, filepath.Join("bridge", peersDirName, name), body, 0o600)
	return err
}
