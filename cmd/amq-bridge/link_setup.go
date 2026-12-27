package main

import (
	"bufio"
	"crypto/ed25519"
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

func runLink(args []string) error {
	if len(args) == 0 || len(args) == 1 && (args[0] == "help" || args[0] == "--help") || len(args) == 2 && args[0] == "setup" && (args[1] == "--help" || args[1] == "-h") {
		fmt.Println(setupUsage)
		return nil
	}
	if len(args) != 1 || args[0] != "setup" {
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
	other, err := askSetup("Paste the other computer's public line", "")
	if err != nil {
		return err
	}
	peer, err := choices.pair(ready, other)
	if err != nil {
		return err
	}
	if err := peer.review(); err != nil {
		return err
	}
	if err := peer.apply(); err != nil {
		return err
	}
	fmt.Printf("\nLinked %s to %s. Run each command in its own terminal.\namq-link up\namq-bridge up --root %s --link\n", choices.host, peer.binding.Host, shellQuoteDialArg(path))
	return nil
}

func setupTerminal() error {
	_, pinned := os.LookupEnv(sessionpin.EnvMe)
	if pinned || sessionguard.InAgentSession() {
		return errors.New("run link setup in an unpinned owner terminal outside an agent session")
	}
	in, err := os.Stdin.Stat()
	if err != nil {
		return err
	}
	for _, f := range []*os.File{os.Stdin, os.Stdout, os.Stderr} {
		st, err := f.Stat()
		if err != nil || !term.IsTerminal(int(f.Fd())) || !os.SameFile(in, st) {
			return errors.New("link setup requires one owner terminal with no redirection")
		}
	}
	return nil
}

func askSetup(prompt, def string) (string, error) {
	if def != "" {
		prompt += " [" + def + "]"
	}
	if _, err := fmt.Print(prompt + ": "); err != nil {
		return "", err
	}
	line, err := bufio.NewReaderSize(os.Stdin, maxOfferLine+2).ReadSlice('\n')
	if errors.Is(err, io.EOF) {
		return "", errors.New("setup stopped before confirmation")
	}
	if err != nil || len(line) > maxOfferLine+1 {
		return "", errors.New("expected one complete line of at most 1000 bytes")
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
	if c.host == "" {
		c.host, err = askSetup("Public host name", "")
		if err != nil {
			return c, err
		}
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
			r.Peer, err = askSetup("Relay transport ID", "")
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
		raw, err := askSetup("Addresses to share (host:port, comma separated)", strings.Join(c.routes.Listen, ","))
		if err != nil {
			return err
		}
		c.public = strings.Split(raw, ",")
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
	for _, handle := range strings.Split(c.allow, ",") {
		if fsq.ValidateHandle(handle) != nil || handle == thread.HumanHandle || (!l.fresh && !slices.Contains(strings.Split(l.recipients, ","), handle)) {
			return fmt.Errorf("choose a local agent with a complete mailbox, got %q", handle)
		}
	}
	offer := c.offer(l)
	if err := offer.checkRoute(); err != nil {
		return err
	}
	// Check the exact paste length before creating either fixed-size key.
	if offer.Bridge == "" {
		record := bridge.PublicRecord(c.host, defaultKeyGeneration, make(ed25519.PublicKey, ed25519.PublicKeySize))
		offer.Bridge, err = xferv3.FormatLine(host, record, "", [32]byte{})
		if err != nil {
			return err
		}
	}
	if offer.Transport == "" {
		offer.Transport = strings.Repeat("x", 52)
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
	if l.root.Path == l.root.Base {
		show("Agent lookup covers the base and all valid child sessions.")
	} else {
		show("Agent lookup covers only session %q.", l.root.Scope.Session())
	}
	show("Visible agents: %s. Incoming mail allowed for: %s.", visible, c.allow)
	action := func(existing string) string {
		if existing != "" {
			return "Reuse"
		}
		return "Create"
	}
	show("%s bridge/host-id. %s bridge/identity (bridge key).", action(l.host), action(l.line))
	show("%s %s (transport key). Parent folders are created if missing.", action(l.transport), filepath.Join(dir, linkipc.IdentityName))
	if len(c.public) > 0 {
		show("Listen on %s. Share %s.", strings.Join(c.routes.Listen, ","), strings.Join(c.public, ","))
	}
	if r := c.routes.Relay; r != nil {
		show("Relay %s, TLS name %s, transport ID %s.", r.URL, r.TLSName, r.Peer)
		if r.CAFile != "" {
			show("Use local CA file %q only on this computer.", r.CAFile)
		}
	}
	show("Only after fingerprint approval: bridge/trusted/PEER, bridge/peers/PEER.json,")
	show("bridge/pairing/PEER.lock, %s, and link.json, bindings.json and bindings.lock in %s.", filepath.Join(l.root.Base, "meta", zapgate.WritersLockName), dir)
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
		p.binding.Host, p.binding.Peer, network, p.changes(), p.binding.Host, p.fingerprint); err != nil {
		return err
	}
	return confirmSetup("Do the fingerprints match and do you approve this pairing?")
}
