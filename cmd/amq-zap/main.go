// Command amq-zap moves dirty worktrees between directories or hosts, and
// registers AMQ roots as zap slots that can pause and resume AMQ writes.
//
// Worktree commands:
//
//	amq-zap worktree export --repo DIR [--worktree PATH ...] FILE
//	amq-zap worktree import --repo DIR [--at PATH ...] FILE
//
// Slot and offline queue commands:
//
//		amq-zap slot add --root R --control C
//		amq-zap pause --root R
//		amq-zap resume --root R
//		amq-zap status --root R
//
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
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/keepalive/registry"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// version is set at build time with -X main.version; go build without it
// leaves "dev".
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:]))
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
	case "root":
		return runRoot(args[1:])
	case "worktree":
		return runWorktree(args[1:])
	case "slot", "pause", "resume", "status":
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
	case "slot":
		if len(args) < 2 {
			zapUsage()
			return 2
		}
		switch args[1] {
		case "add":
			return zapRunSlotAdd(args[2:], jsonOut)
		default:
			zapUsage()
			return 2
		}
	case "pause":
		return zapRunPause(args[1:], jsonOut)
	case "resume":
		return zapRunResume(args[1:], jsonOut)
	case "status":
		return zapRunStatus(args[1:], jsonOut)
	default:
		zapUsage()
		return 2
	}
}

func zapUsageText() string {
	return `usage:
  amq-zap worktree export --repo DIR [--worktree PATH ...] FILE
  amq-zap worktree import --repo DIR [--at PATH ...] FILE
  amq-zap slot add --root R --control C
  amq-zap pause --root R
  amq-zap resume --root R
  amq-zap status --root R
  amq-zap root export --root B FILE
  amq-zap root import --root B FILE
  amq-zap root discard --root B --digest HASH
  amq-zap --version

All commands accept --json. A usage error exits 2. A typed refusal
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
	manifest, err := workspace.ZapWorktreeExport(context.Background(), *repo, worktrees, artifact)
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
	manifest, err := workspace.ZapWorktreeImport(context.Background(), *repo, fs.Arg(0), worktrees, placements)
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
func zapPrintImported(w io.Writer, entries []workspace.ZapWorktreeEntry) {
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

func zapPrintJSON(manifest *workspace.ZapWorktreeManifest) int {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(manifest); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func zapReportError(err error) int {
	fmt.Fprintln(os.Stderr, err)
	if workspace.ZapUsage(err) {
		return exitcode.ExitUsage
	}
	if workspace.ZapActionRequired(err) {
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
	Stage       *zapgate.Stage  `json:"stage,omitempty"`
	Root        string          `json:"root"`
	Control     string          `json:"control,omitempty"`
	Env         string          `json:"env,omitempty"`
	Incarnation string          `json:"incarnation,omitempty"`
	Gate        zapgate.Gate    `json:"gate"`
	Marker      *zapgate.Marker `json:"marker,omitempty"`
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
	fs := flag.NewFlagSet("slot add", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := zapRootFlag(fs)
	control := fs.String("control", "", "control directory for the slot")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *root == "" || *control == "" {
		zapUsage()
		return 2
	}
	env, err := zapRandomID()
	if err != nil {
		return rootError(err, jsonOut)
	}
	incarnation, err := zapRandomID()
	if err != nil {
		return rootError(err, jsonOut)
	}
	if err := zapgate.SlotAdd(*root, *control, env, incarnation); err != nil {
		return rootError(err, jsonOut)
	}
	g, m, err := zapgate.Status(*root)
	if err != nil {
		return rootError(err, jsonOut)
	}
	res := slotResult{Root: *root, Control: *control, Env: env, Incarnation: incarnation, Gate: g, Marker: &m}
	if jsonOut {
		return zapPrintSlotJSON(res)
	}
	fmt.Printf("slot added: root %s control %s env %s incarnation %s state %s\n", *root, *control, env, incarnation, g.State)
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
		return zapPrintSlotJSON(res)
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
		return zapPrintSlotJSON(res)
	}
	fmt.Printf("resumed: root %s state %s\n", *root, g.State)
	return 0
}

func zapRunStatus(args []string, jsonOut bool) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := zapRootFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *root == "" {
		zapUsage()
		return 2
	}
	g, m, err := zapgate.Status(*root)
	if err != nil {
		return rootError(err, jsonOut)
	}
	res := slotResult{Root: *root, Control: m.Control, Env: m.Env, Incarnation: m.Incarnation, Gate: g, Marker: &m}
	res.Stage, err = zapgate.ReadStage(m, g)
	if err != nil {
		return rootError(err, jsonOut)
	}
	if !jsonOut && res.Stage != nil {
		fmt.Printf("offline %s digest %s\n", res.Stage.State, res.Stage.Digest)
	}
	if jsonOut {
		return zapPrintSlotJSON(res)
	}
	fmt.Printf("root %s env %s incarnation %s state %s reason %s generation %d\n", *root, m.Env, m.Incarnation, g.State, g.Reason, g.Generation)
	return 0
}

func zapPrintSlotJSON(res slotResult) int {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(res); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
