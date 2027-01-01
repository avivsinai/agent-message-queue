// Command amq-door gives one AMQ mailbox to a program that can only call a web
// address. It serves five MCP tools over HTTPS, and each tool runs the
// installed amq with fixed arguments. The rules for messages, routes and
// receipts stay in amq.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/zapfence"
)

func init() {
	zapfence.Register()
}

var version = "dev"

const helpText = `Usage: amq-door COMMAND [options]

Commands:
  init --out FILE --origin URL [--relay URL] [--transport ssh|gcloud-iap|local]
       [--target HOST] [--user USER] [--project ID] [--zone ZONE]
       [--tunnel cloudflare|caddy|tailscale|none] [--tunnel-name NAME]
       [--force] [--json]
      Generate a declarative, secret-free edge manifest for door onboarding.
  doctor (--config FILE | --origin URL [--relay URL]) [--json]
      Run read-only health and security checks for a door edge.
  setup --config FILE [--dry-run | --apply] [--json]
      Plan (default) or apply idempotent door, relay, tunnel, client, and peer
      onboarding steps. Fails closed with exit 6 when interactive auth or owner
      approval is required.
  add NAME [--webhook URL] [--token]
      Give the new mailbox NAME one login. Prints the address and a login code
      for one use, or with --token a fixed bearer token. With --webhook the
      door calls that HTTPS address when mail waits.
  remove NAME
      End the login of NAME at once. The mail stays.
  up [--no-self-upgrade]
      Serve the tools until stopped.
  status [--json] [--require-pqc]
      Report local runtime health, observed TLS security, and resource limits.
  version

Run it as the account that owns the queue. The settings are in
~/.amq/door/config.json; see cmd/amq-door/README.md in the AMQ repository.
`

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	os.Exit(execute(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		args = []string{"help"}
	}
	command, args := args[0], args[1:]
	fs := flag.NewFlagSet("amq-door "+command, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fail := func(err error, code int) int {
		_, _ = fmt.Fprintf(stderr, "amq-door: %v\n", err)
		return code
	}
	var webhook string
	var token, noUpgrade, asJSON, requirePQC bool
	var initOpts initOptions
	var doctorCfg, doctorOrigin, doctorRelay string
	var setupCfg string
	var setupDryRun, setupApply bool
	names := 0
	switch command {
	case "help", "--help", "-h":
		_, _ = io.WriteString(stdout, helpText)
		return 0
	case "version", "--version":
		_, _ = fmt.Fprintln(stdout, version)
		return 0
	case "init":
		fs.StringVar(&initOpts.Out, "out", "", "path to write the declarative edge manifest JSON")
		fs.StringVar(&initOpts.Origin, "origin", "", "public HTTPS origin for amq-door (e.g. https://door.example.com)")
		fs.StringVar(&initOpts.RelayOrigin, "relay", "", "optional public HTTPS origin for amq-link relay")
		fs.StringVar(&initOpts.Transport, "transport", "", "transport kind: ssh, gcloud-iap, or local")
		fs.StringVar(&initOpts.Target, "target", "", "remote host (ssh) or instance name (gcloud-iap)")
		fs.StringVar(&initOpts.User, "user", "", "optional remote login user")
		fs.StringVar(&initOpts.Project, "project", "", "cloud project ID (required for gcloud-iap)")
		fs.StringVar(&initOpts.Zone, "zone", "", "cloud zone (required for gcloud-iap)")
		fs.StringVar(&initOpts.Tunnel, "tunnel", "", "ingress kind: cloudflare, caddy, tailscale, or none")
		fs.StringVar(&initOpts.TunnelName, "tunnel-name", "", "tunnel name when --tunnel=cloudflare")
		fs.BoolVar(&initOpts.Force, "force", false, "overwrite an existing output file")
		fs.BoolVar(&asJSON, "json", false, "print result as JSON")
	case "doctor":
		fs.StringVar(&doctorCfg, "config", "", "path to edge manifest JSON")
		fs.StringVar(&doctorOrigin, "origin", "", "public HTTPS origin to probe")
		fs.StringVar(&doctorRelay, "relay", "", "optional public HTTPS relay origin to probe (with --origin)")
		fs.BoolVar(&asJSON, "json", false, "print report as JSON")
	case "setup":
		fs.StringVar(&setupCfg, "config", "", "path to edge manifest JSON")
		fs.BoolVar(&setupDryRun, "dry-run", false, "plan actions without making changes (default)")
		fs.BoolVar(&setupApply, "apply", false, "apply onboarding changes")
		fs.BoolVar(&asJSON, "json", false, "print report as JSON")
	case "add":
		names = 1
		fs.StringVar(&webhook, "webhook", "", "HTTPS address to call when mail waits")
		fs.BoolVar(&token, "token", false, "print a fixed bearer token instead of a login code")
	case "remove":
		names = 1
	case "up":
		fs.BoolVar(&noUpgrade, "no-self-upgrade", false, "do not apply a newer installed release")
	case "status":
		fs.BoolVar(&asJSON, "json", false, "print status as JSON")
		fs.BoolVar(&requirePQC, "require-pqc", false, "fail unless observed TLS connections use post-quantum key exchange")
	default:
		return fail(fmt.Errorf("unknown command %q", command), 2)
	}
	// The name can stand before or after the options.
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		positional, args = append(positional, fs.Arg(0)), fs.Args()[1:]
	}
	if len(positional) != names {
		return fail(fmt.Errorf("%s takes %d name(s), got %d", command, names, len(positional)), 2)
	}
	switch command {
	case "init":
		return runInit(initOpts, asJSON, stdout, stderr)
	case "doctor":
		return runDoctor(ctx, doctorOptions{ConfigPath: doctorCfg, Origin: doctorOrigin, RelayOrigin: doctorRelay, AsJSON: asJSON}, stdout, stderr)
	case "setup":
		return runSetup(ctx, setupOptions{ConfigPath: setupCfg, DryRun: setupDryRun, Apply: setupApply, AsJSON: asJSON}, stdout, stderr)
	}
	if runtime.GOOS == "windows" {
		return fail(errors.New("the door runs on Linux and macOS"), 1)
	}
	var err error
	switch command {
	case "add":
		err = runAdd(ctx, stdout, stderr, positional[0], webhook, token)
	case "remove":
		err = runRemove(ctx, stdout, positional[0])
	case "up":
		if err := selfupgrade.RunFromStore(version); err != nil {
			_ = fail(fmt.Errorf("continue with the installed program: %w", err), 0)
		}
		err = runUp(ctx, stderr, noUpgrade)
	case "status":
		return runStatus(stdout, asJSON, requirePQC)
	}
	if err != nil {
		return fail(err, 1)
	}
	return 0
}

// validateName accepts one ordinary mailbox name. The owner's mailbox and the
// mailboxes that carry owner messages are never a login.
func validateName(name string) error {
	if err := fsq.ValidateHandle(name); err != nil {
		return err
	}
	if len(name) > 64 {
		return errors.New("a name has at most 64 characters")
	}
	if slices.Contains([]string{thread.HumanHandle, thread.BuzzCarrierHandle, thread.RemoteCarrierHandle}, name) {
		return fmt.Errorf("%q is reserved for the owner", name)
	}
	return nil
}

func runAdd(ctx context.Context, stdout, stderr io.Writer, name, webhook string, token bool) error {
	if err := validateName(name); err != nil {
		return err
	}
	if webhook != "" {
		if err := validateWebhook(webhook); err != nil {
			return err
		}
	}
	state, err := openState()
	if err != nil {
		return err
	}
	cfg, err := loadConfig(state.dir)
	if err != nil {
		return err
	}
	amq := newAMQ(func() *config { return cfg }, state.dir)
	if _, err := amq.project(ctx); err != nil {
		return err
	}
	shown, err := state.add(ctx, cfg, amq, name, webhook, token)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(stdout, shown); err != nil {
		return err
	}
	if hints := linkAllowHints(ctx, cfg.Root, name); hints != "" {
		_, _ = io.WriteString(stderr, hints)
	}
	return nil
}

func linkAllowHints(ctx context.Context, root, name string) string {
	if _, err := xferv3.ParseHandle(name); err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	hosts, err := xferv3.PairedHosts(ctx, root)
	if err != nil {
		return ""
	}
	var hints strings.Builder
	for _, host := range hosts {
		fmt.Fprintf(&hints, "To let %s write to %s, run in your own terminal as the account that owns the queue: amq-bridge link allow --root %s --peer %s %s\n", host, name, hookfile.ShellQuote(root), host, name)
	}
	return hints.String()
}

// add makes the mailbox and its login, and returns the text for the operator.
func (s *state) add(ctx context.Context, cfg *config, amq *amqCLI, name, webhook string, token bool) (string, error) {
	var shown string
	err := s.withLock(ctx, name, lockRecord, func() error {
		previous, err := s.readSeat(name)
		switch {
		case err == nil && previous.Active:
			return fmt.Errorf("%s has a login; run amq-door remove %s first", name, name)
		case err != nil && !errors.Is(err, errNoSeat):
			return err
		}
		if err != nil || previous.Root != cfg.Root {
			taken, err := amq.known(ctx, name)
			if err != nil {
				return err
			}
			if taken {
				return fmt.Errorf("mailbox %s exists and the door has no record that it made it; choose another name", name)
			}
		}
		// A record claims the mailbox for the door, so it is written only after
		// amq made the mailbox.
		if err := amq.addMailbox(ctx, name); err != nil {
			return err
		}
		record := seat{Name: name, Root: cfg.Root, Resource: cfg.resource(), Active: true, Webhook: webhook}
		if token {
			secret := newSecret(name)
			record.Token = hashSecret(secret)
			shown = "Token: " + secret + "\n"
		} else {
			code := newLoginCode(name)
			record.LoginCode = &expiring{Hash: hashSecret(code), Expires: time.Now().Add(loginCodeLife)}
			shown = fmt.Sprintf("Login code: %s\nType it on the login page. It works once, for %d minutes.\n", code, int(loginCodeLife.Minutes()))
		}
		shown = fmt.Sprintf("Mailbox: %s\nAddress: %s\n%s", name, cfg.resource(), shown)
		return s.writeSeat(record)
	})
	return shown, err
}

// runRemove ends every credential first and then waits for a call or a webhook
// that already runs, so nothing acts for the mailbox after it returns.
func runRemove(ctx context.Context, stdout io.Writer, name string) error {
	if err := validateName(name); err != nil {
		return err
	}
	state, err := openState()
	if err != nil {
		return err
	}
	if err := state.revoke(ctx, name); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "Removed the login of %s. Its mail stays.\n", name)
	return err
}

func (s *state) revoke(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, toolTimeout+webhookTimeout)
	defer cancel()
	err := s.withLock(ctx, name, lockRecord, func() error {
		previous, err := s.readSeat(name)
		if errors.Is(err, errNoSeat) {
			return fmt.Errorf("the door has no mailbox %s", name)
		}
		// An unreadable record grants nothing; replace it with a revoked one.
		return s.writeSeat(seat{Name: name, Root: previous.Root})
	})
	if err != nil {
		return err
	}
	for _, kind := range []lockKind{lockCalls, lockRing} {
		err := s.withLock(ctx, name, kind, func() error { return nil })
		if errors.Is(err, lock.ErrStopped) {
			return fmt.Errorf("the login of %s is revoked, but a call that started before still runs", name)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
