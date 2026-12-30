package main

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"os"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func runPeer(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("peer subcommand is required (add, list, show, remove, line, pair)")
	}
	switch args[0] {
	case "add":
		return runPeerAdd(args[1:])
	case "list":
		return runPeerList(args[1:])
	case "show":
		return runPeerShow(args[1:])
	case "remove":
		return runPeerRemove(args[1:])
	case "line":
		return runPeerLine(args[1:])
	case "pair":
		return runPeerPair(args[1:])
	default:
		return fmt.Errorf("unknown peer subcommand %q", args[0])
	}
}

func runPeerAdd(args []string) error {
	pin, err := parsePeerAdd(args)
	if err != nil {
		return err
	}
	admission, gateErr := zapgate.Admit(pin.root)
	if gateErr != nil {
		return gateErr
	}
	defer admission.Release()
	if err := xferv3.WithPairingWrite(pin.root, pin.peer.Host(), pin.store); err != nil {
		return err
	}
	pin.print()
	return nil
}

// peerPin is one confirmed pairing that peer add stores.
type peerPin struct {
	root        string
	peer        xferv3.Peer
	generation  string
	signingKey  ed25519.PublicKey
	replace     bool
	allowIn     string
	fingerprint string
}

func parsePeerAdd(args []string) (peerPin, error) {
	fs := flag.NewFlagSet("amq-bridge peer add", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", os.Getenv(sessionpin.EnvRoot), "local AMQ root")
	allowIn := fs.String("allow-in", "", "comma-separated local handles that this peer may deliver to")
	x25519 := fs.String("x25519", "", "peer's 64-character lowercase X25519 public hex")
	from := fs.String("from", "", "file holding the peer's identity public output (default: stdin)")
	fromLine := fs.String("from-line", "", "pairing line from peer line")
	confirm := fs.String("confirm-fingerprint", "", "26-character fingerprint that must match before the pin is written")
	replace := fs.Bool("replace", false, "rotate an existing trusted host")
	if err := fs.Parse(args); err != nil {
		return peerPin{}, err
	}
	if fs.NArg() != 0 {
		return peerPin{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*root) == "" {
		return peerPin{}, fmt.Errorf("bridge root is required")
	}
	var (
		data     []byte
		xPublic  [32]byte
		lineFP   string
		lineHost string
	)
	if strings.TrimSpace(*fromLine) != "" {
		parsed, err := xferv3.ParseLine(*fromLine)
		if err != nil {
			return peerPin{}, err
		}
		data = []byte(parsed.Record)
		xPublic = parsed.X25519
		lineFP = parsed.Fingerprint()
		lineHost = parsed.Host.String()
	} else {
		var err error
		data, err = readTrustInput(*from, nil)
		if err != nil {
			return peerPin{}, err
		}
		raw, err := hex.DecodeString(*x25519)
		if err != nil || len(raw) != 32 || *x25519 != hex.EncodeToString(raw) {
			return peerPin{}, fmt.Errorf("--x25519 must be 64 lowercase hex characters")
		}
		copy(xPublic[:], raw)
	}
	recordHost, generation, pub, err := bridge.ParsePublicIdentity(data)
	if err != nil {
		return peerPin{}, err
	}
	if recordHost == "" {
		return peerPin{}, fmt.Errorf("identity record carries no host field")
	}
	host, err := xferv3.ParseHost(recordHost)
	if err != nil {
		return peerPin{}, err
	}
	if lineFP == "" {
		encoded, encErr := xferv3.FormatLine(host, strings.TrimSpace(string(data)), "", xPublic)
		if encErr != nil {
			return peerPin{}, encErr
		}
		parsed, parseErr := xferv3.ParseLine(encoded)
		if parseErr != nil {
			return peerPin{}, parseErr
		}
		lineFP = parsed.Fingerprint()
	}
	if lineHost != "" && lineHost != recordHost {
		return peerPin{}, fmt.Errorf("line host %s does not match identity host %s", lineHost, recordHost)
	}
	if strings.TrimSpace(*confirm) == "" || *confirm != lineFP {
		return peerPin{}, fmt.Errorf("pin is not written until --confirm-fingerprint matches the line")
	}
	return makePeerPin(*root, host, generation, pub, xPublic, *allowIn, *replace, lineFP)
}

func makePeerPin(root string, host xferv3.Host, generation string, pub ed25519.PublicKey, xPublic [32]byte, allowIn string, replace bool, lineFP string) (peerPin, error) {
	var allow []xferv3.Handle
	if strings.TrimSpace(allowIn) != "" {
		for _, name := range strings.Split(allowIn, ",") {
			handle, err := xferv3.ParseHandle(strings.TrimSpace(name))
			if err != nil {
				return peerPin{}, err
			}
			allow = append(allow, handle)
		}
	}
	peer, err := xferv3.NewPeer(host, allow, xPublic)
	if err != nil {
		return peerPin{}, err
	}
	return peerPin{
		root: root, peer: peer, generation: generation, signingKey: pub,
		replace: replace, allowIn: allowIn, fingerprint: lineFP,
	}, nil
}

// store writes both halves of the pairing, or restores the first when the
// second fails. The caller holds root admission and the pairing lock.
func (p peerPin) store() error {
	host := p.peer.Host().String()
	trustPath := bridge.TrustedPath(p.root, host)
	oldTrust, oldErr := os.ReadFile(trustPath)
	_, peerErr := xferv3.LoadPeer(p.root, p.peer.Host())
	write := bridge.WriteTrusted
	if p.replace {
		write = bridge.ReplaceTrusted
	}
	if err := write(p.root, host, p.signingKey, p.generation); err != nil {
		return err
	}
	if err := xferv3.StorePeer(p.root, p.peer); err != nil {
		if len(oldTrust) > 0 {
			_ = os.WriteFile(trustPath, oldTrust, 0o600)
		} else if errors.Is(oldErr, os.ErrNotExist) {
			_ = bridge.DeleteTrusted(p.root, host)
		}
		// The record can be in place although its write reported a failure.
		if errors.Is(peerErr, xferv3.ErrNoPeer) {
			_ = xferv3.RemovePeer(p.root, p.peer.Host())
		}
		return err
	}
	return nil
}

func (p peerPin) print() {
	fmt.Printf("peer host=%s allow_in=%s fingerprint=%s\n", p.peer.Host(), p.allowIn, p.fingerprint)
}

func runPeerList(args []string) error {
	fs := flag.NewFlagSet("amq-bridge peer list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", os.Getenv(sessionpin.EnvRoot), "local AMQ root")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*root) == "" {
		return fmt.Errorf("bridge root is required")
	}
	peers, err := xferv3.ListPeers(*root)
	if err != nil {
		return err
	}
	for _, listed := range peers {
		var (
			peer       xferv3.Peer
			trusted    []byte
			generation string
		)
		err := xferv3.WithPairingRead(*root, listed.Host(), func() (err error) {
			if peer, err = xferv3.LoadPeer(*root, listed.Host()); err != nil {
				return err
			}
			// The trusted record is the signing half of the pin: list it next
			// to the peer entry so a rerun can compare complete trust, not just
			// the allow list and x25519. A peer file without its trusted record
			// prints empty fields and never matches.
			trusted, generation, err = bridge.LoadTrusted(*root, listed.Host().String())
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		})
		if errors.Is(err, xferv3.ErrNoPeer) {
			continue // Removed after the list was read.
		}
		if err != nil {
			return err
		}
		allow := make([]string, 0, len(peer.AllowIn()))
		for _, handle := range peer.AllowIn() {
			allow = append(allow, handle.String())
		}
		xPublic := peer.X25519Public()
		fmt.Printf("host=%s allow_in=%s x25519=%s trusted=%x generation=%s\n", peer.Host().String(), strings.Join(allow, ","), hex.EncodeToString(xPublic[:]), trusted, generation)
	}
	return nil
}

// runPeerShow prints one host's complete stored pin state. Unlike peer
// list, it sees both halves: a trusted record with no peer file (or the
// reverse) reports partial=trusted or partial=peer and never a matchable
// entry, so pairing cannot mistake a half pin for no pin. Read failures
// other than a missing file propagate.
func runPeerShow(args []string) error {
	fs := flag.NewFlagSet("amq-bridge peer show", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", os.Getenv(sessionpin.EnvRoot), "local AMQ root")
	hostFlag := fs.String("host", "", "peer host to inspect")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*root) == "" {
		return fmt.Errorf("bridge root is required")
	}
	host, err := xferv3.ParseHost(*hostFlag)
	if err != nil {
		return err
	}
	state, err := loadPinState(*root, host)
	if err != nil {
		return err
	}
	if state == nil {
		fmt.Println("host=none")
		return nil
	}
	if state.partial {
		fmt.Printf("host=%s partial=%s\n", host, state.keepHalf)
		return nil
	}
	allow := make([]string, 0, len(state.peer.AllowIn()))
	for _, handle := range state.peer.AllowIn() {
		allow = append(allow, handle.String())
	}
	xPublic := state.peer.X25519Public()
	fmt.Printf("host=%s allow_in=%s x25519=%s trusted=%x generation=%s\n", host, strings.Join(allow, ","), hex.EncodeToString(xPublic[:]), state.trusted, state.generation)
	return nil
}

func runPeerRemove(args []string) error {
	fs := flag.NewFlagSet("amq-bridge peer remove", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", os.Getenv(sessionpin.EnvRoot), "local AMQ root")
	hostFlag := fs.String("host", "", "peer host to remove")
	confirmHost := fs.String("confirm-host", "", "must match --host before the pin is deleted")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*root) == "" {
		return fmt.Errorf("bridge root is required")
	}
	host, err := xferv3.ParseHost(*hostFlag)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*confirmHost) == "" || *confirmHost != host.String() {
		return fmt.Errorf("pin is not removed until --confirm-host matches --host")
	}
	admission, gateErr := zapgate.Admit(*root)
	if gateErr != nil {
		return gateErr
	}
	defer admission.Release()
	// A host with no pairing has nothing to remove and gets no lock file. An
	// unreadable half is still removed.
	if state, err := loadPinState(*root, host); err != nil || state != nil {
		if err := xferv3.WithPairingWrite(*root, host, func() error { return removePairing(*root, host) }); err != nil {
			return err
		}
	}
	fmt.Printf("removed peer host=%s (v2 trust pin deleted)\n", host.String())
	return nil
}

// removePairing deletes both halves. The caller holds the pairing lock.
func removePairing(root string, host xferv3.Host) error {
	if err := xferv3.RemovePeer(root, host); err != nil && !errors.Is(err, xferv3.ErrNoPeer) {
		return err
	}
	if err := bridge.DeleteTrusted(root, host.String()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func runPeerLine(args []string) error {
	fs := flag.NewFlagSet("amq-bridge peer line", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", os.Getenv(sessionpin.EnvRoot), "local AMQ root")
	ticket := fs.String("ticket", "", "reachability ticket")
	fingerprint := fs.Bool("fingerprint", false, "print only the 26-character fingerprint")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*root) == "" {
		return fmt.Errorf("bridge root is required")
	}
	hostID, _, _, parsed, err := localPairingLine(*root)
	if err != nil {
		return err
	}
	host, err := xferv3.ParseHost(hostID)
	if err != nil {
		return err
	}
	line, err := xferv3.FormatLine(host, parsed.Record, *ticket, parsed.X25519)
	if err != nil {
		return err
	}
	parsed, err = xferv3.ParseLine(line)
	if err != nil {
		return err
	}
	if *fingerprint {
		fmt.Println(parsed.Fingerprint())
		return nil
	}
	fmt.Println(line)
	return nil
}
