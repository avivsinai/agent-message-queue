package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/link"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const (
	defaultExchangeTimeout  = time.Minute
	defaultExchangeInterval = 30 * time.Second
)

const (
	linkAllowUsage  = "amq-bridge link allow --root ROOT --peer HOST HANDLE..."
	linkAddUsage    = "amq-bridge link add --root ROOT --peer HOST --transport-id ID --project PROJECT"
	linkRemoveUsage = "amq-bridge link remove --root ROOT --peer HOST"
)

const linkUsage = "amq-bridge link setup\n" + inviteUsage + "\n" + joinUsage + "\n" + linkAllowUsage + "\n" + linkAddUsage + "\n" + linkRemoveUsage + `

Use setup to pair both computers. Use allow in your own terminal to add
local recipients. Use add or remove to change the mail and
agent lookup services for an existing pairing. HOST is the paired bridge
host name. ID is the other computer's verified transport ID.`

func runLink(args []string) error {
	if len(args) == 0 || len(args) == 1 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
		fmt.Println(linkUsage)
		return nil
	}
	switch args[0] {
	case "setup":
		return runLinkSetup(args[1:])
	case "invite", "join":
		return runRelayPair(args[0], args[1:])
	case "add", "remove", "allow":
		return editLink(args[0], args[1:])
	default:
		return usageError("link needs setup, invite, join, allow, add or remove")
	}
}

func editLink(action string, args []string) error {
	flags := flag.NewFlagSet("amq-bridge link "+action, flag.ContinueOnError)
	flags.Usage = func() {
		usage := map[string]string{"allow": linkAllowUsage, "add": linkAddUsage, "remove": linkRemoveUsage}
		_, _ = fmt.Fprintln(flags.Output(), "Usage:", usage[action])
		flags.PrintDefaults()
	}
	root := flags.String("root", os.Getenv(sessionpin.EnvRoot), "local AMQ root")
	peer := flags.String("peer", "", "paired bridge host")
	enable := action == "add"
	var transportID, project string
	if enable {
		flags.StringVar(&transportID, "transport-id", "", "other operator's confirmed transport ID")
		flags.StringVar(&project, "project", "", "public project label shared by both operators")
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if action == "allow" {
		if *root == "" || *peer == "" || flags.NArg() == 0 {
			return usageError("usage: %s", linkAllowUsage)
		}
		if err := linkOwnerTerminal(action); err != nil {
			return err
		}
		recipients, err := allowLinkRecipients(*root, *peer, flags.Args())
		if err != nil {
			return err
		}
		fmt.Printf("peer=%s allow_in=%s\n", *peer, recipients)
		return nil
	}
	if flags.NArg() != 0 || *peer == "" || *root == "" {
		return usageError("link %s needs --root and --peer and no extra arguments", action)
	}
	if enable && (transportID == "" || project == "") {
		return usageError("link add needs --transport-id and --project")
	}
	host, err := xferv3.ParseHost(*peer)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), link.Opening)
	defer cancel()
	if !enable {
		message, err := link.Unlink(ctx, *root, host)
		if err != nil {
			return err
		}
		fmt.Println(message)
		return nil
	}
	if err := linkipc.CheckServicePaths(); err != nil {
		return err
	}
	if err := link.CheckInstalled(version); err != nil {
		return err
	}
	local, err := link.Resolve(*root)
	if err != nil {
		return err
	}
	if err := local.Configure(ctx, host, project, transportID, true); err != nil {
		return err
	}
	scope := "base and valid child sessions"
	if name := local.Scope.Session(); name != "" {
		scope = "only session " + name
	}
	fmt.Printf("linked peer=%s project=%s services=mail,who; agent list covers %s\n", host, project, scope)
	fmt.Println("Link add does not grant guest access to a relay. To restore a guest, remove this link and pair again with a new invitation.")
	fmt.Printf("run amq-link up if it is not running yet. In a separate terminal run amq-bridge up --link --root %s\n", shellQuoteDialArg(local.Path))
	return nil
}

func allowLinkRecipients(path, name string, handles []string) (string, error) {
	root, err := link.Resolve(path)
	if err != nil {
		return "", err
	}
	if err := ownerproof.GuardWrite(root.Path, thread.HumanHandle); err != nil {
		return "", err
	}
	host, err := xferv3.ParseHost(name)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), link.Opening)
	defer cancel()
	lease, err := zapgate.AcquireWriterLeaseContext(ctx, root.Path)
	if err != nil {
		return "", err
	}
	defer lease.Release()
	var recipients string
	err = xferv3.WithPairingContext(ctx, root.Path, host, func(pair xferv3.Pairing) error {
		if err := root.VerifyRoot(); err != nil {
			return err
		}
		local := setupState{root: root}
		if err := local.listAgents(); err != nil {
			return err
		}
		if err := local.validateRecipients(handles); err != nil {
			return err
		}
		allowed := pair.AllowIn
		for _, name := range handles {
			handle, err := xferv3.ParseHandle(name)
			if err != nil {
				return err
			}
			if !slices.Contains(allowed, handle) {
				allowed = append(allowed, handle)
			}
		}
		recipients = recipientNames(allowed)
		if len(allowed) == len(pair.AllowIn) {
			return nil
		}
		peer, err := xferv3.NewPeer(host, allowed, pair.X25519)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return xferv3.StorePeer(root.Path, peer)
	})
	// A half pairing can wrap ErrNoPeer. Preserve its repair instructions.
	var half *xferv3.HalfPairingError
	if errors.Is(err, xferv3.ErrNoPeer) && !errors.As(err, &half) {
		hosts, err := xferv3.PairedHosts(ctx, root.Path)
		if err != nil {
			return "", err
		}
		if len(hosts) == 0 {
			return "", fmt.Errorf("unknown host %q; no paired hosts", name)
		}
		return "", fmt.Errorf("unknown host %q; paired hosts: %s", name, strings.Join(hosts, ", "))
	}
	return recipients, err
}

func openProvider(root string) (*link.Provider, error) {
	if err := link.CheckReady(version); err != nil {
		return nil, err
	}
	return link.New(root, func(err error) { fmt.Fprintln(os.Stderr, "amq-bridge:", err) })
}

func syncLink(root, peer string, all bool, timeout time.Duration) error {
	if all == (peer != "") {
		return usageError("sync --link needs either --peer or --all")
	}
	if timeout < 0 {
		return usageError("sync --link needs a positive timeout")
	}
	if timeout == 0 {
		timeout = defaultExchangeTimeout
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	started := time.Now()
	provider, err := openProvider(root)
	if err != nil {
		return err
	}
	if all {
		bindings, err := provider.ScanBindings(linkipc.Mail)
		if len(bindings) == 0 {
			if err != nil {
				return err
			}
			return missingLink(provider.Path, "HOST")
		}
		if len(bindings) != 1 {
			return usageError("single-peer sync --all needs exactly one linked peer")
		}
		peer = bindings[0].Host
	}
	return sendLinkMail(ctx, provider, peer, started, timeout)
}

// Mail holds a writer lease for exactly one round, then a per-peer
// exchange lock. A lookup never enters here.
func admitMail(ctx context.Context, root, peer string) (func(), error) {
	if _, err := xferv3.ParseHost(peer); err != nil {
		return nil, err
	}
	lease, err := zapgate.AcquireWriterLeaseContext(ctx, root)
	if err != nil {
		return nil, err
	}
	lock, err := acquireExchangeLock(root, peer)
	if err != nil {
		lease.Release()
		return nil, err
	}
	return func() {
		lock.Close()
		lease.Release()
	}, nil
}

func missingLink(root, peer string) error {
	return fmt.Errorf("no linked mail peer %s in this root; run amq-bridge link add --root %s --peer %s --transport-id ID --project PROJECT", peer, shellQuoteDialArg(root), shellQuoteDialArg(peer))
}

func sendLinkMail(ctx context.Context, p *link.Provider, peer string, started time.Time, timeout time.Duration) error {
	exchange, cancel := context.WithDeadline(ctx, started.Add(timeout))
	defer cancel()
	opening, stop := context.WithDeadline(exchange, started.Add(link.Opening))
	defer stop()
	end, _ := opening.Deadline()
	b, err := p.Binding(linkipc.Mail, peer)
	if errors.Is(err, bridge.ErrDialNotConfigured) {
		return missingLink(p.Path, peer)
	}
	if err != nil {
		return err
	}
	if err := p.VerifyRoot(); err != nil {
		return err
	}
	release, err := admitMail(opening, p.Path, peer)
	if err != nil {
		return err
	}
	defer release()
	x, err := p.Dial(exchange, b, end)
	if err != nil {
		return err
	}
	defer func() { _ = x.Close() }()
	return exchangeMail(x, true)
}

func exchangeMail(x *link.Exchange, initiator bool) error {
	if err := xferv3.Round(x.Session, x.State, initiator); err != nil {
		x.Reset()
		return err
	}
	return x.Finish()
}
