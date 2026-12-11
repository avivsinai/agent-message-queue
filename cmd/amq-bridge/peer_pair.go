package main

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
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
	if *remoteRoot != "" || *remoteBin != "" || fs.NArg() > 0 {
		if *remoteRoot == "" || *remoteBin == "" || fs.NArg() == 0 {
			return usageError("first-time pairing needs --remote-root, --remote-bin, and -- ARGV...")
		}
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
	fmt.Printf("remote host=%s fingerprint=%s\n", host, remoteParsed.Fingerprint())
	fmt.Print("Pin both hosts? [y/N] ")
	answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return fmt.Errorf("read pairing confirmation: %w", err)
	}
	if answer = strings.TrimSpace(answer); answer != "y" && answer != "Y" {
		return fmt.Errorf("pairing cancelled")
	}
	if err := runPeerAdd([]string{"--root", *root, "--from-line", remoteLine, "--allow-in", localAllow, "--confirm-fingerprint", remoteParsed.Fingerprint()}); err != nil {
		return fmt.Errorf("pin local peer: %w", err)
	}
	remoteArgs := []string{"peer", "add", "--root", cfg.RemoteRoot, "--allow-in", remoteAllow,
		"--x25519", hex.EncodeToString(localStatic[:]), "--confirm-fingerprint", localLine.Fingerprint()}
	if _, err := runDialCommand(cfg, remoteArgs, []byte(localRecord+"\n")); err != nil {
		return fmt.Errorf("pin remote peer (local pin remains): %w", err)
	}
	fmt.Printf("paired local=%s remote=%s\n", localHost, host)
	return nil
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

func runDialCommand(cfg bridge.DialConfig, remoteArgs []string, stdin []byte) ([]byte, error) {
	args := append([]string(nil), cfg.Argv[1:]...)
	args = append(args, cfg.RemoteBin)
	args = append(args, remoteArgs...)
	var input io.Reader
	if stdin == nil {
		input = bytes.NewReader(nil)
	} else {
		input = bytes.NewReader(stdin)
	}
	return runBoundedDial(cfg, args, input)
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
