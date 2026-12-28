package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/link"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const (
	defaultExchangeTimeout  = time.Minute
	defaultExchangeInterval = 30 * time.Second
)

func runDialLink(action string, args []string) error {
	flags := flag.NewFlagSet("amq-bridge dial "+action, flag.ContinueOnError)
	root := flags.String("root", os.Getenv(sessionpin.EnvRoot), "local AMQ root")
	peer := flags.String("peer", "", "paired bridge host")
	enable := action == "link"
	var key, project string
	if enable {
		flags.StringVar(&key, "transport-peer", "", "other operator's confirmed transport ID")
		flags.StringVar(&project, "project", "", "public project label shared by both operators")
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *peer == "" || *root == "" {
		return usageError("dial %s needs --root and --peer and no extra arguments", action)
	}
	if enable && (key == "" || project == "") {
		return usageError("dial link needs --transport-peer and --project")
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
	if err := local.Configure(ctx, host, project, key, true); err != nil {
		return err
	}
	scope := "base and valid child sessions"
	if name := local.Scope.Session(); name != "" {
		scope = "only session " + name
	}
	fmt.Printf("linked peer=%s project=%s services=mail,who; agent list covers %s\n", host, project, scope)
	fmt.Printf("run amq-link up if it is not running yet. In a separate terminal run amq-bridge up --link --root %s\n", shellQuoteDialArg(local.Path))
	return nil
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
	return fmt.Errorf("no linked mail peer %s in this root; run amq-bridge dial link --root %s --peer %s --transport-peer ID --project PROJECT", peer, shellQuoteDialArg(root), shellQuoteDialArg(peer))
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
