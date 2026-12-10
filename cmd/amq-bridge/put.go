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
	"github.com/avivsinai/agent-message-queue/internal/format"
)

// runPut queues one locally authored message for a pinned remote peer. Unlike
// enqueue, this is the core CLI's companion: the session pin has already
// authorized the payload's source handle, and the root is explicit.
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
	return putPinned(bridge.EnqueueConfig{Root: *root, SourceHost: host, SourceHandle: parsed.Header.From}, dest, message)
}
