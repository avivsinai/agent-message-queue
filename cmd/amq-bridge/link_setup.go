package main

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/term"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const setupUsage = `amq-bridge link setup
Run in each owner's terminal. Choose the queue, recipients and direct or
relay route. Review local files before creating keys. Exchange one public
line each over a trusted channel and compare the same fingerprint. Confirm
on both sides to pair. Setup prints the two start commands and runs neither.`

func runLinkSetup(args []string) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Println(setupUsage)
		return nil
	}
	if len(args) != 0 {
		return usageError("usage: amq-bridge link setup")
	}
	if err := setupTerminal(); err != nil {
		return err
	}
	raw, err := askSetup("Local queue directory", "")
	if err != nil {
		return err
	}
	path, err := setupPath(raw)
	if err != nil {
		return err
	}
	local, err := inspectSetup(path)
	if err != nil {
		return err
	}
	choices, err := askChoices(local)
	if err != nil {
		return err
	}
	if err := choices.review(local); err != nil {
		return err
	}
	ready, err := choices.prepare(local)
	if err != nil {
		return err
	}
	if err := choices.validate(ready); err != nil {
		return err
	}
	text, err := choices.offer(ready).encode()
	if err != nil {
		return err
	}
	if _, err := fmt.Printf("\nExchange only this public line over a separate trusted channel.\n%s\n", text); err != nil {
		return err
	}
	peer, err := choices.askPeer(ready)
	if err != nil {
		return err
	}
	if err := peer.review(); err != nil {
		return err
	}
	if err := peer.apply(); err != nil {
		return err
	}
	fmt.Printf("\nLinked %s to %s. Start the companion if it is not running yet.\namq-link up\nRun the courier in a separate terminal.\namq-bridge up --root %s --link\n", choices.host, peer.binding.Host, shellQuoteDialArg(path))
	return nil
}

func (c setupChoices) askPeer(l setupLocal) (setupPeer, error) {
	for {
		other, err := askSetup("Paste the other computer's public line", "")
		if errors.Is(err, errLongSetupLine) {
			if err := flushStdinInput(); err != nil {
				return setupPeer{}, err
			}
			fmt.Println(err)
			continue
		}
		if err != nil {
			return setupPeer{}, err
		}
		peer, err := c.pair(l, other)
		if !errors.Is(err, errInvalidOffer) {
			return peer, err
		}
		fmt.Println(err)
	}
}

func setupTerminal() error {
	return linkOwnerTerminal("setup")
}

func linkOwnerTerminal(action string) error {
	_, pinned := os.LookupEnv(sessionpin.EnvMe)
	if pinned || sessionguard.InAgentSession() {
		return fmt.Errorf("run link %s in an unpinned owner terminal outside an agent session", action)
	}
	if action == "setup" || action == "invite" || action == "join" {
		_, root := os.LookupEnv(sessionpin.EnvRoot)
		_, base := os.LookupEnv(sessionpin.EnvBaseRoot)
		if root || base {
			return fmt.Errorf("link %s needs an unpinned owner terminal; run unset AM_ROOT AM_BASE_ROOT before amq-bridge link %s", action, action)
		}
	}
	in, err := os.Stdin.Stat()
	if err != nil {
		return err
	}
	for _, f := range []*os.File{os.Stdin, os.Stdout, os.Stderr} {
		st, err := f.Stat()
		if err != nil || !term.IsTerminal(int(f.Fd())) || !os.SameFile(in, st) {
			return fmt.Errorf("link %s requires one owner terminal with no redirection", action)
		}
	}
	return nil
}

var errLongSetupLine = fmt.Errorf("expected one complete line of at most %d bytes", maxOfferLine)

func askSetup(prompt, def string) (string, error) {
	if def != "" {
		prompt += " [" + def + "]"
	}
	if _, err := fmt.Print(prompt + ": "); err != nil {
		return "", err
	}
	// Allow some whitespace around a pasted offer, still with a bounded
	// read. Leave other answers (especially consent) exactly as typed.
	line, err := bufio.NewReader(os.Stdin).ReadSlice('\n')
	if errors.Is(err, io.EOF) {
		return "", errors.New("setup stopped before confirmation")
	}
	if errors.Is(err, bufio.ErrBufferFull) || len(strings.TrimSpace(string(line))) > maxOfferLine {
		return "", errLongSetupLine
	}
	if err != nil {
		return "", err
	}
	value := string(line[:len(line)-1])
	if value == "" {
		value = def
	}
	return value, nil
}

func confirmSetup(question string) error {
	if err := setupTerminal(); err != nil {
		return err
	}
	if err := flushStdinInput(); err != nil {
		return fmt.Errorf("cannot discard earlier terminal input: %w", err)
	}
	answer, err := askSetup(question+" Type yes to continue", "")
	if err != nil {
		return err
	}
	if answer != "yes" {
		return errors.New("setup stopped without approval")
	}
	return nil
}

func askChoices(l setupLocal) (setupChoices, error) {
	c := setupChoices{host: l.host}
	var err error
	if l.canNameHost() {
		proposal := l.host
		if proposal == "" {
			// A public label must not disclose the private machine name.
			proposal = "host-" + strings.ToLower(rand.Text()[:8])
		}
		c.host, err = askSetup("Public host name", proposal)
		if err != nil {
			return c, err
		}
	} else if l.owedPeer.String() != "" {
		fmt.Printf("Keeping host %s. Deliver the waiting mail to %s before changing the name. If that peer is gone, you can discard the transfer. %s\n", c.host, l.owedPeer, l.discardAdvice())
	} else {
		fmt.Printf("Using host %s.\n", c.host)
	}
	c.project, err = askSetup("Agreed public project", l.project)
	if err != nil {
		return c, err
	}
	if !l.fresh {
		fmt.Printf("Available local recipients: %s\n", l.recipients)
	}
	raw, err := askSetup("Local recipients for this peer (comma separated)", "")
	if err != nil {
		return c, err
	}
	c.allow, err = canonicalHandles(raw)
	if err != nil {
		return c, fmt.Errorf("invalid recipients: %w", err)
	}
	if err := c.askNetwork(l); err != nil {
		return c, err
	}
	return c, c.validate(l)
}

func (c *setupChoices) askNetwork(l setupLocal) error {
	if l.routes != "" {
		if err := linkipc.DecodeStrict([]byte(l.routes), &c.routes); err != nil {
			return err
		}
	} else {
		c.routes.Version = 1
		mode, err := askSetup("Route (direct or relay)", "direct")
		if err != nil {
			return err
		}
		switch mode {
		case "direct":
			addr, err := askSetup("Local listen IP:port", "")
			if err != nil {
				return err
			}
			c.routes.Listen = []string{addr}
		case "relay":
			var r linkipc.RelayRoute
			r.URL, err = askSetup("Relay wss URL", "")
			if err != nil {
				return err
			}
			r.TLSName, err = askSetup("Relay TLS name", "")
			if err != nil {
				return err
			}
			r.TransportID, err = askSetup("Relay transport ID", "")
			if err != nil {
				return err
			}
			r.CAFile, err = askSetup("Local CA file name in the link directory (Enter for system trust)", "")
			if err != nil {
				return err
			}
			c.routes.Relay = &r
			c.routes.RelayOnly = true
		default:
			return errors.New("choose direct or relay")
		}
	}
	if err := c.routes.Validate(); err != nil {
		return err
	}
	if r := c.routes.Relay; r != nil {
		_, raw, err := r.Roots()
		if err != nil {
			return err
		}
		c.ca = string(raw)
	}
	if len(c.routes.Listen) > 0 {
		addresses := c.routes.Share
		if len(addresses) == 0 {
			addresses = c.routes.Listen
		}
		raw, err := askSetup("Addresses to share (host:port, comma separated)", strings.Join(addresses, ","))
		if err != nil {
			return err
		}
		c.public = strings.Split(raw, ",")
	}
	return nil
}

func (l setupState) validateRecipients(handles []string) error {
	recipients := strings.Split(l.recipients, ",")
	for _, handle := range handles {
		if fsq.ValidateHandle(handle) != nil || handle == thread.HumanHandle || (!l.fresh && !slices.Contains(recipients, handle)) {
			return fmt.Errorf("choose a local agent with a complete mailbox, got %q", handle)
		}
	}
	return nil
}

func (c setupChoices) validate(l setupLocal) error {
	host, err := xferv3.ParseHost(c.host)
	if err != nil {
		return fmt.Errorf("invalid public host name: %w", err)
	}
	if _, err := l.root.ScopeName(c.project); err != nil {
		return err
	}
	if err := l.validateRecipients(strings.Split(c.allow, ",")); err != nil {
		return err
	}
	offer := c.offer(l)
	if err := offer.checkRoute(); err != nil {
		return err
	}
	// Check the exact paste length before creating either fixed-size key.
	offer.Bridge, err = l.lineForHost(host)
	if err != nil {
		return err
	}
	if offer.Bridge == "" {
		record := bridge.PublicRecord(c.host, defaultKeyGeneration, make(ed25519.PublicKey, ed25519.PublicKeySize))
		offer.Bridge, err = xferv3.FormatLine(host, record, "", [32]byte{})
		if err != nil {
			return err
		}
	}
	if offer.TransportID == "" {
		offer.TransportID = strings.Repeat("x", 52)
	}
	_, err = offer.encode()
	return err
}

func (c setupChoices) review(l setupLocal) error {
	dir, err := linkipc.Dir()
	if err != nil {
		return err
	}
	var b strings.Builder
	show := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	show("\nLocal queue %q, host %s, project %s", l.root.Path, c.host, c.project)
	visible := l.visible
	if l.fresh {
		visible = c.allow
		show("Initialize agents, threads, meta, meta/config.json and meta/config.lock.")
		show("Create mailboxes under agents for %s and %s with %v.", c.allow, thread.HumanHandle, fsq.RequiredMailboxLeaves())
	}
	if c.invitation.Relay != "" {
		show("Agent lookup and incoming mail are limited to %s in this queue.", c.allow)
	} else if l.root.Path == l.root.Base {
		show("Agent lookup covers the base and all valid child sessions.")
	} else {
		show("Agent lookup covers only session %q.", l.root.Scope.Session())
	}
	if c.invitation.Relay == "" {
		show("Visible agents: %s. Incoming mail allowed for: %s.", visible, c.allow)
	}
	action := func(existing string) string {
		if existing != "" {
			return "Reuse"
		}
		return "Create"
	}
	if l.host != "" && l.host != c.host {
		show("Change bridge/host-id from %s to %s in this unpaired queue under bindings.lock.", l.host, c.host)
	} else {
		show("%s bridge/host-id.", action(l.host))
	}
	show("%s bridge/identity (bridge key).", action(l.line))
	show("%s %s (transport key). Parent folders are created if missing.", action(l.transport), filepath.Join(dir, linkipc.IdentityName))
	if len(c.public) > 0 {
		show("Listen on %s. Share %s.", strings.Join(c.routes.Listen, ","), strings.Join(c.public, ","))
	}
	if r := c.routes.Relay; r != nil {
		show("Relay %s, TLS name %s, transport ID %s.", r.URL, r.TLSName, r.TransportID)
		if r.CAFile != "" {
			show("Use local CA file %q only on this computer.", r.CAFile)
		}
	}
	if c.invitation.Relay != "" {
		show("After invitation verification: bridge/trusted/PEER, bridge/peers/PEER.json,")
	} else {
		show("Only after fingerprint approval: bridge/trusted/PEER, bridge/peers/PEER.json,")
	}
	show("bridge/pairing/PEER.lock, link.json and bindings.json. Use bindings.lock in %s.", dir)
	show("Use %s and %s for queue write admission.", filepath.Join(l.root.Base, "meta", zapgate.WritersLockName), filepath.Join(l.root.Base, "meta", zapgate.RegisterLockName))
	if l.needsAck {
		show("Create bridge/empty-ledger.ack for this first pairing. The courier can start with existing local mail.")
	}
	if _, err := fmt.Print(b.String()); err != nil {
		return err
	}
	return confirmSetup("Prepare the local queue and keys?")
}

func (p setupPeer) review() error {
	network := "the approved relay only"
	if len(p.direct) > 0 {
		network = strings.Join(p.direct, ", ")
	}

	if _, err := fmt.Printf("\nPeer %s. Transport ID %s.\nPeer route: %s.\nFiles to change: %s.\nUse bridge/pairing/%s.lock and bindings.lock.\nCompare this fingerprint with the other operator over your trusted channel.\n%s\n",
		p.binding.Host, p.binding.TransportID, network, p.changes(), p.binding.Host, p.fingerprint); err != nil {
		return err
	}
	if p.changeRecipients() {
		if _, err := fmt.Printf("Change local recipients for %s from [%s] to [%s].\n", p.binding.Host, p.before.recipients, recipientSet(p.pin.allowIn)); err != nil {
			return err
		}
	}
	return confirmSetup("Do the fingerprints match and do you approve this pairing?")
}
