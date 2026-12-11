package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type commonFlags struct {
	Root    string
	Me      string
	JSON    bool
	Strict  bool
	flagSet *flag.FlagSet
}

const reservedHumanHandle = thread.HumanHandle

var implicitRootFlagsBySet sync.Map

func addCommonFlags(fs *flag.FlagSet) *commonFlags {
	flags := &commonFlags{flagSet: fs}
	registerImplicitRootFlag(fs, &flags.Root, "Root directory for the queue")
	fs.StringVar(&flags.Me, "me", defaultMe(), "Agent handle (or AM_ME)")
	fs.BoolVar(&flags.JSON, "json", false, "Emit JSON output")
	fs.BoolVar(&flags.Strict, "strict", false, "Error on unknown handles (default: send and reply warn)")
	return flags
}

// registerImplicitRootFlag gives commands a normal --root flag while retaining
// enough information to resolve its implicit default after parsing. Flag
// construction cannot return configuration errors; post-parse resolution can,
// and also knows whether an explicit --root override was supplied.
func registerImplicitRootFlag(fs *flag.FlagSet, target *string, usage string) {
	fs.StringVar(target, "root", defaultRoot(), usage)
	implicitRootFlagsBySet.Store(fs, target)
}

func resolveImplicitRootFlagDefault(fs *flag.FlagSet) error {
	value, ok := implicitRootFlagsBySet.Load(fs)
	if !ok {
		return nil
	}
	if flagWasVisited(fs, "root") {
		return nil
	}
	root, err := resolveDefaultRoot()
	if err != nil {
		return err
	}
	*value.(*string) = root
	return nil
}

// rootExplicit reports whether --root was passed on the command line (as opposed
// to defaulted from env/.amqrc). Used to distinguish a deliberate root override
// from the resolved default.
func (f *commonFlags) rootExplicit() bool {
	return flagWasVisited(f.flagSet, "root")
}

// warnRootOverride emits a diagnostic note to stderr when --root was explicitly
// provided and differs from AM_ROOT. This helps users notice when a command
// operates on a different root than their session. Not an error — --root wins.
func (f *commonFlags) warnRootOverride() {
	if !f.rootExplicit() {
		return
	}
	envVal := strings.TrimSpace(os.Getenv(envRoot))
	if envVal == "" {
		return
	}
	if resolveRoot(envVal) != resolveRoot(f.Root) {
		_ = writeStderr("note: --root %q overrides AM_ROOT=%q\n", f.Root, envVal)
	}
}

// sessionName extracts the session name (last path component) from a resolved root path.
func sessionName(root string) string { return filepath.Base(root) }

// classifyRoot is route.Walker.ClassifyRoot under the test walk ceiling.
func classifyRoot(root string) string { return routeWalker().ClassifyRoot(root) }

func classifyRootWithEvidence(root string) (base string, known bool) {
	return routeWalker().ClassifyRootWithEvidence(root)
}

// classifyRootForDisplay adds a lexical sibling-session hint for diagnostics.
// A known base is returned as itself, without applying sibling hints.
// It must never feed routing, pinning, or environment authority decisions.
func classifyRootForDisplay(root string) string {
	if base, known := classifyRootWithEvidence(root); known {
		if base != "" {
			return base
		}
		return absPath(resolveRoot(root))
	}
	if strings.TrimSpace(root) == "" {
		return ""
	}
	resolvedRoot := absPath(resolveRoot(root))
	// Working-directory configuration is a fact; a sibling is only a hint.
	if configured, found, err := resolveDiscoveredBaseRoot(); err == nil && found &&
		absPath(resolveRoot(configured)) == resolvedRoot {
		return resolvedRoot
	}
	parent := filepath.Dir(resolvedRoot)
	// Check if root looks like a session: parent has sibling dirs with agents/.
	entries, err := os.ReadDir(parent)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		// who never lists a dot or underscore entry as a session, so such a
		// sibling (for example ~/.claude/agents) is no session evidence.
		if !e.IsDir() || e.Name() == filepath.Base(resolvedRoot) ||
			strings.HasPrefix(e.Name(), ".") || strings.HasPrefix(e.Name(), "_") {
			continue
		}
		if dirExists(filepath.Join(parent, e.Name(), "agents")) {
			return parent // Found a sibling session — root is a session, parent is base.
		}
	}
	return ""
}

// resolveSessionName returns the session name for the given root, or "" if
// the root is not inside a session. Uses classifyRoot to detect session context.
func resolveSessionName(root string) string {
	base := classifyRoot(root)
	if base == "" {
		return ""
	}
	// Ensure root actually differs from base (not just base root itself)
	if absPath(resolveRoot(root)) == absPath(resolveRoot(base)) {
		return ""
	}
	return sessionName(root)
}

func resolveSessionNameForDisplay(root string) string {
	base := classifyRootForDisplay(root)
	if base == "" || absPath(resolveRoot(root)) == absPath(resolveRoot(base)) {
		return ""
	}
	return sessionName(root)
}

// resetAmqrcCache remains as a test helper for older fixtures. Root discovery
// is intentionally uncached so every command path uses the same live resolver.
func resetAmqrcCache() {}

func resolveDefaultRoot() (string, error) {
	if env := strings.TrimSpace(os.Getenv(envRoot)); env != "" {
		return env, nil
	}
	root, found, err := resolveDiscoveredBaseRoot()
	if err != nil {
		return "", err
	}
	if found {
		return root, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("cannot determine cwd for implicit AMQ root: %w", err)
	}
	// Keep the compatibility default local to cwd. Returning a relative path
	// here would let resolveRoot re-enter legacy parent discovery and could
	// select an otherwise ineligible ancestor queue.
	return filepath.Join(cwd, defaultCoopRoot), nil
}

func defaultRoot() string {
	root, err := resolveDefaultRoot()
	if err != nil {
		// Flag defaults cannot return errors. Commands register their implicit
		// root and resolve again after parsing, when explicit --root and
		// AM_ROOT precedence are known and errors can be surfaced safely.
		return ".agent-mail"
	}
	return root
}

// resolveRoot resolves a root that names an existing queue; a relative root
// resolves from the current directory. See route.Walker.ResolveRoot.
func resolveRoot(raw string) string { return routeWalker().ResolveRoot(raw) }

// baseRootOf returns the base root for a queue root: the derived/configured base
// when root is a session directory, or root itself otherwise.
func baseRootOf(root string) string {
	if base := classifyRoot(root); base != "" {
		return resolveRoot(base)
	}
	return resolveRoot(root)
}

func baseRootOfForDisplay(root string) string {
	if base := classifyRootForDisplay(root); base != "" {
		return resolveRoot(base)
	}
	return resolveRoot(root)
}

// sameBaseTree reports whether two roots belong to the same base tree — the same
// project/base root, including any of its session subdirectories. This is the
// boundary used to decide whether an explicit --root crosses into a different
// AMQ tree than the caller's own.
func sameBaseTree(a, b string) bool {
	return baseTreeRelation(a, b) == TreeRelationSame
}

func baseTreeRelation(a, b string) TreeRelation {
	a, b = resolveRoot(a), resolveRoot(b)
	if a == "" || b == "" {
		return TreeRelationUnknown
	}
	return relateTrees(baseRootOf(a), baseRootOf(b))
}

// conflictingSourceRoot returns an established "home" root for the caller that
// belongs to a DIFFERENT base tree than target, when one is evident. Evidence is
// taken only from the caller's active session env — AM_ROOT and AM_BASE_ROOT,
// which coop exec / `amq env` set — never invented. It returns ok=false when
// there is no such evidence (bare-root scripts, CI, and tests passing --root to
// a temp dir), so those keep working untouched.
//
// This backs the cross-tree send guard: a direct --root that
// crosses into another tree carries no sender-origin metadata, so the recipient
// cannot reply. Replyable cross-tree messaging must use --project/--session.
//
// Note: cwd-based project .amqrc is deliberately NOT read here. It would
// flag any `amq send --root X` run from inside a project directory, breaking
// hermetic scripts/harnesses for marginal coverage — the env signals already
// cover the coop-session case that motivated the guard. A direct --root send
// with no session env set folds into the documented residual.
func conflictingSourceRoot(target string) (string, bool) {
	target = resolveRoot(target)
	if target == "" {
		return "", false
	}
	type sourceEvidence struct {
		raw       string
		exactBase bool
	}
	var unknownBase string
	for _, evidence := range []sourceEvidence{
		{raw: strings.TrimSpace(os.Getenv(envRoot))},
		{raw: strings.TrimSpace(os.Getenv(envBaseRoot)), exactBase: true},
	} {
		raw := evidence.raw
		if raw == "" {
			continue
		}
		src := resolveRoot(raw)
		if src == "" || src == target {
			continue
		}
		switch baseTreeRelation(src, target) {
		case TreeRelationDifferent:
			return src, true
		case TreeRelationUnknown:
			if evidence.exactBase {
				unknownBase = src
			}
		}
	}
	// AM_ROOT alone is advisory: unresolved identity carries no cross-tree
	// evidence. AM_BASE_ROOT explicitly claims the authority boundary, so an
	// unverifiable claimed base is unsafe.
	if unknownBase != "" {
		return unknownBase, true
	}
	return "", false
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.IsDir()
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return !info.IsDir()
}

func absPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return abs
}

func defaultMe() string {
	if env := strings.TrimSpace(os.Getenv(envMe)); env != "" {
		return env
	}
	return ""
}

// guardReservedOwnerHandle stops a seat from acting as the owner while its
// own AM_ME pin is set. It is not a security boundary: unsetting AM_ME or
// using a plain terminal bypasses it by design.
func guardReservedOwnerHandle(me string) error {
	raw := os.Getenv(envMe)
	if strings.TrimSpace(raw) == "" || me != reservedHumanHandle {
		return nil
	}
	pinned, err := normalizeHandle(raw)
	if err != nil {
		return ContextMismatchError("refusing to act as reserved owner handle %q with malformed AM_ME: %v; use an unpinned owner terminal", me, err)
	}
	if pinned == reservedHumanHandle {
		return nil
	}
	return ContextMismatchError("refusing to act as reserved owner handle %q from seat %q (AM_ME); use an unpinned owner terminal", me, pinned)
}

// guardOwnerProofWrite binds every owner-proof writer to the shell's exact
// identity and root. A flag may narrow those pins, never replace or widen them.
// An unset AM_ME is the documented plain-terminal path only outside a marked
// agent session. This confused-agent guard is not a boundary against a process
// that deliberately strips its markers and pins.
func guardOwnerProofWrite(root, me string) error {
	actor, actorErr := normalizeHandle(me)
	raw, pinned := os.LookupEnv(envMe)
	pinned = pinned && strings.TrimSpace(raw) != ""
	if pinned {
		seat, err := normalizeHandle(raw)
		if err != nil || seat != raw {
			if me == reservedHumanHandle {
				return ContextMismatchError("refusing to act as reserved owner handle %q with malformed AM_ME or noncanonical value %q; use an unpinned owner terminal", me, raw)
			}
			return ContextMismatchError("instruction owner evidence requires a valid, canonical AM_ME pin %q; use an unpinned owner terminal", raw)
		}
		if actorErr != nil || actor != seat {
			if me == reservedHumanHandle {
				return ContextMismatchError("refusing to act as reserved owner handle %q from seat %q (AM_ME); use an unpinned owner terminal", me, seat)
			}
			return ContextMismatchError("instruction owner evidence actor %q does not match AM_ME pin %q; use an unpinned owner terminal", me, seat)
		}
	}
	managedPins := strings.TrimSpace(os.Getenv(envBaseRoot)) != "" || strings.TrimSpace(os.Getenv(envRootID)) != "" || strings.TrimSpace(os.Getenv(envBaseRootID)) != ""
	if !pinned && managedPins {
		return ContextMismatchError("owner-proof writes with managed session pins require AM_ME; use an unpinned owner terminal")
	}
	if sessionguard.InAgentSession() && (!pinned || actor == reservedHumanHandle) {
		return ContextMismatchError("owner-proof writes require an unpinned owner terminal outside an agent session")
	}
	if rawRoot, rootPinned := os.LookupEnv(envRoot); rootPinned && strings.TrimSpace(rawRoot) != "" {
		if strings.TrimSpace(root) == "" {
			return ContextMismatchError("owner-proof writes require nonempty AM_ROOT and --root values")
		}
		target, source := absPath(resolveRoot(root)), absPath(resolveRoot(rawRoot))
		// A base pin covers its direct child sessions. A session pin does
		// not cover a sibling; the final routed root is checked as well.
		baseChild := sameTreeIdentity(filepath.Dir(target), source)
		if target != source && !sameTreeIdentity(target, source) && !baseChild {
			return ContextMismatchError("owner-proof write root %q does not match AM_ROOT %q; use the pinned root or an unpinned owner terminal", root, rawRoot)
		}
	}
	return nil
}

func requireMe(handle string) error {
	if strings.TrimSpace(handle) != "" {
		return nil
	}
	// A shell variable does not last between the shell calls of a Claude
	// Code session or a Codex thread, so the fix there is the binding, not
	// an export.
	if coopJoinCanRun() {
		return UsageError("--me is required: this session has no handle; run amq coop join once, then repeat the command")
	}
	return UsageError("--me is required (or set AM_ME, e.g., export AM_ME=your-handle)")
}

// pinnedHandleOtherThan returns the handle this shell is pinned to (AM_ME
// with AM_ROOT) and the handle a command acts as, when the two differ in the
// pinned root. ok is false with no pin, an invalid handle, the same handle,
// or another root. Roots compare as the session guard compares them: the
// same clean absolute path or the same directory identity.
func pinnedHandleOtherThan(root, me string) (pinned, acting string, ok bool) {
	pinnedRoot := strings.TrimSpace(os.Getenv(envRoot))
	if pinnedRoot == "" || strings.TrimSpace(root) == "" {
		return "", "", false
	}
	pinned, err := normalizeHandle(os.Getenv(envMe))
	if err != nil {
		return "", "", false
	}
	acting, err = normalizeHandle(me)
	if err != nil || acting == pinned {
		return "", "", false
	}
	target, pinnedRoot := absPath(resolveRoot(root)), absPath(resolveRoot(pinnedRoot))
	if target != pinnedRoot && !sameTreeIdentity(target, pinnedRoot) {
		return "", "", false
	}
	return pinned, acting, true
}

// actingHandleNote returns the line that tells a caller that a command acts
// as a handle other than the one its shell is pinned to, or "" when it does
// not: no pin, the same handle, or another root. root is the command's
// resolved root and me its resolved handle.
func actingHandleNote(root, me string) string {
	pinned, acting, ok := pinnedHandleOtherThan(root, me)
	if !ok {
		return ""
	}
	return fmt.Sprintf("this shell is %s (AM_ME), and this command acts as %s (--me); it does not read or send mail for %s", pinned, acting, pinned)
}

// noteActingHandle writes actingHandleNote to stderr when it is not empty.
func noteActingHandle(root, me string) {
	if line := actingHandleNote(root, me); line != "" {
		_ = writeStderr("amq: %s\n", line)
	}
}

// loadKnownAgents loads the agent list from config.json.
// Returns nil slice if config doesn't exist.
// If strict=true, returns an error for unreadable/corrupt config; otherwise warns to stderr.
func loadKnownAgents(root string, strict bool) ([]string, error) {
	configPath := filepath.Join(root, "meta", "config.json")
	return loadKnownAgentsWithRead(strict, func() ([]byte, error) {
		return os.ReadFile(configPath)
	})
}

func loadKnownAgentsDeliveryRoot(root *fsq.DeliveryRoot, strict bool) ([]string, error) {
	return loadKnownAgentsWithRead(strict, func() ([]byte, error) {
		return root.ReadRegularNoFollow(filepath.Join("meta", "config.json"))
	})
}

func loadKnownAgentsWithRead(strict bool, read func() ([]byte, error)) ([]string, error) {
	data, err := read()
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil // No config, no validation
		}
		// Config exists but unreadable
		msg := fmt.Sprintf("cannot read config.json: %v", err)
		if strict {
			return nil, errors.New(msg)
		}
		_ = writeStderr("warning: %s\n", msg)
		return nil, nil
	}

	var cfg struct {
		Agents []string `json:"agents"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		// Config exists but invalid JSON
		msg := fmt.Sprintf("invalid config.json: %v", err)
		if strict {
			return nil, errors.New(msg)
		}
		_ = writeStderr("warning: %s\n", msg)
		return nil, nil
	}

	return withReservedHumanHandle(cfg.Agents), nil
}

func withReservedHumanHandle(agents []string) []string {
	for _, agent := range agents {
		if agent == reservedHumanHandle {
			return agents
		}
	}
	out := make([]string, 0, len(agents)+1)
	out = append(out, agents...)
	out = append(out, reservedHumanHandle)
	return out
}

func loadKnownAgentSet(root string, strict bool) (map[string]struct{}, error) {
	agents, err := loadKnownAgents(root, strict)
	if err != nil || len(agents) == 0 {
		return nil, err
	}
	known := make(map[string]struct{}, len(agents))
	for _, agent := range agents {
		known[agent] = struct{}{}
	}
	return known, nil
}

func loadKnownAgentSetDeliveryRoot(root *fsq.DeliveryRoot, strict bool) (map[string]struct{}, error) {
	agents, err := loadKnownAgentsDeliveryRoot(root, strict)
	if err != nil || len(agents) == 0 {
		return nil, err
	}
	known := make(map[string]struct{}, len(agents))
	for _, agent := range agents {
		known[agent] = struct{}{}
	}
	return known, nil
}

// validateKnownHandles is the --strict roster check for commands that act on
// the caller's own mailbox. Only send and reply warn about registration, so
// without strict it checks nothing. With strict it returns an error for a
// handle missing from root's config.json or for an unreadable/corrupt config;
// a root without config.json is not checked.
func validateKnownHandles(root string, strict bool, handles ...string) error {
	if !strict {
		return nil
	}
	agents, err := loadKnownAgents(root, strict)
	return validateKnownHandlesFromAgents(agents, err, handles...)
}

func validateKnownHandlesDeliveryRoot(root *fsq.DeliveryRoot, strict bool, handles ...string) error {
	if !strict {
		return nil
	}
	agents, err := loadKnownAgentsDeliveryRoot(root, strict)
	return validateKnownHandlesFromAgents(agents, err, handles...)
}

func validateKnownHandlesFromAgents(agents []string, loadErr error, handles ...string) error {
	if loadErr != nil {
		return loadErr
	}
	if agents == nil {
		return nil // No config, no validation
	}

	known := make(map[string]bool, len(agents))
	for _, a := range agents {
		known[a] = true
	}

	var unknown []string
	for _, h := range handles {
		if !known[h] {
			unknown = append(unknown, h)
		}
	}

	if len(unknown) == 0 {
		return nil
	}

	var msg string
	if len(unknown) == 1 {
		msg = fmt.Sprintf("handle %q not in config.json agents %v", unknown[0], agents)
	} else {
		msg = fmt.Sprintf("unknown handles %v (known: %v)", unknown, agents)
	}
	return errors.New(msg)
}

func normalizeHandle(raw string) (string, error) { return route.NormalizeHandle(raw) }

// validateSessionName checks that a session name uses safe characters for
// directory names. Allows lowercase letters, digits, hyphens, and underscores
// (same charset as handles).
func validateSessionName(name string) error {
	if name == "" {
		return UsageError("session name cannot be empty")
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return UsageError("invalid session name %q (allowed: a-z, 0-9, -, _)", name)
	}
	return nil
}

// baseOwnsDirName reports whether name is a directory a base root keeps for
// its own state (see the mailbox layout in CLAUDE.md).
func baseOwnsDirName(name string) bool {
	switch name {
	case "agents", "meta", "bridge", "extensions":
		return true
	}
	return false
}

func parseHandles(raw string) ([]string, error) {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n'
	})
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		handle, err := normalizeHandle(part)
		if err != nil {
			return nil, err
		}
		out = append(out, handle)
	}
	return out, nil
}

func splitRecipients(raw string) ([]string, error) {
	out, err := parseHandles(raw)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, UsageError("--to is required")
	}
	return out, nil
}

func dedupeStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

func splitList(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n'
	})
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		out = append(out, part)
	}
	return out
}

// readBody resolves a message body from the --body flag value.
//
// Sources:
//   - "", "-", "@-"   → read from stdin (standard CLI convention)
//   - "@<path>"       → read the named file
//   - anything else   → the literal string
//
// A send that loses its body should fail visibly, not deliver silently. When
// the resolved body is empty after trimming, readBody returns an error unless
// allowEmpty is set, so a dropped or mistyped body never ships as a blank
// message. The lone "-" is treated as stdin and caught by the same empty
// check.
func readBody(bodyFlag string, allowEmpty bool) (string, error) {
	body, err := resolveBody(bodyFlag)
	if err != nil {
		return "", err
	}
	if !allowEmpty && strings.TrimSpace(body) == "" {
		return "", UsageError("empty body; pass --body \"text\", --body @file, pipe stdin, or --allow-empty to send a blank body")
	}
	return body, nil
}

func resolveBody(bodyFlag string) (string, error) {
	if bodyFlag == "" || bodyFlag == "-" || bodyFlag == "@-" {
		return readStdinBody()
	}
	if strings.HasPrefix(bodyFlag, "@") {
		path := strings.TrimPrefix(bodyFlag, "@")
		data, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		return string(data), nil
	}
	return bodyFlag, nil
}

// readStdinBody reads the body from stdin. If stdin is an interactive terminal
// there is nothing piped in, so it returns an empty string immediately rather
// than blocking on a read that would never see EOF; the caller's empty-body
// check then decides whether that is an error.
func readStdinBody() (string, error) {
	if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		return "", nil
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func isHelp(arg string) bool {
	switch arg {
	case "-h", "--help", "help":
		return true
	default:
		return false
	}
}

func parseFlags(fs *flag.FlagSet, args []string, usage func()) (bool, error) {
	return parseFlagsWithPositionals(fs, args, usage, false)
}

func parseFlagsAllowPositionals(fs *flag.FlagSet, args []string, usage func()) (bool, error) {
	return parseFlagsWithPositionals(fs, args, usage, true)
}

func parseFlagsWithPositionals(fs *flag.FlagSet, args []string, usage func(), allowPositionals bool) (bool, error) {
	defer implicitRootFlagsBySet.Delete(fs)
	fs.SetOutput(io.Discard)
	if usage != nil {
		fs.Usage = usage
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return true, nil
		}
		return false, UsageError("%v", err)
	}
	for _, name := range []string{"root", "session"} {
		if fl := fs.Lookup(name); fl != nil && flagWasVisited(fs, name) && strings.TrimSpace(fl.Value.String()) == "" {
			return false, UsageError("--%s cannot be empty", name)
		}
	}
	if !allowPositionals {
		if remaining := fs.Args(); len(remaining) > 0 {
			message := fmt.Sprintf("%s does not accept positional arguments (got %q)", fs.Name(), strings.Join(remaining, " "))
			if fs.Lookup("body") != nil {
				message += "; use --body to pass message text"
			}
			return false, UsageError("%s", message)
		}
	}
	if err := resolveImplicitRootFlagDefault(fs); err != nil {
		return false, err
	}
	return false, nil
}

func flagWasVisited(fs *flag.FlagSet, name string) bool {
	if fs == nil {
		return false
	}
	visited := false
	fs.Visit(func(fl *flag.Flag) {
		if fl.Name == name {
			visited = true
		}
	})
	return visited
}

func usageWithFlags(fs *flag.FlagSet, usage string, notes ...string) func() {
	return func() {
		writeUsageTo(os.Stdout, fs, usage, notes...)
	}
}

func usageWithHiddenFlags(fs *flag.FlagSet, usage string, hiddenFlags []string, notes ...string) func() {
	return func() {
		writeUsageToWithHiddenFlags(os.Stdout, fs, usage, hiddenFlags, notes...)
	}
}

// writeUsageTo renders usage text to the given writer.
func writeUsageTo(w io.Writer, fs *flag.FlagSet, usage string, notes ...string) {
	writeUsageToWithHiddenFlags(w, fs, usage, nil, notes...)
}

func writeUsageToWithHiddenFlags(w io.Writer, fs *flag.FlagSet, usage string, hiddenFlags []string, notes ...string) {
	_, _ = fmt.Fprintln(w, "Usage:")
	_, _ = fmt.Fprintln(w, "  "+usage)
	if len(notes) > 0 {
		_, _ = fmt.Fprintln(w)
		for _, note := range notes {
			_, _ = fmt.Fprintln(w, note)
		}
	}
	_, _ = fmt.Fprintln(w)
	// Only print Options header if there are visible flags.
	flagDefaults := visibleFlagDefaults(fs, hiddenFlags)
	if flagDefaults != "" {
		_, _ = fmt.Fprintln(w, "Options:")
		_, _ = fmt.Fprint(w, flagDefaults)
	}
}

func visibleFlagDefaults(fs *flag.FlagSet, hiddenFlags []string) string {
	var buf bytes.Buffer
	fs.SetOutput(&buf)
	fs.PrintDefaults()
	fs.SetOutput(io.Discard)
	return filterHiddenFlagDefaults(buf.String(), hiddenFlags)
}

func filterHiddenFlagDefaults(defaults string, hiddenFlags []string) string {
	if defaults == "" || len(hiddenFlags) == 0 {
		return defaults
	}
	hidden := make(map[string]struct{}, len(hiddenFlags))
	for _, name := range hiddenFlags {
		hidden[name] = struct{}{}
	}
	var out strings.Builder
	skip := false
	for _, line := range strings.SplitAfter(defaults, "\n") {
		trimmed := strings.TrimSuffix(line, "\n")
		if name, ok := printedFlagName(trimmed); ok {
			_, skip = hidden[name]
		}
		if !skip {
			out.WriteString(line)
		}
	}
	return out.String()
}

func printedFlagName(line string) (string, bool) {
	trimmed := strings.TrimLeft(line, " \t")
	if !strings.HasPrefix(trimmed, "-") || strings.HasPrefix(trimmed, "--") {
		return "", false
	}
	name := strings.TrimPrefix(trimmed, "-")
	if name == "" {
		return "", false
	}
	if idx := strings.IndexAny(name, " \t"); idx >= 0 {
		name = name[:idx]
	}
	return name, true
}

func confirmPrompt(prompt string) (bool, error) {
	return doConfirmPrompt(prompt, false)
}

// confirmPromptYes is like confirmPrompt but defaults to Yes on empty input.
func confirmPromptYes(prompt string) (bool, error) {
	return doConfirmPrompt(prompt, true)
}

func doConfirmPrompt(prompt string, defaultYes bool) (bool, error) {
	hint := "[y/N]"
	if defaultYes {
		hint = "[Y/n]"
	}
	if err := writeStdout("%s %s: ", prompt, hint); err != nil {
		return false, err
	}

	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}

	// No input at all (EOF before any byte) is no answer: a prompt nobody can
	// answer is never answered by its default. An explicit empty line is the
	// user pressing Enter and takes the default.
	if err != nil && line == "" {
		return false, nil
	}
	// An answer typed without a final newline still counts.
	line = strings.TrimSpace(strings.ToLower(line))
	if line == "" {
		return defaultYes, nil
	}
	return line == "y" || line == "yes", nil
}

func ensureFilename(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", errors.New("message id is required")
	}
	if strings.HasPrefix(id, ".") {
		return "", fmt.Errorf("invalid message id: %s", id)
	}
	if id == "." || id == ".." {
		return "", fmt.Errorf("invalid message id: %s", id)
	}
	if filepath.Base(id) != id {
		return "", fmt.Errorf("invalid message id: %s", id)
	}
	if strings.ContainsAny(id, "/\\") {
		return "", fmt.Errorf("invalid message id: %s", id)
	}
	if !strings.HasSuffix(id, ".md") {
		id += ".md"
	}
	return id, nil
}

func ensureSafeBaseName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("name cannot be empty")
	}
	if strings.HasPrefix(name, ".") {
		return "", fmt.Errorf("invalid name: %s", name)
	}
	if name == "." || name == ".." {
		return "", fmt.Errorf("invalid name: %s", name)
	}
	if filepath.Base(name) != name {
		return "", fmt.Errorf("invalid name: %s", name)
	}
	if strings.ContainsAny(name, "/\\") {
		return "", fmt.Errorf("invalid name: %s", name)
	}
	if strings.HasSuffix(name, ".md") {
		return "", fmt.Errorf("invalid name: %s", name)
	}
	return name, nil
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func writeStdout(format string, args ...any) error {
	_, err := fmt.Fprintf(os.Stdout, format, args...)
	return err
}

func writeStdoutLine(args ...any) error {
	_, err := fmt.Fprintln(os.Stdout, args...)
	return err
}

func writeStderr(format string, args ...any) error {
	_, err := fmt.Fprintf(os.Stderr, format, args...)
	return err
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// multiStringFlag allows a flag to be specified multiple times.
// Implements flag.Value interface.
type multiStringFlag []string

func (m *multiStringFlag) String() string {
	if m == nil {
		return ""
	}
	return strings.Join(*m, ",")
}

func (m *multiStringFlag) Set(value string) error {
	*m = append(*m, value)
	return nil
}

// parseContext parses a context JSON string or @file.json.
func parseContext(raw string) (map[string]any, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}

	var data []byte
	if strings.HasPrefix(raw, "@") {
		path := strings.TrimPrefix(raw, "@")
		var err error
		data, err = os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read context file: %w", err)
		}
	} else {
		data = []byte(raw)
	}

	context, err := format.ParseContextStrict(data)
	if err != nil {
		// Every context refusal has one shape: the field's full path and
		// the usage exit code. The duplicate-key walk is part of parsing
		// context, so its refusal takes the same shape.
		return nil, UsageError("%v", err)
	}
	return context, nil
}

// validateDecisionContext checks context.decision and context.task_ref by
// the rule writers and readers share; the format holds the rule. A record
// (decided) is a message, not a request; the one-way rules live in the
// format.
func validateDecisionContext(context map[string]any) error {
	if _, _, err := format.ParseDecision(context); err != nil {
		return UsageError("%v", err)
	}
	if _, _, err := format.ParseTaskRef(context); err != nil {
		return UsageError("%v", err)
	}
	return nil
}

// validateDecisionEnvelope checks that the envelope agrees with what the
// owner sees. One-way doors are allowed only on a message that opens an
// obligation (an opener kind without a closing label) and always blocking;
// a record requires an explicit door two-way — the agent's positive
// assertion that the thing can be undone — no blocking, kind decision,
// low priority and passive delivery. Run it after the kind, recipients and
// labels of send and reply are resolved, including reply's defaults.
// validateDecisionEnvelope is the writer's call of the one shared rule,
// format.Decision.CheckEnvelope, on the resolved envelope. Its own rule
// text is gone; the agreement lives in format alone. notify is the resolved
// delivery intent the message will carry.
func validateDecisionEnvelope(context map[string]any, kind string, labels []string, priority, notify string, followUp, newsWithin time.Duration) error {
	d, ok, err := format.ParseDecision(context)
	if err != nil {
		return UsageError("%v", err)
	}
	if !ok {
		return nil
	}
	envelope := format.DecisionEnvelope{
		Kind:     kind,
		Opens:    thread.OpensObligation(kind, labels),
		Priority: priority,
		Notify:   notify,
		Timers:   followUp > 0 || newsWithin > 0,
	}
	if err := d.CheckEnvelope(envelope); err != nil {
		return UsageError("%v", err)
	}
	return nil
}

// applyDecisionRecord forces the envelope of a decision record: kind
// decision, low priority, and passive delivery, so a record asks for
// nothing and starts no turn. An explicit --notify wake, an explicit
// priority above low, or a follow-up or news clock on a record is a usage
// error, not a silent downgrade.
func applyDecisionRecord(context map[string]any, kind, priority, notify *string, followUp, newsWithin time.Duration) error {
	if !format.IsDecisionRecord(context) {
		return nil
	}
	if *kind != "" && *kind != format.KindDecision {
		return UsageError("--kind %s: a message with context.decision.decided is a record; send it as --kind %s", *kind, format.KindDecision)
	}
	if *notify == format.NotifyWake {
		return UsageError("--notify wake: a decision record starts no turn; drop --notify or set passive")
	}
	if *priority != "" && *priority != format.PriorityLow {
		return UsageError("--priority %s: a decision record starts no turn; drop --priority or set low", *priority)
	}
	if followUp > 0 {
		return UsageError("--follow-up: a decision record starts no turn and arms no timer")
	}
	if newsWithin > 0 {
		return UsageError("--news-within: a decision record starts no turn and arms no clock")
	}
	*kind = format.KindDecision
	*priority = format.PriorityLow
	if *notify == "" {
		*notify = format.NotifyPassive
	}
	return nil
}

// ensureGitignore adds the root directory and .amqrc to .gitignore, creating the file if needed.
// Returns true if the file was created or updated.
// Skips absolute paths since they don't make sense in .gitignore.
func ensureGitignore(root string) bool {
	// Skip absolute paths - they don't belong in .gitignore
	if filepath.IsAbs(root) {
		return false
	}

	gitignorePath := ".gitignore"

	// Normalize root for gitignore (add trailing slash for directory)
	rootPattern := root
	if !strings.HasSuffix(rootPattern, "/") {
		rootPattern += "/"
	}

	// Patterns to ensure are in .gitignore
	patterns := []string{rootPattern, ".amqrc"}

	// Read existing content (may not exist)
	data, err := os.ReadFile(gitignorePath)
	if err != nil && !os.IsNotExist(err) {
		return false
	}

	// Check which patterns are missing
	var missing []string
	lines := strings.Split(string(data), "\n")
	for _, pattern := range patterns {
		found := false
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			// Check various forms the pattern might appear
			if trimmed == pattern || trimmed == "/"+pattern || trimmed == strings.TrimSuffix(pattern, "/") {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, pattern)
		}
	}

	if len(missing) == 0 {
		return false // All patterns already present
	}

	// Append missing patterns to file (or create new)
	toAppend := "# Agent Message Queue\n" + strings.Join(missing, "\n") + "\n"
	if len(data) > 0 {
		// Ensure we start on a new line
		if !strings.HasSuffix(string(data), "\n") {
			toAppend = "\n" + toAppend
		} else {
			toAppend = "\n" + toAppend
		}
	}

	if err := os.WriteFile(gitignorePath, append(data, []byte(toAppend)...), 0644); err != nil {
		return false
	}
	return true
}
