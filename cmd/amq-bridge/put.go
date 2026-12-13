package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
)

// runPut queues one locally authored message for a pinned remote peer. Unlike
// enqueue, put is also reachable directly, so it authenticates the inherited
// root and sender pins again instead of trusting the core CLI's call site.
func runPut(args []string) error {
	fs := flag.NewFlagSet("amq-bridge put", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", "", "Source queue root")
	destAlias := fs.String("dest-alias", "", "Pinned destination host/agent")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return usageError("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*root) == "" {
		return usageError("--root is required")
	}
	if strings.TrimSpace(*destAlias) == "" {
		return usageError("--dest-alias is required")
	}
	message, err := io.ReadAll(io.LimitReader(os.Stdin, format.MaxMessageSize+1))
	if err != nil {
		return fmt.Errorf("read message from stdin: %w", err)
	}
	if len(message) > format.MaxMessageSize {
		return usageError("message exceeds maximum size")
	}
	dest, err := xferv3.ParseDest(*destAlias)
	if err != nil {
		return err
	}
	if _, err := xferv3.LoadPeer(*root, dest.Host()); err != nil {
		if errors.Is(err, xferv3.ErrNoPeer) {
			return usageError("destination host is not pinned; pin it with amq-bridge peer add")
		}
		return err
	}
	identity, err := fsq.SnapshotDeliveryRoot(*root)
	if err != nil {
		return err
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(*root, identity)
	if err != nil {
		return err
	}
	defer func() { _ = deliveryRoot.Close() }()
	if err := sessionguard.VerifyEnvPinOn(deliveryRoot); err != nil {
		return err
	}
	host, err := bridge.LoadHostID(*root)
	if err != nil {
		return fmt.Errorf("read bridge host-id (run scripts/amq-host-bootstrap.sh): %w", err)
	}
	parsed, err := format.ParseMessage(message)
	if err != nil {
		return fmt.Errorf("parse message: %w", err)
	}
	if _, err := xferv3.ParseHandle(parsed.Header.From); err != nil {
		return usageError("message from must be a valid local handle: %v", err)
	}
	me := strings.TrimSpace(os.Getenv(sessionpin.EnvMe))
	if me != "" && me != parsed.Header.From {
		return usageError("message from %q does not match AM_ME %q", parsed.Header.From, me)
	}
	if parsed.Header.From == "user" {
		if err := ownerproof.GuardWrite(*root, parsed.Header.From); err != nil {
			return commandError{code: exitcode.ExitContextMismatch, err: err}
		}
	}
	if len(parsed.Header.To) != 1 || parsed.Header.To[0] != dest.Alias() {
		return usageError("message to must be exactly --dest-alias %q", dest.Alias())
	}
	return putPinned(bridge.EnqueueConfig{Root: *root, SourceHost: host, SourceHandle: parsed.Header.From}, dest, message)
}
