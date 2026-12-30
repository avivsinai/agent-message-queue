package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/zapfence"
)

func init() {
	zapfence.Register()
}

var version = "dev"

func main() {
	if err := runBridge(os.Args[1:]); err != nil {
		var exit exitError
		if errors.As(err, &exit) {
			os.Exit(exit.code)
		}
		os.Exit(1)
	}
}

func runBridge(args []string) error {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "missing subcommand:", commandsList())
		return exitError{code: 2}
	}
	switch args[0] {
	case "link":
		return runRetainedCommand("link", func() error { return runLink(args[1:]) })
	case "identity":
		return runRetainedCommand("identity", func() error { return runIdentity(args[1:]) })
	case "trust":
		return runRetainedCommand("trust", func() error { return runTrust(args[1:]) })
	case "apply-file":
		return runRetainedCommand("apply-file", func() error { return runApplyFile(args[1:]) })
	case "listen":
		return runRetainedCommand("listen", func() error { return runListen(args[1:]) })
	case "sync":
		return runRetainedCommand("sync", func() error { return runSync(args[1:]) })
	case "dial":
		return runRetainedCommand("dial", func() error { return runDial(args[1:]) })
	case "enqueue":
		return runRetainedCommand("enqueue", func() error { return runEnqueue(args[1:]) })
	case "put":
		return runRetainedCommand("put", func() error { return runPut(args[1:]) })
	case "peer":
		return runRetainedCommand("peer", func() error { return runPeer(args[1:]) })
	case "up":
		return runRetainedCommand("up", func() error { return runUp(args[1:]) })
	case "status":
		return runRetainedCommand("status", func() error { return runStatus(args[1:]) })
	case "discard":
		return runRetainedCommand("discard", func() error { return runDiscard(args[1:]) })
	case "ring":
		fmt.Fprintln(os.Stderr, "amq-bridge ring was removed. There is no replacement command. The CLI exits with code 2.")
		return exitError{code: 2}
	case "help", "-h", "--help":
		fmt.Println(commandsList())
		fmt.Println("Use link invite and link join for relay pairing, or link setup for interactive pairing. Use link allow to add recipients. Use link add or link remove for a paired host. Use up --link or sync --link to select the link companion.")
		return nil
	case "-v", "-V", "--version", "version":
		fmt.Println(version)
		return nil
	}
	if strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "amq-bridge: the HTTPS rendezvous loop was removed. Use the v3 peer exchange (amq-bridge peer, sync, apply-file). The CLI exits with code 2.")
		return exitError{code: 2}
	}
	fmt.Fprintf(os.Stderr, "unknown subcommand %q: %s\n", args[0], commandsList())
	return exitError{code: 2}
}

type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit %d", e.code) }

func commandsList() string {
	return "identity, link, trust, apply-file, listen, sync, dial, enqueue, put, peer, up, status, discard"
}

func runRetainedCommand(name string, run func() error) error {
	err := run()
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return nil
	}
	var exit exitError
	if errors.As(err, &exit) {
		return err
	}
	fmt.Fprintf(os.Stderr, "amq-bridge %s: %v\n", name, err)
	if exitcode.GetExitCode(err) == exitcode.ExitActionRequired {
		return exitError{code: 6}
	}
	var command commandError
	if errors.As(err, &command) {
		return exitError{code: command.code}
	}
	if errors.Is(err, errExchangeBusy) {
		return exitError{code: 1}
	}
	if strings.Contains(err.Error(), "unexpected arguments") || strings.Contains(err.Error(), "is required") || strings.Contains(err.Error(), "not allowed with enqueue") || strings.Contains(err.Error(), "not pinned") || strings.Contains(err.Error(), "local handle") {
		return exitError{code: 2}
	}
	return exitError{code: 1}
}
