// Command amq-zap moves dirty worktrees between directories or hosts, and
// registers AMQ roots as zap slots that can pause and resume AMQ writes.
//
// Worktree commands:
//
//	amq-zap worktree export --repo DIR [--worktree PATH ...] FILE
//	amq-zap worktree import --repo DIR [--worktree ID ...] --at ID=PATH [--at ID=PATH ...] FILE
//	amq-zap plan ENV --to HOST [--no-handoff SEAT | --no-handoff session/NAME:SEAT]
//	amq-zap seat preview ENV --seat [SESSION/]HANDLE --to HOST/AGENT --worktree REL [--repo ID] [--json]
//
// Slot and offline queue commands:
//
//	amq-zap slot add ENV --root R --workspace DIR --control C --peer HOST
//	amq-zap slot list [--json]
//	amq-zap slot remove ENV [--json]
//	amq-zap pause --root R
//	amq-zap resume --root R
//	amq-zap status --root R [--tx TX]
//	amq-zap pull ENV --from HOST
//	amq-zap push ENV --to HOST [--no-handoff SEAT | --no-handoff session/NAME:SEAT]
//	amq-zap abort --root R TX [--settle-local]
//	amq-zap recover --root R TX
//	amq-zap recover --slot ENV TX
//	amq-zap reclaim [--root R] ENV
//	amq-zap fork --root R ENV --as NEWENV
//	amq-zap reconcile ENV [--archive-all DIGEST | --discharge DIGEST]
//
//	   amq-zap serve --stdio --root R [--peer HOST]
//	   amq-zap root export --root B FILE
//	   amq-zap root import --root B FILE
//	   amq-zap root discard --root B --digest HASH
//
// The worktree artifact is one tar file: manifest.json, bundle.pack (a Git bundle
// carrying the transaction-private refs), and the byte sidecar of every
// exported worktree. Usage errors, including a malformed --at, exit 2;
// typed action refusals are one line and exit 6.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/keepalive/registry"
	"github.com/avivsinai/agent-message-queue/internal/zapfence"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapworktree"
)

func init() {
	zapfence.Register()
}

// version is set at build time with -X main.version; go build without it
// leaves "dev".
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:]))
}

func zapCommandContext() context.Context {
	return zapworktree.WithZapGitConfig(context.Background())
}

func run(args []string) int {
	if len(args) > 0 && args[0] == "--version" {
		fmt.Println(zapVersionText())
		return 0
	}
	if len(args) < 1 {
		zapUsage()
		return 2
	}
	switch args[0] {
	case "reconcile":
		return zapRunReconcile(args[1:])
	case "reclaim", "fork":
		return zapRunRecovery(args)
	case "root":
		return runRoot(args[1:])
	case "serve":
		return zapRunServe(args[1:])
	case "worktree":
		return runWorktree(args[1:])
	case "plan", "slot", "push", "pull", "pause", "resume", "status", "abort", "recover", "seat":
		return runSlot(args)
	default:
		zapUsage()
		return 2
	}
}

func runWorktree(args []string) int {
	if len(args) < 1 {
		zapUsage()
		return 2
	}
	jsonOut := false
	var filtered []string
	for _, arg := range args {
		if arg == "--json" {
			jsonOut = true
			continue
		}
		filtered = append(filtered, arg)
	}
	rest := filtered
	switch {
	case len(rest) > 0 && rest[0] == "export":
		return zapRunExport(rest[1:], jsonOut)
	case len(rest) > 0 && rest[0] == "import":
		return zapRunImport(rest[1:], jsonOut)
	default:
		zapUsage()
		return 2
	}
}

func runSlot(args []string) int {
	jsonOut := false
	var filtered []string
	for _, arg := range args {
		if arg == "--json" {
			jsonOut = true
			continue
		}
		filtered = append(filtered, arg)
	}
	args = filtered
	if len(args) == 0 {
		zapUsage()
		return 2
	}
	switch args[0] {
	case "seat":
		if len(args) > 1 && args[1] == "preview" {
			return zapRunSeatPreview(args[2:], os.Stdout, jsonOut)
		}
		zapUsage()
		return 2
	case "plan":
		return zapRunPlan(args[1:], jsonOut)
	case "slot":
		if len(args) < 2 {
			zapUsage()
			return 2
		}
		switch args[1] {
		case "add":
			return zapRunSlotAdd(args[2:], jsonOut)
		case "list":
			if len(args) != 2 {
				zapUsage()
				return 2
			}
			return zapRunSlotList(jsonOut)
		case "remove":
			return zapRunSlotRemove(args[2:], jsonOut)
		default:
			zapUsage()
			return 2
		}
	case "pull":
		return zapRunPull(args[1:], jsonOut)
	case "push":
		return zapRunPush(args[1:], jsonOut)
	case "pause":
		return zapRunPause(args[1:], jsonOut)
	case "resume":
		return zapRunResume(args[1:], jsonOut)
	case "status", "abort", "recover":
		return zapRunInspection(args[0], args[1:], jsonOut)
	default:
		zapUsage()
		return 2
	}
}

func zapUsageText() string {
	return `usage:
  amq-zap worktree export --repo DIR [--worktree PATH ...] FILE
  amq-zap worktree import --repo DIR [--worktree ID ...] --at ID=PATH [--at ID=PATH ...] FILE
  amq-zap plan ENV --to HOST [--no-handoff SEAT | --no-handoff session/NAME:SEAT]
  amq-zap seat preview ENV --seat [SESSION/]HANDLE --to HOST/AGENT --worktree REL [--repo ID] [--json]
  amq-zap slot add ENV --root R --workspace DIR --control C --peer HOST
  amq-zap slot list [--json]
  amq-zap slot remove ENV [--json]
  amq-zap pull ENV --from HOST
  amq-zap push ENV --to HOST [--no-handoff SEAT | --no-handoff session/NAME:SEAT]
  amq-zap pause --root R
  amq-zap resume --root R
  amq-zap status --root R [--tx TX]
  amq-zap abort --root R TX [--settle-local]       (request pre-grant abort)
  amq-zap recover --root R TX     (resume a durable transfer decision)
  amq-zap recover --slot ENV TX   (resolve R through the local slot registry)
  amq-zap reclaim --root R ENV   (also reclaim ENV, two terminal confirmations)
  amq-zap fork --root R ENV --as NEWENV   (one terminal confirmation)
  amq-zap reconcile ENV [--archive-all DIGEST | --discharge DIGEST]
  amq-zap serve --stdio --root R [--peer HOST]
  amq-zap root export --root B FILE
  amq-zap root import --root B FILE
  amq-zap root discard --root B --digest HASH
  amq-zap --version

Reclaim, fork and reconciliation require typed confirmations for changes.
A usage error exits 2. A typed refusal
prints one line and exits 6.`
}

func zapVersionText() string {
	return "amq-zap " + version
}

func zapUsage() {
	fmt.Fprintln(os.Stderr, zapUsageText())
}

// zapListVar collects repeated flag values.
type zapListVar []string

func (l *zapListVar) String() string { return fmt.Sprint(*l) }
func (l *zapListVar) Set(v string) error {
	*l = append(*l, v)
	return nil
}

func zapRunExport(args []string, jsonOut bool) int {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	repo := fs.String("repo", "", "repository root (required)")
	var worktrees zapListVar
	fs.Var(&worktrees, "worktree", "worktree path to export (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *repo == "" || fs.NArg() != 1 {
		zapUsage()
		return 2
	}
	artifact := fs.Arg(0)
	manifest, err := zapworktree.ZapWorktreeExport(zapCommandContext(), *repo, worktrees, artifact)
	if err != nil {
		return zapReportError(err)
	}
	if jsonOut {
		return zapPrintJSON(manifest)
	}
	for _, entry := range manifest.Worktrees {
		fmt.Printf("exported %s id %s (head %s)\n", entry.Path, entry.ID, shortOID(entry.HeadOID))
	}
	for _, line := range manifest.Omitted {
		fmt.Printf("omitted: %s\n", line)
	}
	fmt.Printf("artifact: %s\n", artifact)
	return 0
}

func zapRunImport(args []string, jsonOut bool) int {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	repo := fs.String("repo", "", "destination repository root (required)")
	var at, worktrees zapListVar
	fs.Var(&at, "at", "place a worktree at PATH: worktree-id=PATH (repeatable; ids print at export)")
	fs.Var(&worktrees, "worktree", "worktree id or recorded path to import (repeatable; default all)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *repo == "" || fs.NArg() != 1 {
		zapUsage()
		return 2
	}
	placements, err := zapParseAt(at)
	if err != nil {
		// A malformed --at is a usage error, not an action refusal: report
		// it at the CLI boundary and exit 2 like every other bad invocation.
		fmt.Fprintln(os.Stderr, err)
		zapUsage()
		return 2
	}
	manifest, err := zapworktree.ZapWorktreeImport(zapCommandContext(), *repo, fs.Arg(0), worktrees, placements)
	if err != nil {
		return zapReportError(err)
	}
	if jsonOut {
		return zapPrintJSON(manifest)
	}
	// The workspace layer returns the picked entries; Path is the actual
	// destination, so the --at placement the user asked for is what prints.
	zapPrintImported(os.Stdout, manifest.Worktrees)
	return 0
}

// zapPrintImported prints one line per imported worktree at its actual
// destination path.
func zapPrintImported(w io.Writer, entries []zapworktree.ZapWorktreeEntry) {
	for _, entry := range entries {
		_, _ = fmt.Fprintf(w, "imported %s (head %s)\n", entry.Path, shortOID(entry.HeadOID))
	}
}

// zapParseAt parses --at id=PATH placements. A malformed value is a plain
// error: the CLI reports it as usage (exit 2), not as a typed refusal.
func zapParseAt(at []string) (map[string]string, error) {
	if len(at) == 0 {
		return nil, nil
	}
	placements := make(map[string]string, len(at))
	for _, item := range at {
		id, path, found := strings.Cut(item, "=")
		if !found || id == "" || path == "" {
			return nil, fmt.Errorf("--at expects worktree-id=PATH: %s", item)
		}
		placements[id] = path
	}
	return placements, nil
}

func zapPrintJSON(value any) int {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func zapReportError(err error) int {
	fmt.Fprintln(os.Stderr, err)
	if zapworktree.ZapUsage(err) {
		return exitcode.ExitUsage
	}
	if zapworktree.ZapActionRequired(err) {
		return exitcode.ExitActionRequired
	}
	return 1
}

func shortOID(oid string) string {
	if len(oid) > 10 {
		return oid[:10]
	}
	return oid
}

// --- Z2 slot lifecycle ---

func zapRandomID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

type slotResult struct {
	Stage        *zapgate.Stage  `json:"stage,omitempty"`
	Root         string          `json:"root"`
	Control      string          `json:"control,omitempty"`
	Env          string          `json:"env,omitempty"`
	Incarnation  string          `json:"incarnation,omitempty"`
	CurrentOwner string          `json:"current_owner,omitempty"`
	Next         string          `json:"next,omitempty"`
	Gate         zapgate.Gate    `json:"gate"`
	Marker       *zapgate.Marker `json:"marker,omitempty"`
}

func zapRootFlag(fs *flag.FlagSet) *string {
	return fs.String("root", "", "AMQ root (base or any family member)")
}

// Remote up owns a host registry lock outside the queue family.
func remoteWriterActive(base string) bool {
	path, err := registry.DefaultPath()
	if err != nil {
		return false
	}
	file, err := registry.New(path).Load()
	if err != nil {
		return false
	}
	info, err := os.Stat(base)
	if err != nil {
		return false
	}
	for _, entry := range file.Entries {
		if entry.Adapter != "remote" {
			continue
		}
		family, err := zapgate.FamilyBase(entry.Root)
		if err != nil {
			continue
		}
		other, err := os.Stat(family)
		if err != nil || !os.SameFile(info, other) {
			continue
		}
		if held, err := registry.ProbeLifetimeLock(path, entry.ID); err == nil && held {
			return true
		}
	}
	return false
}

func zapRunSlotAdd(args []string, jsonOut bool) int {
	if runtime.GOOS == "windows" {
		return rootError(zapgate.ErrUnsupportedOS, jsonOut)
	}
	fs := flag.NewFlagSet("slot add", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	if len(args) == 0 {
		zapUsage()
		return 2
	}
	env := args[0]
	args = args[1:]
	root := zapRootFlag(fs)
	control := fs.String("control", "", "control directory for the slot")
	workspace := fs.String("workspace", "", "workspace directory for the slot")
	peer := fs.String("peer", "", "pinned peer host id")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *root == "" || *control == "" || *workspace == "" || *peer == "" {
		zapUsage()
		return 2
	}
	incarnation, err := zapRandomID()
	if err != nil {
		return rootError(err, jsonOut)
	}
	canonical := func(path string) string {
		if err != nil {
			return ""
		}
		var abs string
		abs, err = filepath.Abs(path)
		if err != nil {
			return ""
		}
		var resolved string
		resolved, err = filepath.EvalSymlinks(abs)
		return resolved
	}
	rootPath := canonical(*root)
	workspacePath := canonical(*workspace)
	if err == nil {
		err = os.MkdirAll(*control, 0700)
	}
	controlPath := canonical(*control)
	if err != nil {
		return rootError(err, jsonOut)
	}
	identity, err := fsq.StableTreeIdentity(rootPath)
	if err != nil {
		return rootError(err, jsonOut)
	}
	s := zapslot.Slot{Version: 1, Env: env, Root: rootPath, RootIdentity: identity,
		Workspace: workspacePath, Control: controlPath, PeerHostID: *peer,
		Incarnation: incarnation, Created: time.Now().UTC()}
	if err := zapslot.Add(s); err != nil {
		return rootError(err, jsonOut)
	}
	s, err = zapslot.Load(env)
	if err != nil {
		return rootError(err, jsonOut)
	}
	if jsonOut {
		return zapPrintJSON(s)
	}
	fmt.Printf("slot added: root %s control %s env %s incarnation %s\n", s.Root, s.Control, s.Env, s.Incarnation)
	return 0
}

func zapRunSlotList(jsonOut bool) int {
	slots, err := zapslot.List()
	if err != nil {
		return rootError(err, jsonOut)
	}
	if jsonOut {
		return zapPrintJSON(slots)
	}
	for _, s := range slots {
		fmt.Printf("%s root %s workspace %s control %s peer %s\n", s.Env, s.Root, s.Workspace, s.Control, s.PeerHostID)
	}
	return 0
}

func zapRunSlotRemove(args []string, jsonOut bool) int {
	if len(args) != 1 {
		zapUsage()
		return 2
	}
	if err := zapslot.Remove(args[0]); err != nil {
		return rootError(err, jsonOut)
	}
	if jsonOut {
		return zapPrintJSON(struct {
			Env     string `json:"env"`
			Removed bool   `json:"removed"`
		}{args[0], true})
	}
	fmt.Printf("slot removed: %s; root and gate history retained\n", args[0])
	return 0
}

func zapRunPause(args []string, jsonOut bool) int {
	fs := flag.NewFlagSet("pause", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := zapRootFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *root == "" {
		zapUsage()
		return 2
	}
	if err := zapgate.Pause(*root); err != nil {
		return rootError(err, jsonOut)
	}
	g, m, err := zapgate.Status(*root)
	if err != nil {
		return rootError(err, jsonOut)
	}
	res := slotResult{Root: *root, Control: m.Control, Env: m.Env, Gate: g, Marker: &m}
	if jsonOut {
		return zapPrintJSON(res)
	}
	fmt.Printf("paused: root %s state %s reason %s\n", *root, g.State, g.Reason)
	return 0
}

func zapRunResume(args []string, jsonOut bool) int {
	fs := flag.NewFlagSet("resume", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := zapRootFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *root == "" {
		zapUsage()
		return 2
	}
	if err := zapgate.Resume(*root); err != nil {
		return rootError(err, jsonOut)
	}
	g, m, err := zapgate.Status(*root)
	if err != nil {
		return rootError(err, jsonOut)
	}
	res := slotResult{Root: *root, Control: m.Control, Env: m.Env, Gate: g, Marker: &m}
	if jsonOut {
		return zapPrintJSON(res)
	}
	fmt.Printf("resumed: root %s state %s\n", *root, g.State)
	return 0
}

func zapRunStatus(root string, jsonOut bool) int {
	g, m, err := zapgate.Status(root)
	if err != nil {
		return rootError(err, jsonOut)
	}
	res := slotResult{Root: root, Control: m.Control, Env: m.Env, Incarnation: m.Incarnation, Gate: g, Marker: &m}
	res.Stage, err = zapgate.ReadStage(m, g)
	if err != nil {
		return rootError(err, jsonOut)
	}
	if !jsonOut && res.Stage != nil {
		fmt.Printf("offline %s digest %s\n", res.Stage.State, res.Stage.Digest)
	}
	if g.State == zapgate.StateClosed && g.Reason == zapgate.ReasonSurrendered {
		observation, observeErr := zaptx.Observe(m, g)
		if observeErr == nil && observation.Surrendered && observation.LastPeer != "" {
			res.CurrentOwner = observation.LastPeer
			res.Next = fmt.Sprintf("amq-zap pull %s --from %s", m.Env, observation.LastPeer)
		}
	}
	if jsonOut {
		return zapPrintJSON(res)
	}
	fmt.Printf("root %s env %s incarnation %s state %s reason %s generation %d\n", root, m.Env, m.Incarnation, g.State, g.Reason, g.Generation)
	if res.Next != "" {
		fmt.Printf("current owner %s; next %s\n", res.CurrentOwner, res.Next)
	}
	return 0
}
