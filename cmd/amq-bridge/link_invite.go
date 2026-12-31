package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const (
	inviteUsage = "amq-bridge link invite --project PROJECT --allow BOT[,BOT...] --laptop AGENT[,AGENT...] [--root ROOT] [--host HOST] [--relay URL --tls-name NAME --relay-id ID] [--ca-file FILE]"
	joinUsage   = "amq-bridge link join [--root ROOT] [--host HOST] [--ca-file FILE]"
)

type pairOptions struct {
	root, host, project, allow, laptop string
	relay                              linkipc.RelayRoute
}

func runRelayPair(action string, args []string) error {
	issuer := action == "invite"
	usage := joinUsage
	if issuer {
		usage = inviteUsage
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Println(usage)
		fmt.Println("Run in an owner terminal. The default queue is .agent-mail. Share the one-use invitation privately. Paste it at the hidden prompt on the laptop.")
		return nil
	}
	if err := linkOwnerTerminal(action); err != nil {
		return err
	}
	var o pairOptions
	f := flag.NewFlagSet(action, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&o.root, "root", ".agent-mail", "local queue")
	f.StringVar(&o.host, "host", "", "local public host label")
	f.StringVar(&o.relay.CAFile, "ca-file", "", "local relay CA name")
	if issuer {
		f.StringVar(&o.project, "project", "", "public project label")
		f.StringVar(&o.allow, "allow", "", "server recipients")
		f.StringVar(&o.laptop, "laptop", "", "laptop recipients")
		f.StringVar(&o.relay.URL, "relay", "", "relay wss URL")
		f.StringVar(&o.relay.TLSName, "tls-name", "", "relay TLS name")
		f.StringVar(&o.relay.TransportID, "relay-id", "", "pinned relay transport ID")
	}
	// Flag diagnostics can contain their argument. Never echo an input token.
	if f.Parse(args) != nil || f.NArg() != 0 || issuer && (o.project == "" || checkSeats(o.allow) != nil || checkSeats(o.laptop) != nil) {
		return usageError("usage: %s", usage)
	}
	var token string
	var i invitation
	if !issuer {
		fmt.Print("Paste the private invitation (hidden): ")
		raw, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Println()
		if err != nil {
			return errInvite
		}
		token = string(raw)
		clear(raw)
		i, err = parseInvitation(token, time.Now())
		if err != nil {
			return err
		}
		o.project, o.allow = i.Server.Project, i.Laptop
		o.relay.PublicRelay = *i.Server.Relay
	}
	path, err := setupPath(o.root)
	if err != nil {
		return err
	}
	local, err := inspectSetup(path)
	if err != nil {
		return err
	}
	if !issuer && i.Server.Session != local.root.Scope.Session() {
		return errors.New("invitation session differs from the local queue")
	}
	c, err := o.choices(local, issuer)
	if err != nil {
		return err
	}
	if issuer {
		fmt.Printf("One laptop may reach %s. Laptop recipients: %s. Keep this terminal open for up to five minutes.\n", c.allow, o.laptop)
	} else {
		line, err := xferv3.ParseLine(i.Server.Bridge)
		if err != nil {
			return errInvite
		}
		fmt.Printf("Pair with %s (%s), transport %s. Server recipients: %s.\n", line.Host, line.Fingerprint(), i.Server.TransportID, i.Allow)
	}
	if err := c.review(local); err != nil {
		return err
	}
	if !issuer && i.Expires <= time.Now().Unix() {
		return errInvite
	}
	ready, err := c.prepare(local)
	if err != nil {
		return err
	}
	if err := c.validate(ready); err != nil {
		return err
	}
	// Let the bridge finish or retract its publication when the terminal
	// interrupts the transport. Rollback has its own bounded context.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if issuer {
		// The guest is unknown until redemption. Keep one invitation per
		// queue from before token creation through receipt or rollback.
		release, ok, lockErr := lock.TryExclusive(filepath.Join(ready.root.Path, "bridge", "invite.lock"))
		if lockErr != nil {
			return lockErr
		}
		if !ok {
			return errors.New("another invitation is open for this queue. Finish or cancel it first")
		}
		defer release()
		err = c.invite(ctx, ready, o.laptop)
	} else {
		err = c.join(ctx, ready, i, token)
	}
	if err != nil {
		return err
	}
	fmt.Printf("If needed, start these in separate terminals:\namq-link up\namq-bridge up --root %s --link\n", shellQuoteDialArg(path))
	return nil
}

// Neither a token nor an invitation can replace a local route, CA or host.
func (o pairOptions) choices(l setupLocal, issuer bool) (setupChoices, error) {
	c := setupChoices{allow: o.allow, project: o.project, host: o.host}
	if l.project != "" && c.project != l.project {
		return c, errors.New("project differs from the local binding")
	}
	if l.host != "" && c.host != "" && c.host != l.host {
		return c, errors.New("host differs from the local queue")
	}
	if c.host == "" {
		c.host = l.host
	}
	if c.host == "" {
		c.host = "host-" + strings.ToLower(rand.Text()[:8])
	}
	if l.routes == "" {
		c.routes = linkipc.Routes{Version: 1, RelayOnly: true, Relay: &o.relay}
	} else {
		if err := linkipc.DecodeStrict([]byte(l.routes), &c.routes); err != nil {
			return c, err
		}
		r := c.routes.Relay
		if r == nil || !issuer && !c.routes.RelayOnly ||
			(o.relay.PublicRelay != (linkipc.PublicRelay{}) && o.relay.PublicRelay != r.PublicRelay) ||
			(o.relay.CAFile != "" && o.relay.CAFile != r.CAFile) {
			return c, errors.New("the saved route conflicts with this pairing; check link.json or use link setup")
		}
	}
	if err := c.routes.Validate(); err != nil {
		return c, err
	}
	_, raw, err := c.routes.Relay.Roots()
	if err != nil {
		return c, err
	}
	c.ca = string(raw)
	c.invitation = linkipc.Invitation{Issuer: issuer, Relay: c.routes.Relay.TransportID}
	return c, c.validate(l)
}

func (c setupChoices) invite(ctx context.Context, l setupLocal, laptop string) error {
	token, req, err := newInvitation(c.offer(l), c.allow, laptop, time.Now())
	if err != nil {
		return err
	}
	req.Relay = *c.routes.Relay
	digest := sha256.Sum256([]byte(token))
	return withPairPipe(ctx, req, func(pipe *pairPipe) error {
		msg, err := pipe.read()
		if err != nil || string(msg) != linkipc.PairReady {
			return errors.New("relay refused the invitation; check the pinned relay, paired versions and pairing_issuers")
		}
		if _, err := fmt.Printf("Share privately. On the laptop run amq-bridge link join and paste this single-use invitation:\n%s\n", token); err != nil {
			return err
		}
		token = ""
		remote, err := pipe.read()
		if err != nil {
			return err
		}
		id := string(remote)
		frame, err := pipe.read()
		if err != nil {
			return err
		}
		offer, err := checkJoin(frame, digest)
		clear(frame)
		if err != nil {
			return err
		}
		p, err := c.pair(l, offer)
		if err != nil {
			return err
		}
		if p.binding.TransportID != id || p.changeRecipients() {
			return errInvite
		}
		return pipe.confirm(ctx, p, req.Expires)
	})
}

func (c setupChoices) join(ctx context.Context, l setupLocal, i invitation, token string) error {
	server, err := i.Server.encode()
	if err != nil {
		return err
	}
	p, err := c.pair(l, server)
	if err != nil {
		return err
	}
	if p.changeRecipients() {
		return errors.New("invitation would change an existing recipient set")
	}
	mine, err := c.offer(l).encode()
	if err != nil {
		return err
	}
	req := linkipc.PairOpen{Local: l.transport, Relay: *c.routes.Relay, GuestSeed: i.Seed, Issuer: i.Server.TransportID, Expires: i.Expires}
	return withPairPipe(ctx, req, func(pipe *pairPipe) error {
		remote, err := pipe.read()
		if err != nil || string(remote) != p.binding.TransportID {
			return errInvite
		}
		if err := pipe.send(joinRequest{Token: token, Offer: mine}); err != nil {
			return err
		}
		reply, err := pipe.read()
		if err != nil || string(reply) != linkipc.PairReady {
			return errInvite
		}
		return pipe.confirm(ctx, p, req.Expires)
	})
}
