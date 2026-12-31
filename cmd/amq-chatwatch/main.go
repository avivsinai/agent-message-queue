// Command amq-chatwatch polls an operator-configured read-only chat command
// and sends short reply notices through AMQ. It owns no chat credentials or
// reply archive. Provider calls and AMQ calls use fixed argv, never a shell.
// Temporary leaf cache timing probe; this draft closes after measurement.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/chatwatch"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/avivsinai/agent-message-queue/internal/zapfence"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func init() {
	zapfence.Register()
}

var version = "dev"
var errRestartRequired = errors.New("configuration change requires a companion restart")

const helpText = `Usage: amq-chatwatch COMMAND [options]

Commands:
  configure --reader-json JSON | @FILE | - [--alert HANDLE]
  add --conv ID [--thread TS] [--since TS] [--from SENDER]
      [--exclude-self SENDER] [--notify HANDLE]
  list [--json]
  remove [--json] ID
  tick [--json]
  run [--no-self-upgrade]
  version

Run these commands from the intended AMQ base or named-session terminal.
The provider owns its login. Its read-only command returns JSON; it is not a
chat API client built into AMQ. The normal poll interval is three minutes.
The companion never autostarts.
`

type cliFlags struct {
	json, noUpgrade                                            bool
	readerJSON, conv, thread, since, from, self, notify, alert string
	watchID                                                    string
}

type commandContext struct {
	client   chatwatch.AMQClient
	selected chatwatch.Route
	registry chatwatch.Registry
}

func main() {
	if err := selfupgrade.RunFromStore(version); err != nil {
		fmt.Fprintf(os.Stderr, "amq-chatwatch: recover installed image: %v\n", err)
		os.Exit(1)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	os.Exit(execute(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func execute(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, _ = io.WriteString(stdout, helpText)
		return 0
	}
	if args[0] == "version" || args[0] == "--version" {
		if len(args) != 1 {
			return printError(stderr, errors.New("version takes no arguments"), 2)
		}
		if _, err := fmt.Fprintln(stdout, version); err != nil {
			return printError(stderr, err, 1)
		}
		return 0
	}
	switch args[0] {
	case "configure", "add", "list", "remove", "tick", "run":
	default:
		return printError(stderr, fmt.Errorf("unknown command %q", args[0]), 2)
	}
	flags, err := parseFlags(args[0], args[1:], stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if (args[0] == "add" && flags.conv == "") || (args[0] == "configure" && flags.readerJSON == "") {
		return printError(stderr, errors.New("required command option is missing"), 2)
	}
	cc, err := discover(ctx)
	if err != nil {
		return printError(stderr, err, 1)
	}
	switch args[0] {
	case "configure":
		return executeConfigure(ctx, cc, stdin, stdout, stderr, flags)
	case "add":
		return executeAdd(ctx, cc, stdout, stderr, flags)
	case "list":
		state, err := cc.registry.Snapshot()
		if err != nil {
			return printError(stderr, err, 1)
		}
		if flags.json {
			return printJSON(stdout, stderr, state)
		}
		return printList(stdout, stderr, state)
	case "remove":
		removed, err := cc.registry.Remove(flags.watchID)
		if err != nil {
			if errors.Is(err, chatwatch.ErrUsage) {
				return printError(stderr, err, 2)
			}
			return printError(stderr, err, 1)
		}
		if !removed {
			return printError(stderr, errors.New("watch not found"), 3)
		}
		if flags.json {
			return printJSON(stdout, stderr, map[string]any{"removed": flags.watchID})
		}
		if _, err := fmt.Fprintf(stdout, "Removed watch %s.\n", flags.watchID); err != nil {
			return printError(stderr, err, 1)
		}
		return 0
	case "tick":
		return executeTick(ctx, cc, stdout, stderr, flags.json)
	case "run":
		if code := executeRun(ctx, cc, stdout, stderr, flags.noUpgrade); code != 0 {
			return code
		}
		return 0
	}
	return 2
}

func parseFlags(command string, args []string, stderr io.Writer) (cliFlags, error) {
	fs := flag.NewFlagSet("amq-chatwatch "+command, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var flags cliFlags
	if command != "run" {
		fs.BoolVar(&flags.json, "json", false, "emit JSON")
	}
	switch command {
	case "configure":
		fs.StringVar(&flags.readerJSON, "reader-json", "", "reader configuration JSON, @file, or - for stdin")
		fs.StringVar(&flags.alert, "alert", "", "AMQ health alert recipient")
	case "add":
		fs.StringVar(&flags.conv, "conv", "", "provider conversation ID")
		fs.StringVar(&flags.thread, "thread", "", "thread timestamp")
		fs.StringVar(&flags.since, "since", "", "initial timestamp boundary")
		fs.StringVar(&flags.from, "from", "", "sender filter, case-insensitive")
		fs.StringVar(&flags.self, "exclude-self", "", "sender to exclude")
		fs.StringVar(&flags.notify, "notify", "user", "AMQ recipient")
	case "run":
		fs.BoolVar(&flags.noUpgrade, "no-self-upgrade", false, "do not apply a newer installed release")
	}
	if err := fs.Parse(args); err != nil {
		return flags, err
	}
	if command == "remove" && fs.NArg() != 1 || command != "remove" && fs.NArg() != 0 {
		return flags, errors.New("unexpected positional arguments")
	}
	if command == "remove" {
		flags.watchID = fs.Arg(0)
	}
	return flags, nil
}

func discover(ctx context.Context) (commandContext, error) {
	client, err := chatwatch.NewAMQClient()
	if err != nil {
		return commandContext{}, err
	}
	selected, err := client.Discover(ctx)
	if err != nil {
		return commandContext{}, err
	}
	registry := chatwatch.Registry{BaseRoot: selected.BaseRoot, BaseRootID: selected.BaseRootID}
	return commandContext{client: client, selected: selected, registry: registry}, nil
}

func executeConfigure(ctx context.Context, cc commandContext, stdin io.Reader, stdout, stderr io.Writer, flags cliFlags) int {
	data, err := readArgument(flags.readerJSON, stdin)
	if err != nil {
		return printError(stderr, err, 2)
	}
	var reader chatwatch.ReaderConfig
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&reader); err != nil {
		return printError(stderr, fmt.Errorf("invalid reader configuration: %w", err), 2)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return printError(stderr, errors.New("reader configuration has trailing JSON"), 2)
	}
	if len(reader.Command) == 0 || reader.Command[0] == "" {
		return printError(stderr, errors.New("reader.command must contain an executable and fixed arguments"), 2)
	}
	archiveHost, err := chatwatch.NormalizeArchiveHost(reader.ArchiveHost)
	if err != nil {
		return printError(stderr, err, 2)
	}
	reader.ArchiveHost = archiveHost
	resolved, err := exec.LookPath(reader.Command[0])
	if err != nil {
		return printError(stderr, fmt.Errorf("reader executable is unavailable: %w", err), 1)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return printError(stderr, fmt.Errorf("resolve reader executable: %w", err), 1)
	}
	reader.Command[0] = resolved
	cfg := chatwatch.Config{Schema: chatwatch.Schema, BaseRoot: cc.selected.BaseRoot, BaseRootID: cc.selected.BaseRootID, Reader: reader}
	existing, existingErr := cc.registry.ReadConfig()
	if existingErr == nil {
		cfg.Alert = existing.Alert
	} else if !errors.Is(existingErr, fs.ErrNotExist) {
		return printError(stderr, existingErr, 1)
	}
	if alert := flags.alert; alert != "" {
		cfg.Alert.Handle = alert
		cfg.Alert.Route = cc.selected
	}
	if cfg.Alert.Handle == "" {
		cfg.Alert.Handle = "user"
	}
	if cfg.Alert.Route.Root == "" {
		cfg.Alert.Route = cc.selected
	}
	if err := cc.client.ValidateRecipient(ctx, cfg.Alert.Route, cfg.Alert.Handle); err != nil {
		return printError(stderr, err, 1)
	}
	if err := cc.client.RegisterSender(ctx, cc.selected); err != nil {
		return printError(stderr, err, 1)
	}
	if err := cc.registry.WriteConfig(cfg); err != nil {
		return printError(stderr, err, 1)
	}
	if _, err := fmt.Fprintln(stderr, "Reader argv is saved locally. Keep credentials in the reader's own profile, not in argv."); err != nil {
		return printError(stderr, err, 1)
	}
	if flags.json {
		return printJSON(stdout, stderr, map[string]any{"configured": true, "base_root": cfg.BaseRoot, "alert": cfg.Alert})
	}
	if _, err := fmt.Fprintf(stdout, "Configured the read-only companion. Notify %s for health alerts.\n", cfg.Alert.Handle); err != nil {
		return printError(stderr, err, 1)
	}
	return 0
}

func readArgument(raw string, stdin io.Reader) ([]byte, error) {
	limit := int64(64 << 10)
	if raw == "" {
		return nil, errors.New("--reader-json is required")
	}
	if raw == "-" {
		data, err := io.ReadAll(io.LimitReader(stdin, limit+1))
		if err != nil || int64(len(data)) > limit {
			return nil, errors.New("reader configuration is too large or unreadable")
		}
		return data, nil
	}
	if strings.HasPrefix(raw, "@") {
		if len(raw) == 1 {
			return nil, errors.New("@file requires a path")
		}
		return fsq.ReadRegularNoFollowBounded(raw[1:], limit)
	}
	if int64(len(raw)) > limit {
		return nil, errors.New("reader configuration is too large")
	}
	return []byte(raw), nil
}

func executeAdd(ctx context.Context, cc commandContext, stdout, stderr io.Writer, flags cliFlags) int {
	spec := chatwatch.WatchSpec{Conversation: flags.conv, ThreadTS: flags.thread, Since: flags.since,
		From: flags.from, ExcludeSelf: flags.self, Notify: flags.notify, Route: cc.selected}
	if err := cc.client.ValidateWatch(ctx, spec); err != nil {
		if errors.Is(err, chatwatch.ErrUsage) {
			return printError(stderr, err, 2)
		}
		return printError(stderr, err, 1)
	}
	if err := cc.client.RegisterSender(ctx, cc.selected); err != nil {
		return printError(stderr, err, 1)
	}
	w, err := cc.registry.Add(spec, time.Now().UTC())
	if err != nil {
		return printError(stderr, err, 1)
	}
	if flags.json {
		return printJSON(stdout, stderr, map[string]any{"registered": true, "watch": w})
	}
	if _, err := fmt.Fprintf(stdout, "Watch %s -> %s at %s.\n", w.ID, w.Notify, w.Conversation); err != nil {
		return printError(stderr, err, 1)
	}
	return 0
}

func printList(stdout, stderr io.Writer, state chatwatch.State) int {
	table := tabwriter.NewWriter(stdout, 0, 8, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "ID\tCONVERSATION\tTARGET\tLAST_TS\tLAST_READ\tSTATUS")
	for _, w := range state.Watches {
		conversation := w.Conversation
		if w.ThreadTS != "" {
			conversation += "/" + w.ThreadTS
		}
		readAt := "-"
		if !w.LastReadAt.IsZero() {
			readAt = w.LastReadAt.Format(time.RFC3339)
		}
		status := "healthy"
		if w.LastError != "" {
			status = w.LastError
		}
		if retry := state.Reads[w.Conversation+"/"+w.ThreadTS]; !retry.NextAt.IsZero() {
			status += "; retry " + retry.NextAt.Format(time.RFC3339)
		}
		target := strings.TrimSuffix(w.Notify+"@"+w.Route.Session, "@")
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n", w.ID, conversation, target, w.LastTS, readAt, status)
	}
	if err := table.Flush(); err != nil {
		return printError(stderr, err, 1)
	}
	return 0
}

func newPoller(cc commandContext, cfg chatwatch.Config) chatwatch.Poller {
	return chatwatch.Poller{Registry: cc.registry, AMQ: cc.client,
		Reader: chatwatch.Reader{Command: cfg.Reader.Command}, ArchiveHost: cfg.Reader.ArchiveHost, Alert: cfg.Alert}
}

func executeTick(ctx context.Context, cc commandContext, stdout, stderr io.Writer, asJSON bool) int {
	cfg, err := cc.registry.ReadConfig()
	if err != nil {
		return printError(stderr, fmt.Errorf("configure the reader first with amq-chatwatch configure: %w", err), 1)
	}
	summary, err := newPoller(cc, cfg).Tick(ctx)
	if err := writeTick(stdout, summary, asJSON); err != nil {
		return printError(stderr, err, 1)
	}
	if errors.Is(err, chatwatch.ErrSignInRequired) {
		return printError(stderr, errors.New("a reader requires sign-in; fix its provider profile and rerun tick"), 6)
	}
	if errors.Is(err, chatwatch.ErrPartialFailure) {
		return printError(stderr, err, 1)
	}
	if err != nil {
		return printError(stderr, err, 1)
	}
	return 0
}

func writeTick(out io.Writer, summary chatwatch.TickSummary, asJSON bool) error {
	if asJSON {
		return writeJSON(out, summary)
	}
	_, err := fmt.Fprintf(out, "Reads: %d; notices: %d; deferred: %d; failures: %d.\n",
		summary.Reads, summary.Notices, summary.Skipped, len(summary.Failures))
	for _, failure := range summary.Failures {
		if failure.Detail != "" {
			_, _ = fmt.Fprintf(out, "%s: %s (%s)\n", failure.Group, failure.Reason, failure.Detail)
		} else {
			_, _ = fmt.Fprintf(out, "%s: %s\n", failure.Group, failure.Reason)
		}
	}
	return err
}

func executeRun(ctx context.Context, cc commandContext, stdout, stderr io.Writer, noUpgrade bool) int {
	cfg, err := cc.registry.ReadConfig()
	if err != nil {
		return printError(stderr, fmt.Errorf("configure the reader first with amq-chatwatch configure: %w", err), 1)
	}
	// Writer lease: hold LOCK_SH on zap-writers.lock for the process lifetime.
	lease, lerr := zapgate.AcquireWriterLease(cc.selected.BaseRoot)
	if lerr != nil {
		return printError(stderr, lerr, 6)
	}
	defer lease.Release()
	err = runLoop(ctx, cc, cfg, stdout, stderr, noUpgrade)
	if errors.Is(err, context.Canceled) {
		return 0
	}
	if errors.Is(err, chatwatch.ErrSignInRequired) {
		return printError(stderr, err, 6)
	}
	if err != nil {
		return printError(stderr, err, 1)
	}
	return 0
}

func printJSON(stdout, stderr io.Writer, value any) int {
	if err := writeJSON(stdout, value); err != nil {
		return printError(stderr, err, 1)
	}
	return 0
}

func writeJSON(out io.Writer, value any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}

func printError(stderr io.Writer, err error, code int) int {
	_, _ = fmt.Fprintf(stderr, "amq-chatwatch: %v\n", err)
	return code
}
