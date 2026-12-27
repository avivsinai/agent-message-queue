package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func runDial(args []string) error {
	if len(args) == 0 {
		return usageError("dial needs set, show, clear, link or unlink")
	}
	action := args[0]
	if action == "link" || action == "unlink" {
		return runDialLink(action, args[1:])
	}
	fs := flag.NewFlagSet("amq-bridge dial "+action, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", os.Getenv(sessionpin.EnvRoot), "local AMQ root")
	peer := fs.String("peer", "", "pinned peer host")
	remoteRoot := fs.String("remote-root", "", "remote AMQ root")
	remoteBin := fs.String("remote-bin", "", "absolute remote amq-bridge path")
	timeout := fs.Duration("timeout", defaultExchangeTimeout, "exchange timeout")
	interval := fs.Duration("interval", defaultExchangeInterval, "operator exchange interval")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if action == "set" {
		if fs.NArg() == 0 {
			return usageError("dial set needs -- ARGV...")
		}
		if *remoteRoot == "" || *remoteBin == "" {
			return usageError("dial set needs --remote-root and --remote-bin")
		}
	} else if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if strings.TrimSpace(*root) == "" || *peer == "" {
		return usageError("--root and --peer are required")
	}
	host, err := xferv3.ParseHost(*peer)
	if err != nil {
		return err
	}
	if _, err := xferv3.LoadPeer(*root, host); err != nil {
		return fmt.Errorf("dial requires a pinned peer: %w", err)
	}
	switch action {
	case "set":
		cfg, err := bridge.NewDialConfig(*root, *peer, *remoteRoot, *remoteBin, fs.Args(), *timeout, *interval)
		if err != nil {
			return err
		}
		admission, gateErr := zapgate.Admit(*root)
		if gateErr != nil {
			return gateErr
		}
		defer admission.Release()
		if _, err := bridge.SaveDialConfig(cfg); err != nil {
			return err
		}
		fmt.Print(cfg.String())
		return nil
	case "show":
		cfg, err := bridge.LoadDialConfig(*root, *peer)
		if err != nil {
			return err
		}
		fmt.Print(cfg.String())
		return nil
	case "clear":
		admission, gateErr := zapgate.Admit(*root)
		if gateErr != nil {
			return gateErr
		}
		defer admission.Release()
		return bridge.ClearDialConfig(*root, *peer)
	default:
		return usageError("dial needs set, show, clear, link or unlink")
	}
}
