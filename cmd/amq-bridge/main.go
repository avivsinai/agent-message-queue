package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

var version = "dev"

type cliOptions struct {
	cfg      Config
	mode     Mode
	once     bool
	interval time.Duration
}

func main() {
	args := os.Args[1:]
	if isVersionArgument(args) {
		fmt.Println(version)
		return
	}
	if err := runBridge(args); err != nil {
		var exit exitError
		if errors.As(err, &exit) {
			os.Exit(exit.code)
		}
		os.Exit(1)
	}
}

// runBridge routes subcommands and starts the HTTPS rendezvous loop; the
// v3 peer-exchange subcommands and the top-level loop both land here.
func runBridge(args []string) error {
	if len(args) > 0 && args[0] == "identity" {
		if err := runIdentity(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			fmt.Fprintln(os.Stderr, "amq-bridge identity:", err)
			if isUsageError(err) {
				return errExitUsage
			}
			return errExitFailure
		}
		return nil
	}
	if len(args) > 0 && args[0] == "enqueue" {
		if err := runEnqueue(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			fmt.Fprintln(os.Stderr, "amq-bridge enqueue:", err)
			if isUsageError(err) {
				return errExitUsage
			}
			return errExitFailure
		}
		return nil
	}
	if len(args) > 0 && args[0] == "sync" {
		if err := runSync(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			fmt.Fprintln(os.Stderr, "amq-bridge sync:", err)
			if isUsageError(err) {
				return errExitUsage
			}
			return errExitFailure
		}
		return nil
	}
	if len(args) > 0 && args[0] == "up" {
		if err := runUp(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			fmt.Fprintln(os.Stderr, "amq-bridge up:", err)
			if isUsageError(err) {
				return errExitUsage
			}
			return errExitFailure
		}
		return nil
	}
	if len(args) > 0 && args[0] == "status" {
		if err := runStatus(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			fmt.Fprintln(os.Stderr, "amq-bridge status:", err)
			if isUsageError(err) {
				return errExitUsage
			}
			return errExitFailure
		}
		return nil
	}
	if len(args) > 0 && args[0] == "discard" {
		if err := runDiscard(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			fmt.Fprintln(os.Stderr, "amq-bridge discard:", err)
			if isUsageError(err) {
				return errExitUsage
			}
			return errExitFailure
		}
		return nil
	}
	if len(args) > 0 && args[0] == "listen" {
		if err := runListen(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			fmt.Fprintln(os.Stderr, "amq-bridge listen:", err)
			if isUsageError(err) {
				return errExitUsage
			}
			return errExitFailure
		}
		return nil
	}
	if len(args) > 0 && args[0] == "ring" {
		if err := runRing(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			fmt.Fprintln(os.Stderr, "amq-bridge ring:", err)
			if isUsageError(err) {
				return errExitUsage
			}
			return errExitFailure
		}
		return nil
	}
	if len(args) > 0 && args[0] == "peer" {
		if err := runPeer(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			fmt.Fprintln(os.Stderr, "amq-bridge peer:", err)
			if isUsageError(err) {
				return errExitUsage
			}
			return errExitFailure
		}
		return nil
	}
	if len(args) > 0 && args[0] == "trust" {
		if err := runTrust(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			fmt.Fprintln(os.Stderr, "amq-bridge trust:", err)
			if isUsageError(err) {
				return errExitUsage
			}
			return errExitFailure
		}
		return nil
	}
	if len(args) > 0 && args[0] == "apply-file" {
		if err := runApplyFile(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			fmt.Fprintln(os.Stderr, "amq-bridge apply-file:", err)
			if isUsageError(err) {
				return errExitUsage
			}
			return errExitFailure
		}
		return nil
	}
	opts, err := parseFlags(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		fmt.Fprintln(os.Stderr, "amq-bridge:", err)
		return errExitUsage
	}
	// The HTTPS rendezvous loop leaves in the next release; the v3 peer
	// exchange (peer, sync, apply-file) stays.
	fmt.Fprintln(os.Stderr, "the amq-bridge HTTPS rendezvous loop leaves in the next release; use the v3 peer exchange (amq-bridge peer, sync, apply-file) instead")
	courier, err := NewCourier(opts.cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-bridge:", err)
		return errExitUsage
	}
	if opts.interval <= 0 {
		fmt.Fprintln(os.Stderr, "amq-bridge: interval must be positive")
		return errExitUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if opts.once {
		result, runErr := courier.RunOnce(ctx, opts.mode)
		if err := writeRunResult(result); err != nil {
			fmt.Fprintln(os.Stderr, "amq-bridge:", err)
			return errExitFailure
		}
		if runErr != nil {
			fmt.Fprintln(os.Stderr, "amq-bridge:", runErr)
			return errExitFailure
		}
		return nil
	}

	if err := runLoop(ctx, courier, opts.mode, opts.interval); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "amq-bridge:", err)
		return errExitFailure
	}
	return nil
}

var errExitUsage = exitError{code: 2}
var errExitFailure = exitError{code: 1}

type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit %d", e.code) }

func parseFlags(args []string) (cliOptions, error) {
	fs := flag.NewFlagSet("amq-bridge", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", os.Getenv("AM_ROOT"), "local AMQ root")
	rendezvous := fs.String("rendezvous", "", "HTTPS rendezvous base URL")
	sourceHost := fs.String("source-host", "", "authenticated local host alias used on outbound envelopes")
	sourceHandle := fs.String("source-handle", "", "local allowlisted handle whose bridge spool is drained")
	destAlias := fs.String("dest-alias", "", "receiver-owned destination alias host/agent")
	receiveAlias := fs.String("receive-alias", "", "local receive alias host/agent for poll (defaults to --dest-alias)")
	localHost := fs.String("local-host", "", "local host identity; defaults to receive-alias host")
	allowDest := fs.String("allow-dest", "", "comma-separated receiver-owned destination aliases")
	allowSource := fs.String("allow-source-host", "", "inbound source host allowlist (required for poll)")
	spool := fs.String("spool", "", "bridge spool new directory (default: <root>/bridge/outbox/<source-handle>/new)")
	receipts := fs.String("receipt-dir", "", "bridge receipt directory below the AMQ root")
	keyGeneration := fs.String("key-generation", defaultKeyGeneration, "envelope key generation label")
	batch := fs.Int("batch-size", defaultBridgeBatchSize, "maximum envelopes per cycle")
	mode := fs.String("mode", string(ModeBoth), "cycle mode: both, push, or poll")
	once := fs.Bool("once", true, "run one bounded cycle and exit")
	interval := fs.Duration("interval", 30*time.Second, "delay between cycles when --once=false")
	if err := fs.Parse(args); err != nil {
		return cliOptions{}, err
	}
	if fs.NArg() != 0 {
		return cliOptions{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	parsedMode := Mode(strings.TrimSpace(*mode))
	if parsedMode != ModeBoth && parsedMode != ModePush && parsedMode != ModePoll {
		return cliOptions{}, fmt.Errorf("invalid --mode %q; want both, push, or poll", *mode)
	}
	return cliOptions{
		cfg: Config{
			Root:               *root,
			RendezvousURL:      *rendezvous,
			SourceHost:         *sourceHost,
			SourceHandle:       *sourceHandle,
			DestAlias:          strings.TrimSpace(*destAlias),
			ReceiveAlias:       strings.TrimSpace(*receiveAlias),
			LocalHost:          strings.TrimSpace(*localHost),
			AllowedDestAliases: splitCSV(*allowDest),
			AllowedSourceHosts: splitCSV(*allowSource),
			SpoolDir:           *spool,
			ReceiptDir:         *receipts,
			KeyGeneration:      *keyGeneration,
			BatchSize:          *batch,
		},
		mode:     parsedMode,
		once:     *once,
		interval: *interval,
	}, nil
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return strings.Split(raw, ",")
}

func isVersionArgument(args []string) bool {
	return len(args) == 1 && (args[0] == "-v" || args[0] == "--version" || args[0] == "version")
}

func isUsageError(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "unexpected arguments") ||
		strings.Contains(msg, "is required") ||
		strings.Contains(msg, "not allowed with enqueue")
}

func runLoop(ctx context.Context, courier *Courier, mode Mode, interval time.Duration) error {
	for {
		result, err := courier.RunOnce(ctx, mode)
		if writeErr := writeRunResult(result); writeErr != nil {
			return writeErr
		}
		if err != nil {
			return err
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func writeRunResult(result RunResult) error {
	encoder := json.NewEncoder(os.Stdout)
	for _, receipt := range result.Push.Receipts {
		if err := encoder.Encode(receipt); err != nil {
			return err
		}
	}
	for _, receipt := range result.Poll.Receipts {
		if err := encoder.Encode(receipt); err != nil {
			return err
		}
	}
	// Refused transfers and unresolved ledger state are operator-facing
	// diagnostics; emit them after the receipts so a silent
	// PollResult.Refused or a stuck retryable transfer is visible on every
	// run.
	if len(result.Poll.Refused) > 0 {
		if err := encoder.Encode(map[string]any{"refused": result.Poll.Refused}); err != nil {
			return err
		}
	}
	for _, diag := range result.Diagnostics {
		if err := encoder.Encode(diag); err != nil {
			return err
		}
	}
	return nil
}
