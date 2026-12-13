package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/remote/codex"
	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	"github.com/avivsinai/agent-message-queue/internal/remote/linkio"
	"github.com/avivsinai/agent-message-queue/internal/remote/machineagent"
	"github.com/avivsinai/agent-message-queue/internal/remote/manifest"
	"github.com/avivsinai/agent-message-queue/internal/remote/pi"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/remote/registry"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/wakelock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// attachReadyTimeout bounds the wait for an endpoint that attach started.
const attachReadyTimeout = 20 * time.Second

// attach binds the session the owner is typing in for the machine agent,
// which gives it a Buzz channel. Typing the command is the sharing choice,
// so the invoking session is
// found exactly, never guessed from a
// discovery list: Claude by its process ancestry, Codex by CODEX_THREAD_ID.
// The machine agent may later restore that share for the same identity and
// the same recorded session id in a new process; it never undoes a detach.
func attach(args []string, stdout, stderr io.Writer, probe ...*jsonProbe) (int, error) {
	fs := flag.NewFlagSet("attach", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c := addCommon(fs, probe...)
	self := fs.Bool("self", false, "bind the session this command runs in")
	nativeMode := fs.Bool("native", false, "drive the exact native session through amq-remote, not the AMQ mailbox")
	me := fs.String("me", os.Getenv(sessionpin.EnvMe), "AMQ handle of this session (default AM_ME)")
	name := fs.String("name", "", "binding name (default <handle>-<project>-<session>, or the native target)")
	linkName := fs.String("link", "", "share this session with the linked server of that name (implies --native)")
	consent := fs.String("consent", "passkey", "with --link: passkey, or local to also confirm each task on this machine")
	tools := fs.String("tools", "read", "with --link: the server tool profile agents in this session may call (default: the server's default profile, else read); empty for none")
	approvals := fs.String("approvals", "terminal", "with --link: what the server sees when a task hits a permission dialog: terminal (default, the dialog is shown nowhere over the link) or link (the server sees the dialog as the task's interaction)")
	if err := fs.Parse(args); err != nil {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "%v", err)
	}
	if fs.NArg() > 0 {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "attach takes no positional arguments (got %q)", fs.Arg(0))
	}
	if !*self {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "attach needs --self")
	}
	linkFlags := false
	toolsGiven := false
	fs.Visit(func(f *flag.Flag) {
		linkFlags = linkFlags || f.Name == "consent" || f.Name == "tools" || f.Name == "approvals"
		toolsGiven = toolsGiven || f.Name == "tools"
	})
	if *linkName == "" && linkFlags {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "--consent, --tools and --approvals apply only with --link")
	}
	if *linkName != "" {
		if err := linkio.ValidName(*linkName); err != nil {
			return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "%v", err)
		}
		// Check the share before anything is attached or written.
		if err := manifest.ValidLinkShare(manifest.LinkShare{Binding: "session", Consent: *consent, Tools: *tools, Approvals: *approvals}); err != nil {
			return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "%v", err)
		}
		*nativeMode = true // a linked server reaches a native session only
	}
	if !*nativeMode {
		return attachMailbox(c.root, strings.TrimSpace(*me), strings.TrimSpace(*name), c.json, stdout, stderr)
	}
	// A linked share runs in the endpoint of the link's root, known once the
	// session is; discovery reads only the session's root (pi), no state dir.
	var stateDir string
	var err error
	if *linkName == "" {
		// A session that is no AMQ participant has no root of its own; the
		// machine root, where the machine agent serves, is its native root.
		// EnsureMachineRoot refuses a symlink anywhere on that path.
		if c.root == "" {
			if c.root, err = binding.EnsureMachineRoot(); err != nil {
				return protocol.ExitActionRequired, err
			}
		}
		if stateDir, err = c.stateDir(); err != nil {
			return protocol.ExitUsage, err
		}
	} else if c.root != "" && !filepath.IsAbs(c.root) {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "--root must be absolute")
	}
	cand, err := findSelf(c.root, stateDir)
	if err != nil {
		return protocol.ExitActionRequired, err
	}
	// The handle's mailbox is in the session's own root, which a link
	// share replaces below with the link's root.
	sessionRoot := c.root
	hookWarning := ""
	if cand.Kind == "claude" {
		if hookWarning, err = requireStopHook(); err != nil {
			return protocol.ExitActionRequired, err
		}
	}
	// The session's own identity is resolved before anything is registered,
	// written or started, so a refusal leaves no side effect.
	want, err := selfNativeSession(cand)
	if err != nil {
		return protocol.ExitActionRequired, err
	}
	if *linkName == "" {
		// A link share binds this session through the link's root; a plain
		// native attach must not add a second binding through another root.
		if b, err := boundElsewhere(c.root, sessionRoot, cand.Target, want); err != nil {
			return protocol.ExitActionRequired, err
		} else if b != nil {
			return protocol.ExitActionRequired, protocol.Refuse(protocol.CodeUnsupported, "this session is attached through %s (binding %s); run amq-remote detach --name %s, then attach --self --native again", b.Root, b.Name, b.Name)
		}
	} else {
		root, err := linkAttachRoot(c, *linkName, cand, want)
		if err != nil {
			return protocol.ExitCode(err), err
		}
		c.root, stateDir = root, filepath.Join(root, stateDirName)
		if err := requireLinkEndpoint(stateDir); err != nil {
			return protocol.ExitActionRequired, err
		}
		pin, err := linkio.LoadPin(stateDir, *linkName)
		if err != nil {
			return protocol.ExitActionRequired, fmt.Errorf("link %s is not linked on this machine (%v); run amq-remote link add again", *linkName, err)
		}
		if !toolsGiven && pin.DefaultToolProfile != "" {
			*tools = pin.DefaultToolProfile
		}
		if err := checkToolProfile(pin, *linkName, *tools); err != nil {
			return protocol.ExitUsage, err
		}
		if *consent == "local" && !linkio.HasLocalKey(stateDir, *linkName) {
			return protocol.ExitActionRequired, protocol.Refuse(protocol.CodeUnsupported, "consent local needs the link's local passkey: run amq-remote link local-key %s first", *linkName)
		}
	}
	var piSeat binding.Seat
	if cand.Kind == "pi" {
		cand, piSeat, err = piThrough(cand, sessionRoot, c.root)
		if err != nil {
			return protocol.ExitActionRequired, err
		}
	}
	reg := ipc.RegisterRequest{Kind: cand.Kind, Target: cand.Target, Config: cand.Config}
	session, err := registerTarget(stateDir, reg)
	if isEndpointUnreachable(err) {
		// No endpoint yet: record the target where startup reads it, then
		// start a supervised endpoint and register again once it answers.
		if _, err = persistAdapter(stateDir, manifest.Adapter{Kind: reg.Kind, Target: reg.Target, Config: reg.Config}); err == nil {
			if err = startEndpoint(c.root, stateDir); err == nil {
				session, err = awaitRegister(stateDir, reg)
			}
		}
	}
	if err != nil {
		return protocol.ExitActionRequired, err
	}
	native, err := nativeSessionOf(stateDir, cand.Target)
	if err != nil {
		return protocol.ExitActionRequired, err
	}
	// The endpoint's answer is checked against the identity resolved above,
	// independently, so a target name reused for another session is never
	// pinned as this one.
	if native != want {
		return protocol.ExitActionRequired, fmt.Errorf("the endpoint's %s is attached to another session; refusing to bind", cand.Target)
	}
	display := cand.Display
	if display == "" {
		display = session.DisplayName
	}
	nb, explicit, codexes := nativeBinding(c.root, stateDir, cand, native, display, *name, *linkName != "", "")
	if cand.Kind == "pi" {
		nb.Seat = piSeat
	}
	inspect := inspectOutsideLock(codexes)
	var reused bool
	publishIdentity := sessionRoot != "" && sessionguard.VerifyEnvPin(filepath.Clean(sessionRoot)) == nil && strings.TrimSpace(*me) != ""
	if publishIdentity {
		admission, gateErr := zapgate.Admit(sessionRoot)
		if gateErr != nil {
			return protocol.ExitActionRequired, gateErr
		}
		defer admission.Release()
	}
	if nb.Name, reused, err = writeBinding(nb, explicit, *linkName != "", inspect); err != nil {
		return protocol.ExitActionRequired, err
	}
	pruneAfterAttach(inspect)
	if publishIdentity {
		recordAttachIdentity(stderr, sessionRoot, strings.TrimSpace(*me), cand.Kind)
	}
	if *linkName != "" {
		if err := shareWithLink(stateDir, *linkName, manifest.LinkShare{Binding: nb.Name, Consent: *consent, Tools: *tools, Approvals: *approvals}); err != nil {
			return protocol.ExitActionRequired, err
		}
		// The summary states the policy the share stored: an empty flag
		// value is terminal, as manifest.ApprovalsTerminal documents.
		storedApprovals := *approvals
		if storedApprovals == "" {
			storedApprovals = manifest.ApprovalsTerminal
		}
		if c.json {
			emitJSON(stdout, withWarning(map[string]any{"connected": true, "name": nb.Name, "root": nb.Root, "target": nb.Target, "link": *linkName, "approvals": storedApprovals}, hookWarning))
			return 0, nil
		}
		say(stdout, "Shared %s (%s) with link %s as %s (consent: %s, tools: %s).", nonEmpty(display, cand.Target), cand.Target, *linkName, nb.Name, *consent, nonEmpty(*tools, "none"))
		say(stdout, "%s", attachApprovalsSentence(storedApprovals, *consent))
		sayWarning(stdout, hookWarning)
		return 0, nil
	}
	v := viewOf(nb, nb.Name, reused)
	v.reviewer = session.ApprovalReviewer
	if c.json {
		out := map[string]any{"connected": true, "name": nb.Name, "root": nb.Root, "target": nb.Target}
		if cand.Kind == harness.Claude {
			out["approval_hook"] = approvalHookState()
		}
		emitJSON(stdout, withWarning(connectedJSON(out, v), hookWarning))
		return 0, nil
	}
	connected(stdout, v)
	sayWarning(stdout, hookWarning)
	return 0, nil
}

// nativeBinding is the binding attach --self --native writes for cand in
// root: the name flagName gives (explicit), else the session's default, with
// the harness, holder, label and identity of the session. It returns the
// Codex view it read, for the write's inspector. cwd is the session's working
// directory when the harness gives none (a Claude session with no registry
// entry, as the approval hook reads it); "" otherwise.
func nativeBinding(root, stateDir string, cand registry.Candidate, native, display, flagName string, link bool, cwd string) (binding.Binding, bool, *codexView) {
	bindName, explicit := nativeBindingName(flagName, cand.Target)
	codexes := newCodexView()
	h := nativeHarness(codexes, cand)
	if h.Cwd == "" {
		h.Cwd = cwd
	}
	place := nonEmpty(display, cand.Target)
	if h.Cwd != "" {
		place = filepath.Base(h.Cwd)
	}
	machine := binding.Machine()
	nb := binding.Binding{Root: root, Target: cand.Target, NativeSession: native, Display: display, Name: bindName,
		Harness: h.Kind, Holder: h.holder(), Label: binding.SessionLabel(h.Kind, place, machine), Machine: machine, AppServer: h.AppServer,
		Transcript: h.Transcript, ConfigDir: sessionConfigDir(h.Kind), Cwd: h.Cwd}
	// The session identity is the harness, root and working directory, so the
	// same session coming back gets its name and channel back. A link
	// share keeps its target-derived identity: the share names its binding,
	// and another process must never take that name over. That holds for a
	// plain attach of a session a link already shares too: it keeps the
	// share's binding as the share made it.
	if !link && h.Cwd != "" && !linkShared(stateDir, nb) {
		nb.Identity = binding.NativeIdentity(h.Kind, root, h.Cwd)
		if !explicit {
			nb.Name = binding.SanitizeName(h.Kind + "-" + filepath.Base(h.Cwd))
		}
	}
	return nb, explicit, codexes
}

// piThrough is cand as the endpoint of driverRoot attaches it, with the
// session's seat. A session in another root than the driver's is named by its
// place, and its config carries its own root.
func piThrough(cand registry.Candidate, sessionRoot, driverRoot string) (registry.Candidate, binding.Seat, error) {
	handle, err := pi.Handle(cand.Config)
	if err != nil {
		return cand, binding.Seat{}, err
	}
	sessionRoot = filepath.Clean(sessionRoot)
	seat := binding.Seat{Root: sessionRoot, Handle: handle}
	if sameRoot(sessionRoot, driverRoot) {
		return cand, seat, nil
	}
	place, session := amqPlace(sessionRoot)
	cand.Target = "pi:" + mailboxBindingName(handle, sessionRoot)
	cand.Config = pi.Config(handle, sessionRoot)
	cand.Display = handle + " · " + place
	if session != "" {
		cand.Display += "/" + session
	}
	return cand, seat, nil
}

// linkAttachRoot is the root attach --self --link shares the session through:
// the root that holds the link. It refuses a session already bound natively
// through another root, because two bindings would route into one session
// through two endpoints.
func linkAttachRoot(c *common, link string, cand registry.Candidate, want string) (string, error) {
	root, _, err := c.resolveLink(link)
	if err != nil {
		return "", err
	}
	if b, err := boundElsewhere(root, c.root, cand.Target, want); err != nil {
		return "", err
	} else if b != nil {
		return "", protocol.Refuse(protocol.CodeUnsupported, "this session is attached through %s (binding %s); run amq-remote detach --self, then attach --self --link %s again", b.Root, b.Name, link)
	}
	if m, err := binding.MachineRoot(); err == nil && sameRoot(root, m) {
		if _, err := binding.EnsureMachineRoot(); err != nil {
			return "", err
		}
	}
	return root, nil
}

// boundElsewhere returns a native binding of the session (sessionRoot,
// target and native) that another root than root drives, or nil.
// binding.Same treats two roots as two sessions, so without this check one
// session would keep two routed bindings, one through each root's endpoint.
func boundElsewhere(root, sessionRoot, target, native string) (*binding.Binding, error) {
	all, err := binding.List()
	if err != nil {
		return nil, err
	}
	for _, b := range all {
		if b.Serves(sessionRoot, target, native) && !sameRoot(b.Root, root) {
			return &b, nil
		}
	}
	return nil, nil
}

// checkToolProfile refuses a --tools profile the link's server does not
// grant, when its link info lists the profiles it grants. No --tools needs
// no profile.
func checkToolProfile(pin linkio.Pin, link, tools string) error {
	if pin.ToolProfiles == nil || tools == "" || slices.Contains(*pin.ToolProfiles, tools) {
		return nil
	}
	if len(*pin.ToolProfiles) == 0 {
		return protocol.Refuse(protocol.CodeInvalid, "link %s's server grants no tool profiles; use --tools \"\"", link)
	}
	return protocol.Refuse(protocol.CodeInvalid, "link %s's server grants tool profiles %s; --tools %s is not one of them", link, strings.Join(*pin.ToolProfiles, ", "), tools)
}

// attachMailbox binds this session's AMQ handle for the machine agent.
// Each owner message in the session's channel becomes an AMQ message to the
// handle; no endpoint, hook, or wake is
// required, because noticing the message is
// the handle owner's business.
func attachMailbox(root, handle, name string, asJSON bool, stdout, stderr io.Writer) (int, error) {
	b, name, reused, err := bindMailbox(root, handle, name, stderr, false, "")
	if err != nil {
		if protocol.RefusalCode(err) == protocol.CodeInvalid {
			return protocol.ExitUsage, err
		}
		return protocol.ExitActionRequired, err
	}
	v := viewOf(b, name, reused)
	if asJSON {
		out := map[string]any{"connected": true, "name": name, "root": root, "handle": handle}
		if b.Harness == harness.Claude {
			out["approval_hook"] = approvalHookState()
		}
		emitJSON(stdout, connectedJSON(out, v))
		return 0, nil
	}
	connected(stdout, v)
	return 0, nil
}

// bindMailbox writes the mailbox binding of handle in root, the AMQ session
// this process runs in, as attach --self makes it: the session pin must name
// root, the Buzz handle joins the root's roster, and the harness found above
// this process is the holder. It returns the binding as built, the name
// written and whether the session already held it. The approval hook calls
// it for an AMQ session that no binding serves yet, with fromHook: then a
// session whose process the owner detached gets nothing (ownerDetached).
// transcript is the session's transcript as the hook was told it; "" lets
// the harness registry name it.
func bindMailbox(root, handle, name string, stderr io.Writer, fromHook bool, transcript string) (b binding.Binding, written string, reused bool, err error) {
	if root == "" || handle == "" {
		return b, "", false, errors.New("this session is not an AMQ participant (AM_ROOT and AM_ME are unset); join AMQ, or use attach --self --native")
	}
	if !filepath.IsAbs(root) {
		return b, "", false, protocol.Refuse(protocol.CodeInvalid, "--root must be absolute")
	}
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		return b, "", false, fmt.Errorf("AMQ root %s is not a directory", root)
	}
	// The inherited session pin must name this root, exactly as a direct
	// amq-acp mailbox checks it.
	if err := sessionguard.VerifyEnvPin(filepath.Clean(root)); err != nil {
		return b, "", false, err
	}
	explicit := name != ""
	if !explicit {
		name = mailboxBindingName(handle, root)
	}
	codexes := newCodexView()
	h := detectHarness(codexes, root, handle)
	project, session := amqPlace(root)
	machine := binding.Machine()
	b = binding.Binding{Carrier: binding.CarrierMailbox, Root: root, Handle: handle, Display: handle, Name: name,
		Harness: h.Kind, Holder: h.holder(), Label: binding.SessionLabel(handle, strings.TrimSuffix(project+"/"+session, "/"), machine), Machine: machine,
		AppServer: h.AppServer, Transcript: nonEmpty(transcript, h.Transcript), ConfigDir: sessionConfigDir(h.Kind), HarnessSession: h.Session}
	if fromHook {
		if err := ownerDetached(b); err != nil {
			return b, "", false, err
		}
	}
	admission, gateErr := zapgate.Admit(root)
	if gateErr != nil {
		return b, "", false, gateErr
	}
	defer admission.Release()
	if err := listBuzzInRoster(root); err != nil {
		return b, "", false, err
	}
	inspect := inspectOutsideLock(codexes)
	written, reused, err = writeBinding(b, explicit, false, inspect)
	if err != nil {
		return b, "", false, err
	}
	pruneAfterAttach(inspect)
	recordAttachIdentity(stderr, root, handle, h.Kind)
	return b, written, reused, nil
}

// sessionConfigDir is the Claude configuration directory of the session
// this process runs in, for a Claude session: attach --self and the approval
// hook both run inside it, so they inherit its CLAUDE_CONFIG_DIR. Other
// harnesses, and a directory that does not resolve to an absolute path,
// get "".
func sessionConfigDir(kind string) string {
	if kind != harness.Claude {
		return ""
	}
	home, _ := os.UserHomeDir()
	if dir := harness.ClaudeConfigDir(home); filepath.IsAbs(dir) {
		return filepath.Clean(dir)
	}
	return ""
}

func emitJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

// listBuzzInRoster adds the Buzz agent's handle to the root's config.json
// agents list, so a reply to a Buzz DM routes without an "unregistered"
// warning or a --strict refusal. A root with no config.json is left as it is,
// and a handle already listed is a no-op.
// Only the mailbox attach calls it. The root is opened once as a capability,
// authenticated against the inherited session pin, and updated through that
// same capability, so a directory swapped in after the check is never written.
func listBuzzInRoster(root string) error {
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return err
	}
	dr, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return err
	}
	defer func() { _ = dr.Close() }()
	if err := sessionguard.VerifyEnvPinOn(dr); err != nil {
		return err
	}
	if _, err := dr.ReadFile("meta/config.json"); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	_, err = config.EnsureAgentOn(dr, "buzz")
	return err
}

// nativeBindingName is the binding name for a native attach and whether the
// caller chose it. The name and the choice come from one trimmed value, so a
// whitespace-only --name is the default, never an explicit replacement.
func nativeBindingName(flagValue, target string) (string, bool) {
	trimmed := strings.TrimSpace(flagValue)
	return nonEmpty(trimmed, binding.SanitizeName(target)), trimmed != ""
}

// writeBinding adds the named binding, removes any other binding for the
// same session, so one session is one Buzz agent, and returns the name
// written and whether this session already held that name. A defaulted name
// never replaces another session's binding; an explicit --name is the
// caller's choice and replaces. A defaulted name is the
// session's own: the name its identity already holds, else the first of
// b.Name, b.Name-2, ... that no other session holds (binding.WriteSession).
//
// With followLink (attach --self --link), the name also moves to b when it
// pins the same root and target under another native session: the share
// keeps its name after a session change. attach reaches this write only after
// the endpoint confirmed the target is attached
// to b's session, and one target reports one native session, so the old
// session is no longer the attached one. An old session resumed in another
// process is another target, so another default name.
func writeBinding(b binding.Binding, explicitName, followLink bool, inspect binding.Inspector) (name string, reused bool, err error) {
	switch {
	case explicitName:
		reused = heldBySession(b)
		err = binding.WriteNamed(b)
	case followLink:
		reused = heldBySession(b)
		err = binding.WriteNamedIf(b, func(old binding.Binding) bool { return old.Same(b) || movedTarget(old, b) })
	default:
		b.Name, reused, err = binding.WriteSession(b, b.Name, inspect)
	}
	if err != nil {
		return "", false, err
	}
	_, err = binding.Retire(binding.RemovedMoved, func(o binding.Binding) bool { return o.Same(b) && o.Name != b.Name })
	return b.Name, reused, err
}

// heldBySession reports whether b's session already held the name b.Name,
// as a binding or a tombstone, so its channel comes back. It is a report read
// before the write, not a lock.
func heldBySession(b binding.Binding) bool {
	ours := func(o binding.Binding) bool {
		return o.Same(b) || o.SessionIdentity() == b.SessionIdentity() || movedTarget(o, b)
	}
	if o, err := binding.ReadNamed(b.Name); err == nil {
		return ours(o)
	}
	tombs, _ := binding.Tombstones()
	for _, t := range tombs {
		if t.Name == b.Name {
			return ours(t)
		}
	}
	return false
}

// movedTarget reports whether old pins the same root and native target as b
// under another native session. movedTarget compares native bindings only.
func movedTarget(old, b binding.Binding) bool {
	return !old.Mailbox() && !b.Mailbox() && filepath.Clean(old.Root) == filepath.Clean(b.Root) &&
		old.Target == b.Target && old.NativeSession != b.NativeSession
}

// mailboxBindingName is the default binding name of a mailbox session:
// <handle>-<project>-<session> for an AMQ root <project>/.agent-mail/<session>,
// so two AMQ sessions of one project never compute the same name, else
// <handle>-<project>.
func mailboxBindingName(handle, root string) string {
	project, session := amqPlace(root)
	return binding.SanitizeName(strings.Join([]string{handle, project, session}, "-"))
}

// amqPlace is the project and AMQ session of a root
// <project>/.agent-mail/<session>. A root outside that layout has no session,
// and its base name is the project.
func amqPlace(root string) (project, session string) {
	for dir := filepath.Clean(root); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if filepath.Base(dir) == ".agent-mail" {
			return filepath.Base(filepath.Dir(dir)), session
		}
		session = filepath.Base(dir)
	}
	return filepath.Base(root), ""
}

// harnessSession is what attach knows of the harness a session runs in.
type harnessSession struct {
	Kind string // claude, codex or pi; empty when not detected
	PID  int    // the harness process; 0 when not known
	Cwd  string // the session's working directory; empty when not known
	// Transcript is a Claude session's transcript or a Codex thread's
	// rollout file; empty when not known.
	Transcript string
	// Session is a pi chat's session id as its bridge publishes it; empty
	// for other harnesses and when not known.
	Session string
	// Holder is the exact identity captured while proving a Codex ancestor.
	Holder launch.HolderIdentity
	// AppServer is a Codex session's thread, which proves its liveness in
	// place of a process.
	AppServer binding.AppServerThread
}

// holder is the recorded identity of the harness process, or zero when it
// cannot be read, which leaves the session's liveness unknown.
func (h harnessSession) holder() launch.HolderIdentity {
	if h.Holder.PID > 0 {
		return h.Holder
	}
	if h.PID <= 0 {
		return launch.HolderIdentity{}
	}
	id, err := launch.HolderOf(h.PID)
	if err != nil {
		return launch.HolderIdentity{}
	}
	return id
}

// nativeHarness is the harness of a native session, with the session's own
// working directory, never that of the tool call attach runs in: a Claude
// session's from its registry entry, a pi session's from its process, and a
// Codex thread's from the app-server daemon. A Codex thread runs in that
// daemon, so it has no session process; its thread is recorded instead.
func nativeHarness(codexes *codexView, cand registry.Candidate) harnessSession {
	h := harnessSession{Kind: cand.Kind, PID: candidatePID(cand)}
	switch cand.Kind {
	case "claude":
		if s, err := claudeSession(h.PID); err == nil {
			h.Cwd, h.Transcript = s.Cwd, s.Transcript
		}
	case "pi":
		h.Cwd, _ = processCwd(h.PID)
	case "codex":
		var cfg struct {
			Socket string `json:"socket"`
			Thread string `json:"thread"`
		}
		if json.Unmarshal(cand.Config, &cfg) == nil && cfg.Socket != "" && cfg.Thread != "" {
			h.AppServer = loadedThread(codexes, cfg.Socket, cfg.Thread)
			h.Cwd, h.Transcript, _ = codexThreadCwd(cfg.Socket, cfg.Thread)
		}
	}
	return h
}

// Harness inspection reads ~/.claude, the app-server daemon, and other
// processes. They are variables so tests read none of them.
var (
	claudeSession      = claude.SessionForPID
	processCwd         = launch.ProcessCwd
	codexThreadCwd     = codex.ThreadCwd
	codexRollout       = homeCodexRollout
	codexHolderRollout = codex.HolderRollout
	codexLoadedThreads = func(sock string) ([]string, error) { return codex.LoadedThreadsWithin(sock, 2*time.Second) }
	codexDefaultSocket = codex.DefaultControlSocket
	codexDaemonPID     = codex.DaemonPID
	processHolder      = launch.HolderOf
	processExecutable  = launch.ProcessExecutable
	processArgs        = launch.ProcessArgs
)

// homeCodexRollout is the rollout file of a plain Codex TUI thread under
// $CODEX_HOME, else ~/.codex.
func homeCodexRollout(thread string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return codex.Rollout(harness.CodexHome(home), thread)
}

// codexView asks each Codex app-server daemon at most once per command:
// one daemon pid and one loaded-thread list per socket, reused by every
// binding and by the attaching session.
type codexView = codex.View

func newCodexView() *codexView { return codex.NewView(codexLoadedThreads, codexDaemonPID) }

// loadedThread is the thread to record for a Codex session: the thread with
// the daemon process that has it loaded now. Unless that daemon confirms the
// thread is loaded, it records nothing, and the session's liveness stays
// unknown: the session may run on another app-server, which this daemon
// does not answer for.
func loadedThread(codexes *codexView, sock, thread string) binding.AppServerThread {
	daemon, err := daemonHolder(codexes, sock)
	if err != nil {
		return binding.AppServerThread{}
	}
	if loaded, err := codexes.LoadedThreads(sock); err != nil || !slices.Contains(loaded, thread) {
		return binding.AppServerThread{}
	}
	return binding.AppServerThread{Socket: sock, Thread: thread, Daemon: daemon}
}

// daemonHolder is the identity of the daemon process serving sock.
func daemonHolder(codexes *codexView, sock string) (launch.HolderIdentity, error) {
	pid, err := codexes.DaemonPID(sock)
	if err != nil {
		return launch.HolderIdentity{}, err
	}
	return processHolder(pid)
}

// inspectOutsideLock runs codexView.Liveness for each current binding that names a
// Codex thread, before the binding lock is taken, and returns an inspector
// for use under the lock. That inspector reuses those results for a binding
// that is still exactly as inspected and reads every other binding without
// a harness, so no daemon is dialed while the lock is held, and a binding
// that changed meanwhile is unknown.
func inspectOutsideLock(codexes *codexView) binding.Inspector {
	type result struct {
		b        binding.Binding
		state    binding.State
		evidence string
	}
	inspected := map[string]result{}
	all, _ := binding.List()
	for _, b := range all {
		if b.AppServer.Thread != "" {
			state, evidence := codexes.Liveness(b)
			if state == binding.Live {
				b = followDaemon(codexes, b)
			}
			inspected[b.Name] = result{b, state, evidence}
		}
	}
	return func(b binding.Binding) (binding.State, string) {
		if b.AppServer.Thread == "" {
			return b.Liveness()
		}
		if r, ok := inspected[b.Name]; ok && r.b == b {
			return r.state, r.evidence
		}
		return binding.Unknown, "binding changed after it was inspected"
	}
}

// followDaemon records the daemon process that has b's thread loaded now,
// when it is not the recorded one: the thread moved to a restarted daemon (a
// Codex update restarts it), and only the daemon that has the thread can
// later prove it ended. The binding is rewritten only if it is still exactly
// b, and the binding as it is afterwards is returned.
func followDaemon(codexes *codexView, b binding.Binding) binding.Binding {
	pid, err := codexes.DaemonPID(b.AppServer.Socket)
	if err != nil || pid == b.AppServer.Daemon.PID {
		return b
	}
	daemon, err := processHolder(pid)
	if err != nil {
		return b
	}
	now := b
	now.AppServer.Daemon = daemon
	written, replaced, err := binding.Replace(b, now)
	if err != nil || !replaced {
		return b
	}
	return written
}

// linkShared reports whether a link share of the root at stateDir names a
// binding of b's own session.
func linkShared(stateDir string, b binding.Binding) bool {
	f, err := manifest.Load(manifest.DefaultPath(stateDir))
	if err != nil {
		// An unreadable manifest may hold a share of this session (a
		// missing one loads empty): keep the target identity rather than
		// move the share's name.
		return true
	}
	shared := map[string]bool{}
	for _, l := range f.Links {
		for _, sh := range l.Shares {
			shared[sh.Binding] = true
		}
	}
	all, _ := binding.List()
	for _, o := range all {
		if shared[o.Name] && o.Same(b) {
			return true
		}
	}
	return false
}

// detectHarness finds the harness a mailbox attach runs in: Codex by
// CODEX_THREAD_ID and its daemon or invoking process, Claude by the registry
// entry of an ancestor process, and any other harness by the owner its wake
// recorded for root and handle. A session it cannot detect is still
// attached, with no harness or holder. It is a variable because it runs ps
// and reads the Claude registry; tests replace it.
var detectHarness = currentHarness

func currentHarness(codexes *codexView, root, handle string) harnessSession {
	if thread := strings.TrimSpace(os.Getenv("CODEX_THREAD_ID")); thread != "" {
		h := harnessSession{Kind: "codex"}
		if sock, err := codexDefaultSocket(); err == nil {
			h.AppServer = loadedThread(codexes, sock, thread)
			if h.AppServer.Thread != "" {
				h.Cwd, h.Transcript, _ = codexThreadCwd(sock, thread)
				return h
			}
		}
		ancestors, err := ancestorPIDs()
		if err != nil {
			return h
		}
		for _, pid := range ancestors {
			holder, err := processHolder(pid)
			if err != nil {
				continue
			}
			executable, err := processExecutable(pid)
			if err != nil {
				continue
			}
			facts, known := harness.ForExecutable(executable)
			if !known || facts.Name != harness.Codex {
				continue
			}
			// A shared app-server may outlive every thread it hosted. Its
			// command can follow global flags, so reject that argv token
			// anywhere rather than mistake the daemon for one session.
			args, err := processArgs(pid)
			if err != nil || len(args) == 0 || slices.Contains(args[1:], "app-server") || !launch.RunsUnderProcess(holder) {
				continue
			}
			h.PID, h.Holder = pid, holder
			h.Transcript = codexRollout(thread)
			if h.Transcript == "" {
				h.Transcript = codexHolderRollout(holder)
			}
			return h
		}
		return h
	}
	ancestors, _ := ancestorPIDs()
	for _, pid := range ancestors {
		if s, err := claudeSession(pid); err == nil {
			return harnessSession{Kind: "claude", PID: pid, Cwd: s.Cwd, Transcript: s.Transcript}
		}
	}
	return wakeOwnerSession(root, handle)
}

// wakeOwnerSession proves the process `coop exec` became for root and
// handle, which the wake lock records, as the session's holder: that
// process still has the recorded identity and this attach runs under it.
// When the harness execs directly (pi does), the holder is the harness; a
// wrapper that forks is the holder itself, and the binding follows the
// wrapper's lifetime. Without a recorded owner the holder stays unknown.
// The holder is pi when the handle's live pi bridge runs in it, and the
// session is the pi session id that bridge publishes.
func wakeOwnerSession(root, handle string) harnessSession {
	owner, ok := wakelock.ReadOwner(root, handle)
	if !ok {
		return harnessSession{}
	}
	cur, err := processHolder(owner.PID)
	// The lock records no pid namespace, so WakeOwner gives a candidate only
	// on Darwin, which has none: both namespaces are empty there.
	if err != nil || cur.ProcessStart != owner.ProcessStart || cur.BootID != owner.BootID ||
		cur.PIDNamespace != owner.PIDNamespace || !launch.RunsUnderProcess(cur) {
		return harnessSession{}
	}
	h := harnessSession{PID: cur.PID, Holder: cur}
	if pid, session, _, ok := pi.LiveBridge(root, handle, time.Now()); ok && pid == cur.PID {
		h.Kind, h.Session = "pi", session
	}
	return h
}

// pruneAfterAttach prunes the bindings of ended sessions once attach has
// written its own, so the write sees an ended binding of its own identity
// and takes its name back. The attach has succeeded by then,
// so a failed prune is left to the next attach or `bindings`, which reports it.
func pruneAfterAttach(inspect binding.Inspector) { _, _ = binding.PruneEnded(inspect) }

// bindingRow is one bound session as `bindings` reports it.
type bindingRow struct {
	Name     string        `json:"name"`
	Label    string        `json:"label,omitempty"`
	State    binding.State `json:"state"`
	Evidence string        `json:"evidence"`
	Root     string        `json:"root"`
	Handle   string        `json:"handle,omitempty"`
	Target   string        `json:"target,omitempty"`
	// Channel and ChannelName are the machine agent's channel for the
	// session, when it has a record of one.
	Channel     string `json:"channel,omitempty"`
	ChannelName string `json:"channel_name,omitempty"`
	// ChannelWith is the binding whose channel this session uses, for a
	// native binding of a session that a mailbox binding also serves.
	ChannelWith        string `json:"channel_with,omitempty"`
	TerminalOnlyReason string `json:"terminal_only_reason,omitempty"`
	// Dialogs are the session's permission dialogs not yet resolved.
	Dialogs []dialogRow `json:"dialogs,omitempty"`
}

// dialogRow is one unresolved dialog: open, or answered and waiting for the
// session to apply the answer. Posted is true once the machine agent posted it.
type dialogRow struct {
	ID       string       `json:"id"`
	Tool     string       `json:"tool"`
	Phase    dialog.Phase `json:"phase"`
	Posted   bool         `json:"posted"`
	OpenedAt time.Time    `json:"opened_at"`
}

// openDialogs lists the unresolved dialogs of binding name, oldest first,
// without creating its dialogs directory.
func openDialogs(name string) []dialogRow {
	root, err := dialog.Root()
	if err != nil {
		return nil
	}
	dir := filepath.Join(root, name)
	reqs, _ := dialog.Requests(dir)
	var rows []dialogRow
	for _, r := range reqs {
		phase, _, _, _, err := dialog.Lookup(dir, r.ID)
		if err != nil || phase == dialog.PhaseResolved {
			continue
		}
		rows = append(rows, dialogRow{ID: r.ID, Tool: r.Tool, Phase: phase, Posted: machineagent.DialogPosted(name, r.ID), OpenedAt: r.OpenedAt})
	}
	return rows
}

// bindings lists the machine agent and the bound sessions with their
// liveness and channels (/amq-remote status), after it prunes the ones proven
// ended. A session whose liveness is unknown is listed and kept, with the
// command that removes it.
func bindings(args []string, stdout io.Writer, probe ...*jsonProbe) (int, error) {
	fs := flag.NewFlagSet("bindings", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c := addCommon(fs, probe...)
	if err := fs.Parse(args); err != nil {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "%v", err)
	}
	if fs.NArg() > 0 {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "bindings takes no positional arguments (got %q)", fs.Arg(0))
	}
	inspect := inspectOutsideLock(newCodexView())
	pruned, err := binding.PruneEnded(inspect)
	if err != nil {
		return protocol.ExitActionRequired, err
	}
	all, err := binding.List()
	if err != nil {
		return protocol.ExitActionRequired, err
	}
	now := time.Now()
	machine := machineOf(now)
	rows := make([]bindingRow, 0, len(all))
	var unknown []string
	width := 0
	for _, b := range all {
		state, evidence := inspect(b)
		row := bindingRow{Name: b.Name, Label: b.Label, State: state, Evidence: evidence, Root: b.Root, Handle: b.Handle, Target: b.Target,
			Dialogs: openDialogs(b.Name)}
		if ch, ok := machineagent.MachineChannelOf(b); ok {
			row.Channel, row.ChannelName = ch.State, ch.Name
		}
		if with, shared := binding.SharedChannel(b, all, inspect); shared && row.Channel == "" {
			row.ChannelWith = with.Name
		}
		if b.Harness == "codex" && b.Carrier == binding.CarrierMailbox && b.AppServer.Thread == "" {
			reason, err := launch.CodexTerminalOnlyReason(b.Root, b.Handle)
			if err != nil {
				reason = "AMQ cannot read this seat's approval capability"
			}
			row.TerminalOnlyReason = reason
		}
		rows = append(rows, row)
		if state == binding.Unknown {
			unknown = append(unknown, b.Name)
		}
		width = max(width, len([]rune(nonEmpty(b.Label, b.Name))))
	}
	if c.json {
		if pruned == nil {
			pruned = []string{}
		}
		emitJSON(stdout, map[string]any{"bindings": rows, "pruned": pruned, "machine": machine.State})
		return 0, nil
	}
	switch name := nonEmpty(machine.Display, "AMQ Remote @ "+binding.Machine()); {
	case machine.serves():
		say(stdout, "Machine agent: %s (running in amq-remote serve)", name)
	case machine.State != agentMissing:
		say(stdout, "Machine agent: %s (not running: %s)", name, strings.TrimSuffix(machine.notServingLine(), "."))
	}
	if len(rows) == 0 {
		say(stdout, "No session is connected.")
	}
	for _, r := range rows {
		line := fmt.Sprintf("%-*s  %-7s  %s", width, nonEmpty(r.Label, r.Name), r.State, r.Name)
		if r.State != binding.Live {
			line += ": " + r.Evidence
		}
		if r.Channel != "" {
			line += fmt.Sprintf("  channel %s %q", r.Channel, r.ChannelName)
		}
		if r.ChannelWith != "" {
			line += "  channel with " + r.ChannelWith
		}
		if r.TerminalOnlyReason != "" {
			line += ": Buzz approvals: terminal only: " + r.TerminalOnlyReason
		}
		if n := len(r.Dialogs); n > 0 {
			d := r.Dialogs[0] // openDialogs lists the oldest first
			what := fmt.Sprintf("%s %s (%s)", d.Phase, heldTime(now.Sub(d.OpenedAt).Seconds()), cmp.Or(d.Tool, "question"))
			if n == 1 {
				line += "  dialog " + what
			} else {
				line += fmt.Sprintf("  %d dialogs, oldest %s", n, what)
			}
		}
		say(stdout, "%s", line)
	}
	if len(pruned) > 0 {
		say(stdout, "Pruned ended sessions: %s.", strings.Join(pruned, ", "))
	}
	if hint := unknownHint(unknown); hint != "" {
		say(stdout, "%s", hint)
	}
	return 0, nil
}

// detach ends bindings. It needs a scope: --self unbinds only the binding
// that names this session, so one session's off never unbinds another;
// --name unbinds the binding of that name; --all unbinds every binding.
func detach(args []string, stdout, stderr io.Writer, probe ...*jsonProbe) (int, error) {
	fs := flag.NewFlagSet("detach", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c := addCommon(fs, probe...)
	self := fs.Bool("self", false, "unbind only if this session is the bound one")
	name := fs.String("name", "", "unbind only the binding with this name")
	all := fs.Bool("all", false, "unbind every binding")
	if err := fs.Parse(args); err != nil {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "%v", err)
	}
	if fs.NArg() > 0 {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "detach takes no positional arguments (got %q)", fs.Arg(0))
	}
	*name = strings.TrimSpace(*name)
	scopes := 0
	for _, set := range []bool{*self, *name != "", *all} {
		if set {
			scopes++
		}
	}
	if scopes != 1 {
		return protocol.ExitUsage, protocol.Refuse(protocol.CodeInvalid, "detach needs exactly one of --self, --name <name> or --all")
	}
	var match, ended func(binding.Binding) bool
	if *self {
		var code int
		var err error
		if match, code, err = selfMatch(c); err != nil {
			return code, err
		}
		ended = selfEnded(c, match)
	}
	if *name != "" {
		match = func(b binding.Binding) bool { return b.Name == *name }
	} else if match == nil {
		match = func(binding.Binding) bool { return true }
	}
	if ended == nil {
		ended = match
	}
	// The roots are resolved before anything is detached, so a root that
	// cannot be resolved refuses with no change.
	roots, err := c.linkRoots()
	if err != nil {
		return protocol.ExitActionRequired, err
	}
	// A session the machine agent serves stops taking messages in its
	// channel as soon as the binding is gone; the machine agent archives the
	// channel after that.
	channel := false
	var removed, keptOff []string
	removed, keptOff, err = binding.Detach(func(b binding.Binding) bool {
		if !match(b) {
			return false
		}
		_, has := machineagent.MachineChannelOf(b)
		channel = channel || has
		return true
	}, ended)
	if err != nil {
		return protocol.ExitActionRequired, err
	}
	// A named detach also drops a share entry that no binding backs: such an
	// entry can never be shared again, and nothing else removes it.
	gone := slices.Concat(removed, keptOff)
	if *name != "" {
		gone = append(gone, *name)
	}
	unshared, err := removeDetachedLinkShares(roots, gone)
	if err != nil {
		return protocol.ExitActionRequired, fmt.Errorf("the session is detached, but its link share entry was not removed: %w", err)
	}
	if err := removeDetachedAdapters(gone, stderr); err != nil {
		return protocol.ExitActionRequired, fmt.Errorf("the session is detached, but its manifest entry was not removed: %w", err)
	}
	if c.json {
		if removed == nil {
			removed = []string{}
		}
		out := map[string]any{"removed": removed}
		if len(keptOff) > 0 {
			out["kept_off"] = keptOff
		}
		if len(removed) == 0 && len(keptOff) == 0 && unshared {
			out["share_removed"] = true
		}
		emitJSON(stdout, out)
		return 0, nil
	}
	if len(removed) == 0 && len(keptOff) > 0 {
		say(stdout, "Kept off: %d (already ended).", len(keptOff))
		return 0, nil
	}
	if len(removed) == 0 && unshared {
		say(stdout, "Not connected. Removed its link share entry.")
		return 0, nil
	}
	if len(removed) == 0 {
		say(stdout, "Not connected.")
		return 0, nil
	}
	if channel {
		say(stdout, "Disconnected. The session keeps running; its channel stops taking messages now.")
		return 0, nil
	}
	say(stdout, "Disconnected. The session keeps running.")
	return 0, nil
}

// removeDetachedAdapters removes the adapter entry of each native session in
// names from its root's manifest, so serve does not attach it again at its
// next start. names are the sessions this detach turned off and the name the
// user gave, whose tombstone can record an end or no reason. An entry whose
// target a current binding of the same root names stays. An entry that a
// relay share names stays too, with a note on stderr.
func removeDetachedAdapters(names []string, stderr io.Writer) error {
	tombs, err := binding.Tombstones()
	if err != nil {
		return err
	}
	all, err := binding.List()
	if err != nil {
		return err
	}
	for _, t := range tombs {
		if !slices.Contains(names, t.Name) || t.Mailbox() || t.Target == "" {
			continue
		}
		if slices.ContainsFunc(all, func(b binding.Binding) bool {
			return filepath.Clean(b.Root) == filepath.Clean(t.Root) && b.Target == t.Target
		}) {
			continue
		}
		path := manifest.DefaultPath(filepath.Join(t.Root, stateDirName))
		_, err := removeAdapter(path, func(a manifest.Adapter) bool { return a.Target == t.Target })
		if manifest.IsValidation(err) {
			say(stderr, "note: the manifest entry of %s stays: %v", t.Target, err)
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// selfEnded reports whether an ended session's tombstone that match accepts
// is the invoking session's: a native tombstone names its native session
// already; a mailbox tombstone must record the session id this session's
// harness proves on its handle. A session it cannot prove matches no mailbox
// tombstone, so one session's off never turns an earlier session on the same
// handle off.
func selfEnded(c *common, match func(binding.Binding) bool) func(binding.Binding) bool {
	session := ""
	if handle := strings.TrimSpace(os.Getenv(sessionpin.EnvMe)); handle != "" && c.root != "" {
		h := detectHarness(newCodexView(), c.root, handle)
		session = binding.Binding{Transcript: h.Transcript, HarnessSession: h.Session}.RecordedSession()
	}
	return func(t binding.Binding) bool {
		return match(t) && (!t.Mailbox() || session != "" && t.RecordedSession() == session)
	}
}

// selfMatch reports whether a binding is the invoking session's: its
// mailbox binding (AM_ME at the root) or its native binding. A native
// binding made outside AMQ used a fallback root; selfMatch finds it in the
// binding itself, so --self needs no --root.
func selfMatch(c *common) (func(binding.Binding) bool, int, error) {
	if c.root == "" {
		if all, err := binding.List(); err == nil {
			for _, b := range all {
				if !b.Mailbox() {
					c.root = b.Root
					break
				}
			}
		}
	}
	handle := strings.TrimSpace(os.Getenv(sessionpin.EnvMe))
	mailbox := handle != "" && c.root != ""
	mine := binding.Binding{Carrier: binding.CarrierMailbox, Root: c.root, Handle: handle}
	native := func(binding.Binding) bool { return false }
	stateDir, err := c.stateDir()
	if err != nil && !mailbox {
		return nil, protocol.ExitUsage, err
	}
	if err == nil {
		target, id, err := selfIdentity(c.root, stateDir)
		switch {
		case err == nil:
			if native, err = selfNativeMatch(c.root, c.rootSet, target, id); err != nil {
				return nil, protocol.ExitActionRequired, err
			}
		case !mailbox:
			return nil, protocol.ExitActionRequired, err
		}
	}
	return func(b binding.Binding) bool { return (mailbox && mine.Same(b)) || native(b) }, 0, nil
}

// findSelf finds the invoking native session. It is a variable because the
// real search reads the Claude registry and runs ps; tests replace it.
var findSelf = selfCandidate

// claudeStopHookState is the state of the AMQ Stop hook in the user's Claude
// settings. It is a variable so tests never read the real Claude settings.
var claudeStopHookState = func() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return claude.StopHookState(home)
}

// requireStopHook refuses a Claude session whose settings lack the AMQ Stop
// hook: a remote task there is admitted and never completes, so it stays
// running and parks every later task as busy (linked server's first live
// run, amq-remote 0.97.0). attach never edits the Claude settings; it
// names the command that does. A hook that the user settings turn off with
// disableAllHooks is accepted with a warning: a project or managed setting
// may turn hooks back on, and only the user file is read.
func requireStopHook() (warning string, err error) {
	state, err := claudeStopHookState()
	switch {
	case err != nil:
		return "", fmt.Errorf("cannot read the Claude user settings.json to check the AMQ Stop hook: %v; repair it, then attach again", err)
	case state == claude.HookMissing:
		return "", protocol.Refuse(protocol.CodeUnsupported, "the AMQ Stop hook is not installed, so a remote task in this Claude Code session would never finish; run `amq-remote claude install-stop-hook`, then attach again")
	case state == claude.HookDisabled:
		return "the Claude user settings.json sets disableAllHooks, so the AMQ Stop hook runs only if a project or managed setting turns hooks on; otherwise a remote task never finishes", nil
	}
	return "", nil
}

// Approval hook states attach reports (approvalHookState).
const (
	approvalHookOK         = "ok"
	approvalHookMissing    = "missing"
	approvalHookStale      = "stale"
	approvalHookDisabled   = "disabled"
	approvalHookUnreadable = "unreadable"
)

// approvalHookState is the AMQ approval hook in the settings file of the
// Claude session this process runs in: ok (installed; an older ungated form
// still works), missing, stale (not the one entry the installer writes now),
// disabled (the file sets disableAllHooks), or unreadable. It only reads.
func approvalHookState() string {
	home, _ := os.UserHomeDir()
	settings := claude.SettingsPath(home)
	state, err := claude.PermissionHookState(settings)
	switch {
	case err != nil:
		return approvalHookUnreadable
	case state == claude.HookMissing:
		return approvalHookMissing
	case state == claude.HookDisabled:
		return approvalHookDisabled
	}
	switch form, _ := claude.PermissionHookForm(home, settings); form {
	case claude.HookFormCurrent, claude.HookFormUngated:
		return approvalHookOK
	}
	return approvalHookStale
}

// withWarning adds a warning to a JSON result when there is one.
func withWarning(out map[string]any, warning string) map[string]any {
	if warning != "" {
		out["warning"] = warning
	}
	return out
}

// sayWarning prints a warning line when there is one.
func sayWarning(w io.Writer, warning string) {
	if warning != "" {
		say(w, "Warning: %s.", warning)
	}
}

// selfCandidate finds the invoking native session among discovered ones.
func selfCandidate(root, stateDir string) (registry.Candidate, error) {
	cands, diags := registry.Discover(context.Background(), registry.DiscoverRequest{Root: root, StateDir: stateDir})
	if thread := strings.TrimSpace(os.Getenv("CODEX_THREAD_ID")); thread != "" {
		for _, cand := range cands {
			if cand.Kind != "codex" {
				continue
			}
			var cfg struct {
				Thread string `json:"thread"`
			}
			if json.Unmarshal(cand.Config, &cfg) == nil && cfg.Thread == thread {
				return cand, nil
			}
		}
		// A daemon AMQ cannot reach says nothing about the thread: name the
		// failure, not "not loaded". Codex's sandbox denies the daemon socket
		// to a tool call.
		for _, d := range diags {
			switch {
			case d.Kind != "codex":
			case errors.Is(d.Err, fs.ErrPermission):
				return registry.Candidate{}, fmt.Errorf("cannot reach the Codex app-server daemon: %v; a Codex sandbox blocks its socket, so run this command outside the sandbox", d.Err)
			default:
				return registry.Candidate{}, fmt.Errorf("cannot reach the Codex app-server daemon: %v; start it with `codex app-server daemon start`, then Codex with `codex --remote unix://`", d.Err)
			}
		}
		return registry.Candidate{}, fmt.Errorf("codex thread %s is not loaded in the app-server daemon; start Codex with `codex --remote unix://`", thread)
	}
	ancestors, err := ancestorPIDs()
	if err != nil {
		return registry.Candidate{}, err
	}
	for _, pid := range ancestors {
		var matched []registry.Candidate
		for _, cand := range cands {
			if candidatePID(cand) == pid {
				matched = append(matched, cand)
			}
		}
		switch len(matched) {
		case 0:
			continue
		case 1:
			return matched[0], nil
		}
		// Two sessions report the same process: never guess which one this is.
		targets := make([]string, len(matched))
		for i, m := range matched {
			targets[i] = m.Target
		}
		return registry.Candidate{}, fmt.Errorf("ambiguous: %s all report pid %d; refusing to guess", strings.Join(targets, ", "), pid)
	}
	// A Claude session whose sessions could not be listed is named by why.
	for _, d := range diags {
		if d.Kind == "claude" {
			return registry.Candidate{}, fmt.Errorf("cannot identify the session this runs in: list Claude sessions: %v", d.Err)
		}
	}
	return registry.Candidate{}, errors.New("cannot identify the session this runs in; run it from inside a Claude Code, Codex or pi session (a pi session needs AM_ROOT and AM_ME: start pi with amq coop exec)")
}

// candidatePID is the process that runs a candidate's session: Claude's
// from its config, a pi chat's from its bridge's liveness (its tools
// run as children of that process); 0 for kinds found another way.
func candidatePID(cand registry.Candidate) int {
	switch cand.Kind {
	case "claude":
		var cfg struct {
			PID int `json:"pid"`
		}
		if json.Unmarshal(cand.Config, &cfg) == nil {
			return cfg.PID
		}
	case "pi":
		return cand.PID
	}
	return 0
}

// selfNativeMatch matches the native bindings of this session in whatever
// root they were made: attach --link binds through the link's root, not the
// session's own. Only an explicit --root narrows the match; bindings of this
// session in more than one root are refused, naming the roots.
func selfNativeMatch(root string, rootSet bool, target, native string) (func(binding.Binding) bool, error) {
	match := func(b binding.Binding) bool {
		return b.Serves(root, target, native) && (!rootSet || sameRoot(b.Root, root))
	}
	all, err := binding.List()
	if err != nil {
		return nil, err
	}
	var roots []string
	for _, b := range all {
		if match(b) && !slices.ContainsFunc(roots, func(r string) bool { return sameRoot(r, b.Root) }) {
			roots = append(roots, b.Root)
		}
	}
	if len(roots) > 1 {
		return nil, protocol.Refuse(protocol.CodeInvalid, "this session is connected through several roots (%s); run detach --self --root <root> for each", strings.Join(roots, ", "))
	}
	return match, nil
}

// selfIdentity is the invoking session's target and native session. It is a
// variable so detach tests can supply a fixed session instead of the
// machine's ambient one.
var selfIdentity = func(root, stateDir string) (string, string, error) {
	cand, err := selfCandidate(root, stateDir)
	if err != nil {
		return "", "", err
	}
	native, err := selfNativeSession(cand)
	if err != nil {
		return "", "", err
	}
	return cand.Target, native, nil
}

// selfNativeSession resolves the invoking session's native identity without
// the endpoint: the Claude registry entry for its pid, or the Codex thread.
func selfNativeSession(cand registry.Candidate) (string, error) {
	switch cand.Kind {
	case "claude":
		var cfg struct {
			PID int `json:"pid"`
		}
		if err := json.Unmarshal(cand.Config, &cfg); err != nil || cfg.PID <= 0 {
			return "", fmt.Errorf("claude candidate %s has no pid", cand.Target)
		}
		return claude.SessionIDForPID(cfg.PID)
	case "codex":
		var cfg struct {
			Thread string `json:"thread"`
		}
		if err := json.Unmarshal(cand.Config, &cfg); err != nil || cfg.Thread == "" {
			return "", fmt.Errorf("codex candidate %s has no thread", cand.Target)
		}
		return cfg.Thread, nil
	case "pi":
		// Read from the chat's own bridge during discovery.
		if cand.NativeSession == "" {
			return "", fmt.Errorf("the pi bridge of %s publishes no session id; update the pi bridge extension", cand.Target)
		}
		return cand.NativeSession, nil
	}
	return "", fmt.Errorf("cannot verify a %s session", cand.Kind)
}

// ancestorPIDs lists this process's parent chain, nearest first. It is a
// variable that tests replace.
var ancestorPIDs = selfAncestorPIDs

// selfAncestorPIDs reads the chain from the kernel, with each parent's
// identity checked so a reused pid ends the chain instead of joining it.
func selfAncestorPIDs() ([]int, error) {
	var out []int
	for _, h := range launch.Ancestors() {
		out = append(out, h.PID)
	}
	return out, nil
}

func registerTarget(stateDir string, reg ipc.RegisterRequest) (protocol.Session, error) {
	resp, err := ipc.Call(stateDir, ipc.Request{Register: &reg})
	if err != nil {
		return protocol.Session{}, err
	}
	if err := resp.AsError(); err != nil {
		return protocol.Session{}, err
	}
	var s protocol.Session
	if err := json.Unmarshal(resp.Reply, &s); err != nil {
		return protocol.Session{}, err
	}
	return s, nil
}

func awaitRegister(stateDir string, reg ipc.RegisterRequest) (protocol.Session, error) {
	deadline := time.Now().Add(attachReadyTimeout)
	for {
		s, err := registerTarget(stateDir, reg)
		if !isEndpointUnreachable(err) || time.Now().After(deadline) {
			return s, err
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func nativeSessionOf(stateDir, target string) (string, error) {
	resp, err := ipc.Call(stateDir, ipc.Request{Native: &ipc.NativeQuery{TargetID: target}})
	if err != nil {
		return "", err
	}
	if err := resp.AsError(); err != nil {
		return "", err
	}
	var reply ipc.NativeReply
	if err := json.Unmarshal(resp.Reply, &reply); err != nil || reply.NativeSession == "" {
		return "", fmt.Errorf("target %s reports no native session", target)
	}
	return reply.NativeSession, nil
}

// persistAdapter adds a manifest entry for a so a restart attaches it again.
// An existing entry for the target is kept as it is, except that a Claude
// entry moves to the config dir that now holds its pid's session;
// upgraded reports that change. A legacy approve key never makes two
// entries of one session differ.
func persistAdapter(stateDir string, a manifest.Adapter) (upgraded bool, err error) {
	if !lock.AdvisoryLockAvailable() {
		return false, errors.New("refusing to update the manifest without an advisory file lock")
	}
	path := manifest.DefaultPath(stateDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	err = lock.WithExclusiveFileLock(path+".lock", func() error {
		f, err := manifest.Load(path)
		if err != nil {
			return err
		}
		for _, existing := range f.Adapters {
			if existing.Target != a.Target {
				continue
			}
			// The same target name with another kind or config names another
			// session; it is refused, never silently kept.
			if existing.Kind != a.Kind || existing.Epoch != a.Epoch {
				return protocol.Refuse(protocol.CodeInvalid, "manifest already declares %s for another session; refusing", a.Target)
			}
			if sameJSON(existing.Config, a.Config) || a.Kind == "claude" && sameJSON(withoutApprove(existing.Config), withoutApprove(a.Config)) {
				return nil
			}
			// An entry whose config dir holds no registry entry for the pid,
			// while the new config dir holds this session's, is replaced.
			// Anything else names another session.
			if a.Kind != "claude" || !claude.ReplacesEntry(existing.Config, a.Config) {
				return protocol.Refuse(protocol.CodeInvalid, "manifest already declares %s for another session; refusing", a.Target)
			}
			for i := range f.Adapters {
				if f.Adapters[i].Target == a.Target {
					f.Adapters[i].Config = a.Config
				}
			}
			if err := manifest.Validate(f); err != nil {
				return err
			}
			if err := manifest.Write(path, f); err != nil {
				return err
			}
			upgraded = true
			return nil
		}
		f.Adapters = append(f.Adapters, a)
		if err := manifest.Validate(f); err != nil {
			return err
		}
		return manifest.Write(path, f)
	})
	return upgraded, err
}

// liveRegistrar attaches one adapter to the running endpoint the way startup
// attaches manifest entries, after persisting it for restarts.
// A target attached already is built again when its entry moved to another
// config dir, as a restart would; the replaced attachment ends when the
// endpoint unsubscribes it. The target stays due for that rebuild until one
// succeeds: the manifest already holds the new entry, so a retry after a
// failed build reports no change.
func liveRegistrar(root, stateDir, me string, ep *core.Endpoint) ipc.Registrar {
	var mu sync.Mutex
	rebuild := map[string]bool{} // targets whose running attachment predates their entry
	return func(r ipc.RegisterRequest) (protocol.Session, error) {
		mu.Lock()
		defer mu.Unlock()
		a := manifest.Adapter{Kind: r.Kind, Target: r.Target, Config: r.Config, Epoch: r.Epoch}
		upgraded, err := persistAdapter(stateDir, a)
		if err != nil {
			return protocol.Session{}, err
		}
		if upgraded {
			rebuild[r.Target] = true
		}
		if _, ok := ep.AttachmentOf(r.Target); !ok || rebuild[r.Target] {
			out := registry.Build(context.Background(), root, stateDir, me, manifest.File{Adapters: []manifest.Adapter{a}})
			if len(out) != 1 || out[0].Refusal != nil {
				reason := "no adapter built"
				if len(out) == 1 {
					reason = out[0].Refusal.Error()
				}
				return protocol.Session{}, protocol.Refuse(protocol.CodeUnsupported, "attach %s: %s", r.Target, reason)
			}
			ep.Register(out[0].Attachment)
			delete(rebuild, r.Target)
		}
		for _, s := range ep.Sessions() {
			if s.TargetID == r.Target {
				return s, nil
			}
		}
		return protocol.Session{}, protocol.Refuse(protocol.CodeNotFound, "target %s did not attach", r.Target)
	}
}

// withoutApprove is a Claude adapter config without the legacy approve key.
func withoutApprove(config json.RawMessage) json.RawMessage {
	cfg := map[string]any{}
	if len(config) == 0 || json.Unmarshal(config, &cfg) != nil {
		return config
	}
	delete(cfg, "approve")
	out, err := json.Marshal(cfg)
	if err != nil {
		return config
	}
	return out
}

// sameJSON compares two config blocks by value.
func sameJSON(a, b json.RawMessage) bool {
	var va, vb any
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return false
	}
	ja, _ := json.Marshal(va)
	jb, _ := json.Marshal(vb)
	return string(ja) == string(jb)
}

func nonEmpty(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}

// recordAttachIdentity marks handle as observed in root, with the harness
// attach found (other when it found none), in the handle's existing
// mailbox. The root is opened once, authenticated against the inherited
// session pin, and written through that capability, so a directory swapped
// in after the check never receives the record. It is discovery metadata
// only: a failure warns and the attach stands, and a missing mailbox is
// never created.
func recordAttachIdentity(stderr io.Writer, root, handle, kind string) {
	if root == "" || handle == "" {
		return
	}
	record := agentidentity.New(handle, harness.Lookup(kind).Name, "", time.Now())
	err := func() error {
		identity, err := fsq.SnapshotDeliveryRoot(root)
		if err != nil {
			return err
		}
		deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
		if err != nil {
			return err
		}
		defer func() { _ = deliveryRoot.Close() }()
		if err := sessionguard.VerifyEnvPinOn(deliveryRoot); err != nil {
			return err
		}
		// Read prior facts only through the authorized capability. An
		// ambient path may name a different root by this point.
		if previous, err := agentidentity.ReadPinned(deliveryRoot, handle); err == nil && previous.Harness == record.Harness {
			record.Launch = previous.Launch
		}
		return agentidentity.Publish(deliveryRoot, record)
	}()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "warning: cannot record which harness runs as %s: %v\n", handle, err)
	}
}

// attachApprovalsSentence describes where the share's policy and consent allow a dialog to be answered.
func attachApprovalsSentence(approvals, consent string) string {
	if linkTakesAnswers(approvals, consent) {
		return "An eligible permission dialog of a task on this share is shown to the linked server. The owner answers it there with a signature or in the session's terminal; the first answer decides."
	}
	if approvals == manifest.ApprovalsLink {
		return "This share has --approvals link, but consent local takes no signed answer, so the linked server does not see the dialog. Tool approvals are answered in the session's terminal."
	}
	return "Tool approvals for this share are answered in the session's terminal; the linked server cannot answer them, so a task that needs one waits there."
}
