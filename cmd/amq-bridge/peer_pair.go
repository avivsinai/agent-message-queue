package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"golang.org/x/term"
)

var pairStdinIsTerminal = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

func runPeerPair(args []string) error {
	fs := flag.NewFlagSet("amq-bridge peer pair", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", os.Getenv("AM_ROOT"), "local AMQ root")
	peer := fs.String("dial", "", "peer host in the operator dial record")
	allowIn := fs.String("allow-in", "", "local handles this peer may deliver to")
	remoteAllowIn := fs.String("remote-allow-in", "", "remote handles this host may deliver to")
	remoteRoot := fs.String("remote-root", "", "remote AMQ root for first-time pairing")
	remoteBin := fs.String("remote-bin", "", "absolute remote amq-bridge path for first-time pairing")
	timeout := fs.Duration("timeout", time.Minute, "remote command timeout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*root) == "" || strings.TrimSpace(*peer) == "" || strings.TrimSpace(*allowIn) == "" || strings.TrimSpace(*remoteAllowIn) == "" {
		return usageError("peer pair needs --root, --dial, --allow-in, and --remote-allow-in")
	}
	localAllow, err := canonicalHandles(*allowIn)
	if err != nil {
		return fmt.Errorf("allow-in: %w", err)
	}
	remoteAllow, err := canonicalHandles(*remoteAllowIn)
	if err != nil {
		return fmt.Errorf("remote-allow-in: %w", err)
	}
	if !pairStdinIsTerminal() {
		return fmt.Errorf("peer pair --dial requires a TTY")
	}
	host, err := xferv3.ParseHost(*peer)
	if err != nil {
		return err
	}
	localHost, localRecord, localStatic, localLine, err := localPairingLine(*root)
	if err != nil {
		return err
	}
	timeoutSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "timeout" {
			timeoutSet = true
		}
	})
	var cfg bridge.DialConfig
	firstTime := false
	if *remoteRoot != "" || *remoteBin != "" || fs.NArg() > 0 {
		if *remoteRoot == "" || *remoteBin == "" || fs.NArg() == 0 {
			return usageError("first-time pairing needs --remote-root, --remote-bin, and -- ARGV...")
		}
		firstTime = true
		cfg, err = bridge.NewDialConfig(*root, *peer, *remoteRoot, *remoteBin, fs.Args(), *timeout, time.Second)
	} else {
		if fs.NArg() != 0 {
			return usageError("unexpected transport argv without --remote-root and --remote-bin")
		}
		cfg, err = bridge.LoadDialConfig(*root, *peer)
	}
	if err != nil {
		return err
	}
	if timeoutSet {
		cfg.Timeout = *timeout
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	release, err := acquireExchangeLock(*root, *peer)
	if err != nil {
		return err
	}
	defer release.Close()
	remoteOutput, err := runDialCommand(cfg, []string{"peer", "line", "--root", cfg.RemoteRoot}, nil)
	if err != nil {
		return fmt.Errorf("remote peer line: %w", err)
	}
	remoteLine := strings.TrimSpace(string(remoteOutput))
	remoteParsed, err := xferv3.ParseLine(remoteLine)
	if err != nil {
		return fmt.Errorf("remote peer line: %w", err)
	}
	if remoteParsed.Host != host {
		return fmt.Errorf("remote peer line host %s does not match dial peer %s", remoteParsed.Host, host)
	}
	remoteHost, _, _, err := bridge.ParsePublicIdentity([]byte(remoteParsed.Record))
	if err != nil {
		return err
	}
	if remoteHost != host.String() {
		return fmt.Errorf("remote identity host %s does not match dial peer %s", remoteHost, host)
	}
	fmt.Printf("local host=%s fingerprint=%s\n", localHost, localLine.Fingerprint())
	fmt.Printf("remote host=%s fingerprint=%s (as reported over the dial; to verify independently run `amq-bridge peer line --fingerprint` on the remote host)\n", host, remoteParsed.Fingerprint())

	// P1-2 (a): before any write (and before the confirmation prompt),
	// refuse when either side holds a different pin for the other host,
	// naming the exact per-side remedy.
	remedy := fmt.Sprintf("amq-bridge peer remove --root %s --host %s --confirm-host %s", *root, host, host)
	existingLocal, localPinErr := loadLocalPin(*root, host)
	if localPinErr != nil {
		return localPinErr
	}
	if existingLocal != nil && !localPinMatches(existingLocal, remoteParsed, localAllow) {
		return fmt.Errorf("local peer %s is already pinned with a different identity or allow list; to replace it first run: %s", host, remedy)
	}
	localPinned := existingLocal != nil

	remoteList, err := runDialCommand(cfg, []string{"peer", "list", "--root", cfg.RemoteRoot}, nil)
	if err != nil {
		return fmt.Errorf("remote peer list: %w", err)
	}
	remoteRemedy := fmt.Sprintf("amq-bridge peer remove --root %s --host %s --confirm-host %s", cfg.RemoteRoot, localHost, localHost)
	remotePinned, remotePinMatches, err := parseRemotePin(string(remoteList), localHost, remoteAllow, hex.EncodeToString(localStatic[:]), localRecord, cfg.RemoteRoot)
	if err != nil {
		return err
	}
	if remotePinned && !remotePinMatches {
		return fmt.Errorf("remote peer %s already pins this host with a different identity or allow list; on the remote host first run: %s", localHost, remoteRemedy)
	}

	flushStdinInput()
	fmt.Print("Pin both hosts? [y/N] ")
	answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return fmt.Errorf("read pairing confirmation: %w", err)
	}
	if answer = strings.TrimSpace(answer); answer != "y" && answer != "Y" {
		return fmt.Errorf("pairing cancelled")
	}

	// P1-2 (b): the local step is a no-op when the stored trust, generation,
	// and x25519 equal the remote line, so a rerun after a remote failure
	// reaches the remote step.
	if !localPinned {
		if err := runPeerAdd([]string{"--root", *root, "--from-line", remoteLine, "--allow-in", localAllow, "--confirm-fingerprint", remoteParsed.Fingerprint()}); err != nil {
			return fmt.Errorf("pin local peer: %w", err)
		}
	}
	remotePinArgs := []string{"peer", "add", "--root", cfg.RemoteRoot, "--allow-in", remoteAllow,
		"--x25519", hex.EncodeToString(localStatic[:]), "--confirm-fingerprint", localLine.Fingerprint()}
	if !remotePinned {
		if _, err := runDialCommand(cfg, remotePinArgs, []byte(localRecord+"\n")); err != nil {
			// P1-2 (c): name the remedy instead of "local pin remains".
			return fmt.Errorf("pin remote peer (local pin written; if the remote holds a stale pin, first run %s there, then rerun peer pair): %w", remoteRemedy, err)
		}
	}
	fmt.Printf("paired local=%s remote=%s\n", localHost, host)
	// P1-4: make the next step explicit; pair never saves the dial record.
	// The printed line runs as printed: dial set needs --peer,
	// --remote-root and --remote-bin, and every argument is shell-quoted.
	// A saved-record rerun already has the record, so it prints nothing.
	if firstTime {
		args := []string{"amq-bridge", "dial", "set", "--root", *root, "--peer", host.String(),
			"--remote-root", cfg.RemoteRoot, "--remote-bin", cfg.RemoteBin}
		if cfg.Timeout != 0 {
			args = append(args, "--timeout", cfg.Timeout.String())
		}
		args = append(args, "--")
		args = append(args, cfg.Argv...)
		quoted := make([]string, len(args))
		for i, arg := range args {
			quoted[i] = shellQuoteDialArg(arg)
		}
		fmt.Printf("next: %s\n", strings.Join(quoted, " "))
	}
	return nil
}

// shellQuoteDialArg quotes one argv element for a POSIX shell when it
// contains characters the shell would treat specially.
func shellQuoteDialArg(arg string) string {
	if arg != "" && !strings.ContainsAny(arg, " \t\n\"'`$&|;<>(){}*?[]#~=!\\") {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

// loadLocalPin reads the local pin for host: trusted record and peer store
// entry. A nil result means no pin exists. A one-sided pin (trusted record
// without the peer file, or the reverse) loads as an existing pin that will
// not match the line, so the rerun refuses with the removal remedy instead
// of writing a half pin.
func loadLocalPin(root string, host xferv3.Host) (*pinState, error) {
	trusted, generation, err := bridge.LoadTrusted(root, host.String())
	trustMissing := errors.Is(err, os.ErrNotExist)
	if err != nil && !trustMissing {
		return nil, fmt.Errorf("local trusted pin: %w", err)
	}
	peer, peerErr := xferv3.LoadPeer(root, host)
	peerMissing := errors.Is(peerErr, xferv3.ErrNoPeer)
	if peerErr != nil && !peerMissing {
		return nil, fmt.Errorf("local peer pin: %w", peerErr)
	}
	if trustMissing && peerMissing {
		return nil, nil
	}
	if trustMissing || peerMissing {
		return &pinState{partial: true}, nil
	}
	return &pinState{trusted: trusted, generation: generation, peer: peer}, nil
}

type pinState struct {
	trusted    []byte
	generation string
	peer       xferv3.Peer
	partial    bool
}

// localPinMatches reports whether the stored pin equals the remote line and
// the allow list this run would store.
func localPinMatches(state *pinState, remoteParsed xferv3.Line, allow string) bool {
	if state.partial {
		return false
	}
	_, generation, recordPub, err := bridge.ParsePublicIdentity([]byte(remoteParsed.Record))
	if err != nil {
		return false
	}
	storedAllow := make([]string, 0, len(state.peer.AllowIn()))
	for _, handle := range state.peer.AllowIn() {
		storedAllow = append(storedAllow, handle.String())
	}
	return state.generation == generation &&
		hex.EncodeToString(state.trusted) == hex.EncodeToString(recordPub) &&
		strings.Join(storedAllow, ",") == allow &&
		state.peer.X25519Public() == remoteParsed.X25519
}

// parseRemotePin reads remote `peer list` output for our host. A missing
// line means the remote has no pin for us. A present line matches only when
// the complete stored trust equals this run's record: allow list, x25519,
// trusted signing key, and generation. A peer entry without its trusted
// record (or an older remote that prints no trust fields) never matches, so
// a half-written or stale remote pin refuses with the removal remedy.
func parseRemotePin(output, localHost, allow, x25519Hex, localRecord, remoteRoot string) (present bool, matches bool, err error) {
	_, generation, recordPub, err := bridge.ParsePublicIdentity([]byte(localRecord))
	if err != nil {
		return false, false, err
	}
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimSpace(raw)
		if !strings.HasPrefix(line, "host="+localHost+" ") {
			continue
		}
		fields := map[string]string{}
		for _, field := range strings.Fields(strings.TrimPrefix(line, "host="+localHost+" ")) {
			key, value, found := strings.Cut(field, "=")
			if !found {
				return true, false, fmt.Errorf("remote peer list: unrecognized entry %q", line)
			}
			fields[key] = value
		}
		if _, found := fields["x25519"]; !found {
			// An older remote prints no x25519 for its pins: the skew
			// blocks pairing until the remote is upgraded or the stale
			// pin is removed there.
			return true, false, fmt.Errorf("remote peer list: entry %q has no x25519; upgrade the remote amq-bridge, or run amq-bridge peer remove --root %s --host %s --confirm-host %s on the remote", line, remoteRoot, localHost, localHost)
		}
		return true, fields["allow_in"] == allow &&
			fields["x25519"] == x25519Hex &&
			fields["trusted"] == hex.EncodeToString(recordPub) &&
			fields["generation"] == generation, nil
	}
	return false, false, nil
}

func localPairingLine(root string) (string, string, [32]byte, xferv3.Line, error) {
	hostID, err := bridge.LoadHostID(root)
	if err != nil {
		return "", "", [32]byte{}, xferv3.Line{}, fmt.Errorf("local host identity: %w (run scripts/amq-host-bootstrap.sh)", err)
	}
	host, err := xferv3.ParseHost(hostID)
	if err != nil {
		return "", "", [32]byte{}, xferv3.Line{}, err
	}
	key, err := bridge.LoadIdentity(root)
	if err != nil {
		return "", "", [32]byte{}, xferv3.Line{}, fmt.Errorf("local host identity: %w (run scripts/amq-host-bootstrap.sh)", err)
	}
	static, err := xferv3.StaticFromSeed(key.Private.Seed())
	if err != nil {
		return "", "", [32]byte{}, xferv3.Line{}, err
	}
	record := fmt.Sprintf("host=%s generation=%s public=%x", hostID, key.Generation, key.Public())
	line, err := xferv3.FormatLine(host, record, "", static.Public())
	if err != nil {
		return "", "", [32]byte{}, xferv3.Line{}, err
	}
	parsed, err := xferv3.ParseLine(line)
	if err != nil {
		return "", "", [32]byte{}, xferv3.Line{}, err
	}
	return hostID, record, static.Public(), parsed, nil
}

// runDialCommand runs one remote command during pairing. The child stays in
// the caller's foreground process group so a transport that prompts on the
// terminal reaches the operator; the timeout kills it. Its stdin is never
// the caller's, and the remote output is bounded.
func runDialCommand(cfg bridge.DialConfig, remoteArgs []string, stdin []byte) ([]byte, error) {
	args := append([]string(nil), cfg.Argv[1:]...)
	args = append(args, cfg.RemoteBin)
	args = append(args, remoteArgs...)
	ctx, cancel := context.WithTimeout(context.Background(), cfg.Timeout)
	defer cancel()
	var stdoutBuf boundedOutput
	child, _, _, err := startDialProcess(ctx, cfg, args, bytes.NewReader(stdin), &stdoutBuf, true)
	if err != nil {
		return nil, err
	}
	defer child.finish(nil, nil)
	waitErr := waitDialProcess(ctx, child.cmd, child.kill, child.stderrReader, child.stderrDone)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		if line := child.stderr.String(); line != "" {
			return nil, commandError{code: 4, err: fmt.Errorf("%w: %s", errDialTimeout, line)}
		}
		return nil, commandError{code: 4, err: errDialTimeout}
	}
	if waitErr != nil {
		if line := child.stderr.String(); line != "" {
			waitErr = fmt.Errorf("remote command failed: %s: %w", line, waitErr)
		}
		if mapped, ok := dialChildExitError(waitErr); ok {
			return nil, mapped
		}
		return nil, waitErr
	}
	return stdoutBuf.buf.Bytes(), nil
}

func canonicalHandles(value string) (string, error) {
	parts := strings.Split(value, ",")
	canonical := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		handle, err := xferv3.ParseHandle(strings.TrimSpace(part))
		if err != nil {
			return "", err
		}
		name := handle.String()
		if _, exists := seen[name]; exists {
			return "", fmt.Errorf("duplicate handle %s", name)
		}
		seen[name] = struct{}{}
		canonical = append(canonical, name)
	}
	return strings.Join(canonical, ","), nil
}

type boundedOutput struct {
	buf bytes.Buffer
}

func (w *boundedOutput) Write(p []byte) (int, error) {
	if w.buf.Len()+len(p) > xferv3.MaxRecordBytes*4 {
		return 0, fmt.Errorf("remote command output exceeds %d bytes", xferv3.MaxRecordBytes*4)
	}
	return w.buf.Write(p)
}
