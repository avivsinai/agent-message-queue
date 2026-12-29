package xferv3

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const pairingLockDirName = "pairing"

// Pairing is one snapshot of both stored halves of a pairing: the trusted
// signing key, and the peer file with the exchange key and the allowed names.
// Use one value for the authorization and for the handshake it belongs to.
type Pairing struct {
	Host       Host
	SigningKey ed25519.PublicKey
	Generation string
	X25519     [32]byte
	AllowIn    []Handle
	// Digest is Line.Digest of the pairing line that `peer line` prints on
	// the peer. The allowed names are a local choice and not part of it.
	Digest [sha256.Size]byte
}

// HalfPairingError refuses a pairing with only one of its two files. It
// unwraps to the error of the missing file.
type HalfPairingError struct {
	Host    Host
	Missing string
	Err     error
}

// Reason names the missing half and the command that repairs it, without a
// path of this computer.
func (e *HalfPairingError) Reason() string {
	return fmt.Sprintf("the pairing with %s has no %s; run amq-bridge peer add --replace --root ROOT --from-line LINE --allow-in HANDLES --confirm-fingerprint FINGERPRINT with the line that amq-bridge peer line prints on %s", e.Host, e.Missing, e.Host)
}

func (e *HalfPairingError) Error() string { return e.Err.Error() + "; " + e.Reason() }
func (e *HalfPairingError) Unwrap() error { return e.Err }

// PairedHosts lists complete local pairings without creating lock files.
func PairedHosts(ctx context.Context, root string) ([]string, error) {
	peers, err := ListPeers(root)
	if err != nil {
		return nil, err
	}
	var hosts []string
	for _, peer := range peers {
		err := WithPairingReadContext(ctx, root, peer.Host(), func() error {
			_, err := readPairing(root, peer.Host())
			return err
		})
		var half *HalfPairingError
		if errors.As(err, &half) {
			continue
		}
		if err != nil {
			return nil, err
		}
		hosts = append(hosts, peer.Host().String())
	}
	return hosts, nil
}

// LoadPairing returns a copy of the complete pairing with host. A pairing
// with no half is ErrNoPeer; one half alone is a *HalfPairingError.
func LoadPairing(root string, host Host) (Pairing, error) {
	var out Pairing
	err := WithPairing(root, host, func(p Pairing) error {
		out = p
		return nil
	})
	return out, err
}

// WithPairing runs fn with the complete pairing while the pairing lock is
// held, so no command changes the pairing before fn returns. fn must not wait
// for the network, take root admission or use this lock again.
func WithPairing(root string, host Host, fn func(Pairing) error) error {
	return WithPairingContext(context.Background(), root, host, fn)
}

// WithPairingContext bounds both lock waits when a caller must pin an
// existing pair, including a pair that predates the lock file.
func WithPairingContext(ctx context.Context, root string, host Host, fn func(Pairing) error) error {
	// A refusal leaves no new file, also in a root without a bridge folder.
	if err := withPairingRead(ctx, root, host, true, func() error {
		_, err := readPairing(root, host)
		return err
	}); err != nil {
		return err
	}
	return WithPairingWriteContext(ctx, root, host, func() error {
		p, err := readPairing(root, host)
		if err != nil {
			return err
		}
		return fn(p)
	})
}

// WithPairingRead runs read, which reads both files of a pairing, while no
// writer is between them. It creates no file. Read can run two times.
func WithPairingRead(root string, host Host, read func() error) error {
	return WithPairingReadContext(context.Background(), root, host, read)
}

// WithPairingReadContext bounds the wait for a read that must not create a lock.
func WithPairingReadContext(ctx context.Context, root string, host Host, read func() error) error {
	return withPairingRead(ctx, root, host, true, read)
}

// WithPinnedPairing reads a pair once under the lock that enrollment
// provisioned. A query cannot create a file or register a stream twice.
func WithPinnedPairing(ctx context.Context, root string, host Host, fn func(Pairing) error) error {
	return withPairingRead(ctx, root, host, false, func() error {
		pair, err := readPairing(root, host)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return fn(pair)
	})
}

func withPairingRead(ctx context.Context, root string, host Host, allowMissingLock bool, read func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if host.s == "" {
		return ErrName
	}
	path := pairingLockPath(root, host)
	file, err := os.Open(path)
	if allowMissingLock && errors.Is(err, os.ErrNotExist) {
		// A writer makes the lock file before its first write and nothing
		// removes it. While it is absent, no writer has started.
		readErr := read()
		if file, err = os.Open(path); errors.Is(err, os.ErrNotExist) {
			return readErr
		}
	}
	if err != nil {
		if !allowMissingLock && errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("missing pairing lock for %s; run amq-bridge link add: %w", host, err)
		}
		return fmt.Errorf("open pairing lock: %w", err)
	}
	defer func() { _ = file.Close() }()
	// A shared lock works on a file that is open only for reading, so a root
	// that this process cannot write stays readable.
	if err := lock.LockSharedContext(ctx, file); err != nil {
		return fmt.Errorf("acquire pairing lock: %w", err)
	}
	defer func() { _ = lock.Unlock(file) }()
	return read()
}

// WithPairingWrite runs write while it holds the lock of the pairing of host
// in root. A writer takes root admission first and holds this lock over both
// files and over its rollback. write must not wait for the network or use this
// lock again. The lock keeps other processes out; it does not make the two
// files one atomic change, so a crash between them leaves a half or mixed
// pairing.
func WithPairingWrite(root string, host Host, write func() error) error {
	return WithPairingWriteContext(context.Background(), root, host, write)
}

// WithPairingWriteContext bounds the wait for the same writer lock.
func WithPairingWriteContext(ctx context.Context, root string, host Host, write func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if host.s == "" {
		return ErrName
	}
	path := pairingLockPath(root, host)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create pairing lock folder: %w", err)
	}
	err := lock.WithExclusiveFileLockUntil(path, func() bool { return ctx.Err() != nil }, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return write()
	})
	if errors.Is(err, lock.ErrStopped) && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func pairingLockPath(root string, host Host) string {
	return filepath.Join(root, "bridge", pairingLockDirName, host.s+".lock")
}

// readPairing reads both files. The caller holds the pairing lock.
func readPairing(root string, host Host) (Pairing, error) {
	peer, peerErr := LoadPeer(root, host)
	if peerErr != nil && !errors.Is(peerErr, ErrNoPeer) {
		return Pairing{}, peerErr
	}
	key, generation, err := bridge.LoadTrusted(root, host.s)
	trustMissing := errors.Is(err, os.ErrNotExist)
	switch {
	case peerErr != nil && trustMissing:
		return Pairing{}, ErrNoPeer
	case peerErr != nil:
		return Pairing{}, &HalfPairingError{Host: host, Missing: "peer file", Err: peerErr}
	case trustMissing:
		return Pairing{}, &HalfPairingError{Host: host, Missing: "trusted signing key", Err: err}
	case err != nil:
		return Pairing{}, err
	}
	line := Line{Host: host, Record: bridge.PublicRecord(host.s, generation, key), X25519: peer.X25519Public()}
	return Pairing{
		Host:       host,
		SigningKey: key,
		Generation: generation,
		X25519:     line.X25519,
		AllowIn:    peer.AllowIn(),
		Digest:     line.Digest(),
	}, nil
}
