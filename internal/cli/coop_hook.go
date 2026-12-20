package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Co-op hook receivers: amq coop install-hooks writes Claude Code hooks that
// start these only when AM_ME is set. A receiver reads the participant from
// AM_ME, AM_ROOT and the session pin alone, never walks directories for
// .amqrc, and prints nothing unless it has something for the model.

// coopHookPeerActive is how recent a peer's presence must be to show it as
// active in the preamble.
const coopHookPeerActive = 10 * time.Minute

// coopHookBeadTimeout bounds the optional read-only bd query at SessionStart so
// a slow or broken tracker never stalls session startup.
const coopHookBeadTimeout = 2 * time.Second

func runCoopHook(args []string) error {
	fs := flag.NewFlagSet("coop hook", flag.ContinueOnError)
	usage := usageWithFlags(fs, "amq coop hook session-start|pre-compact|stop|prompt|seat-status|wait|codex-wait|codex-prompt|codex-stop",
		"Hook receivers for the co-op hooks; amq coop install-hooks installs them.",
		"They read AM_ME, AM_ROOT and the session pin from the environment, or the",
		"identity amq coop join bound to the session, and never read .amqrc. They exit",
		"0 once the arguments parse, except that a recorded identity that cannot be",
		"used is a context mismatch (exit 5), as for every command.",
		"",
		"session-start prints the co-op preamble as SessionStart additionalContext:",
		"the agent's handle, session and peers, unread count, up to five owed request",
		"clocks, active standing orders for the seat, the command for all open",
		"requests, and whether a wake rings this terminal. Without AM_ME or an",
		"absolute AM_ROOT, with a session pin",
		"that does not match AM_ROOT, or when the mailbox does not exist, it prints",
		"nothing.",
		"",
		"pre-compact records the harness's compaction, for a bounded wake grace.",
		"A SessionStart from compact records the harness's completion. A missing or",
		"stale record leaves the wake's behavior as it is with an older hook set.",
		"",
		"stop blocks the stop once for unread mail it has not reported yet. Under a",
		"live wake it counts only mail created at or before the wake's startup",
		"baseline, because the wake or its hook rings for later mail. On an attended",
		"seat it never blocks: it reports each unread message once. It allows the",
		"stop after 5 blocks in one chain, and prints a systemMessage when the",
		"context conflicts or the mailbox cannot be read.",
		"",
		"prompt: on UserPromptSubmit, adds a line of context when unread mail waits;",
		"prints nothing for the wake's own doorbell.",
		"",
		"seat-status applies Claude lifecycle events to opt-in seat presence.",
		"",
		"wait rings a supported Claude Code session when it owns the doorbell.",
		"Desktop sessions support it by default. Terminal sessions enable it with",
		"--hook-doorbell=true. The asyncRewake hook waits for unread mail due under",
		"the wake settings hold_normal, hold_low and",
		"debounce and that no hook has announced, then prints the doorbell on stderr",
		"and exits 10, which the installed command turns into the exit code 2 that",
		"wakes the session. It exits quietly when the host cannot run it or the",
		"terminal has not enabled the hook.",
		"",
		"codex-wait is the doorbell of a joined Codex chat. It runs as",
		"an async Codex hook and reads the thread id from the hook input's session_id.",
		"It rings by queueing the doorbell to the thread with codex queue (the",
		"desktop app's binary when CODEX_APP_RUNTIME_CLI_PATH names it), and always",
		"exits 0; a ring that fails prints a systemMessage and is rung again by the",
		"next waiter.",
		"",
		"codex-prompt is prompt for a joined Codex chat: it reads the thread id from",
		"the hook input's session_id, and always exits 0.",
		"",
		"codex-stop reports unread mail at a turn end on an attended joined Codex",
		"chat, as a systemMessage with no block or continuation; otherwise prints",
		"nothing and always exits 0.")
	if handled, err := parseFlagsAllowPositionals(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if fs.NArg() == 0 || fs.Arg(0) != "seat-status" && fs.NArg() != 1 {
		return UsageError("coop hook needs exactly one of: session-start, pre-compact, stop, prompt, seat-status, wait, codex-wait, codex-prompt, codex-stop")
	}
	switch fs.Arg(0) {
	case "session-start":
		return writeCoopSessionStart(os.Stdout, os.Stdin, time.Now())
	case "pre-compact":
		return writeCoopCompaction(os.Stdin)
	case "stop":
		return writeCoopStop(os.Stdin, os.Stdout)
	case "prompt":
		return writeCoopPrompt(os.Stdin, os.Stdout)
	case "seat-status":
		statusFlags := flag.NewFlagSet("coop hook seat-status", flag.ContinueOnError)
		statusHostPID := statusFlags.Int("host-pid", 0, "PID of the process that ran the hook ($PPID)")
		if handled, err := parseFlags(statusFlags, fs.Args()[1:], usage); err != nil {
			return err
		} else if handled {
			return nil
		}
		return writeClaudeSeatStatus(os.Stdin, *statusHostPID)
	case "wait":
		return runCoopWait(context.Background())
	case "codex-wait":
		return runCoopWaitCodex(context.Background(), os.Stdin)
	case "codex-prompt":
		return runCoopPromptCodex(os.Stdin, os.Stdout)
	case "codex-stop":
		return runCoopStopCodex(os.Stdin, os.Stdout)
	default:
		return UsageError("coop hook needs exactly one of: session-start, pre-compact, stop, prompt, seat-status, wait, codex-wait, codex-prompt, codex-stop")
	}
}

// coopHookContext reads the participant from AM_ME, AM_ROOT and the session
// pin alone, with no .amqrc discovery. me is "" when AM_ME is not a valid
// handle, and root is "" when AM_ROOT is unset or relative. err reports pin
// evidence that does not match AM_ROOT, which amq env also refuses. session
// comes only from a pin that matches.
func coopHookContext() (root, me, session string, err error) {
	if me, err = normalizeHandle(os.Getenv(envMe)); err != nil {
		return "", "", "", nil
	}
	root = strings.TrimSpace(os.Getenv(envRoot))
	if !filepath.IsAbs(root) {
		return "", me, "", nil
	}
	root = absPath(filepath.Clean(root))
	pin, err := loadSessionPin()
	if err != nil {
		return root, me, "", err
	}
	if !pin.Present {
		return root, me, "", nil
	}
	mismatch, err := sessionPinMismatchWithPin(root, pin)
	if err != nil {
		return root, me, "", err
	}
	if mismatch != nil {
		return root, me, "", mismatch
	}
	return root, me, pin.Session, nil
}

func coopHookOwed(root, me, session string, now time.Time) ([]owedRequest, error) {
	id, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return nil, err
	}
	r, err := fsq.OpenDeliveryRoot(root, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	return turnOwed(r, me, session, now)
}

func writeCoopSessionStart(w io.Writer, stdin io.Reader, now time.Time) error {
	root, me, session, err := coopHookContext()
	if err != nil || root == "" || me == "" {
		return nil
	}
	completeCoopCompaction(stdin, root, me)
	if info, err := os.Stat(fsq.AgentBase(root, me)); err != nil || !info.IsDir() {
		return nil
	}
	notifyRulesChangedAtSessionStart(root, me)
	peers := coopHookPeers(root, me, now)
	unread, unreadErr := coopHookUnread(root, me)

	var b strings.Builder
	b.WriteString("AMQ coop: me=" + me)
	if session != "" {
		b.WriteString(" session=" + session)
	}
	if len(peers) > 0 {
		b.WriteString(" peers=" + strings.Join(peers, ","))
	}
	b.WriteString(".")
	switch {
	case unreadErr != nil:
		fmt.Fprintf(&b, "\nInbox: could not read the inbox (%v). Run amq drain --for-turn.", unreadErr)
	case unread > 0:
		fmt.Fprintf(&b, "\nInbox: %d unread. Run amq drain --for-turn.", unread)
	}
	b.WriteString("\nRequests still owed an answer: amq thread open --owed-by " + me + ".")
	if owed, err := coopHookOwed(root, me, session, now); err != nil {
		fmt.Fprintf(&b, "\nCould not read request clocks: %s", sanitizeForTTY(err.Error()))
	} else if len(owed) > 0 {
		b.WriteByte('\n')
		b.WriteString(strings.TrimSuffix(owedRequestLines(owed, now), "\n"))
	}
	if read, err := readStandingOrders(root, me, session, now, false); err != nil {
		fmt.Fprintf(&b, "\nCould not read standing orders: %s", sanitizeForTTY(err.Error()))
	} else {
		if read.warning != nil {
			fmt.Fprintf(&b, "\nSome standing-order messages could not be read: %s", sanitizeForTTY(read.warning.Error()))
		}
		for _, order := range read.orders {
			fmt.Fprintf(&b, "\nStanding order: %s", coopHookStandingOrderText(order.Body))
		}
	}
	if claimed := coopHookClaimedBeads(me); len(claimed) > 0 {
		if len(claimed) == 1 {
			fmt.Fprintf(&b, "\nActive claimed bead: %s (bd show %s; renew lease with bd --actor %s heartbeat %s).", claimed[0], claimed[0], me, claimed[0])
		} else {
			fmt.Fprintf(&b, "\nActive claimed beads: %s (renew lease with bd --actor %s heartbeat <id>).", strings.Join(claimed, ", "), me)
		}
	}
	seat := readSeatDoorbell(root, me)
	switch {
	case seat.ringer == doorbellNone:
		// An attended seat is never typed into, so no wake mode changes the
		// wording.
		b.WriteString("\nAttended seat: no automatic wake. When mail shows at a prompt or turn end, run amq drain --for-turn. Do not run a watcher or polling loop.")
	case seat.ringer == doorbellTyped:
		b.WriteString("\nA wake rings this terminal when mail arrives; do not run amq watch, amq monitor or a polling loop.")
	case seat.hookPublished:
		// The live wake types the doorbell whenever no waiter holds it, so
		// this seat has a ringer whether or not its hook runs.
		b.WriteString("\nA hook wakes this session when mail arrives; a wake types the doorbell only when no hook waits. Do not run amq watch, amq monitor or a polling loop.")
	case coopWaitRings(seat.optIn):
		b.WriteString("\nA hook wakes this session when mail arrives after a turn ends; do not run amq watch, amq monitor or a polling loop.")
	default:
		b.WriteString("\nNo wake: run amq drain --for-turn between tasks.")
	}

	banner := fmt.Sprintf("AMQ coop: %d peer(s)", len(peers))
	if unread > 0 {
		banner += fmt.Sprintf(", %d unread", unread)
	}
	type hookSpecific struct {
		HookEventName     string `json:"hookEventName"`
		AdditionalContext string `json:"additionalContext"`
	}
	out, err := json.Marshal(struct {
		HookSpecificOutput hookSpecific `json:"hookSpecificOutput"`
		SystemMessage      string       `json:"systemMessage"`
	}{hookSpecific{"SessionStart", b.String()}, banner})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", out)
	return err
}

type standingOrderRead struct {
	orders      []board.StandingOrder
	warning     error
	headerReads int
}

const standingOrderCacheScanMargin = 5 * time.Minute

func readStandingOrders(root, me, session string, now time.Time, writeCache bool) (standingOrderRead, error) {
	return readStandingOrdersScan(root, me, session, now, writeCache, false)
}

func readStandingOrdersScan(root, me, session string, now time.Time, writeCache, fullScan bool) (standingOrderRead, error) {
	base := root
	if pinned := strings.TrimSpace(os.Getenv(envBaseRoot)); filepath.IsAbs(pinned) {
		pinned = absPath(filepath.Clean(pinned))
		if session == "" && root == pinned || session != "" && root == filepath.Join(pinned, session) {
			base = pinned
		}
	}
	identity, err := fsq.SnapshotDeliveryRoot(base)
	if err != nil {
		return standingOrderRead{}, err
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(base, identity)
	if err != nil {
		return standingOrderRead{}, err
	}
	defer func() { _ = deliveryRoot.Close() }()
	cache := loadStandingOrderHeaderCache(deliveryRoot, base)
	if !cache.loaded && !writeCache {
		return standingOrderRead{}, deliveryRoot.VerifyBase()
	}
	now = now.UTC()
	cutoff := time.Time{}
	var previousScan time.Time
	var cached []thread.Entry
	if cache.loaded && cache.scannedAt != "" && !fullScan {
		previousScan, _ = time.Parse(time.RFC3339Nano, cache.scannedAt)
		if !now.Before(previousScan) {
			cutoff = previousScan.Add(-standingOrderCacheScanMargin)
		}
		for path, record := range cache.records {
			if record.Header.Thread != board.OrdersThread {
				continue
			}
			absolute := filepath.Join(base, filepath.FromSlash(path))
			current, stable, err := fsq.LstatVersion(absolute, now)
			if os.IsNotExist(err) {
				cutoff = time.Time{}
				cached = nil
				break
			}
			if err != nil {
				return standingOrderRead{}, err
			}
			previous, ok := fsq.FileVersionFromFields(record.Version)
			if !ok || !stable || previous != current {
				cutoff = time.Time{}
				cached = nil
				break
			}
			entry := thread.EntryFromHeader(record.Header)
			entry.ContextError = record.ContextError
			entry.Occurrences = []thread.Occurrence{{Path: absolute, Version: current}}
			cached = append(cached, entry)
		}
	}
	var scanErrors []error
	scanStarted := now.UTC()
	scan, err := thread.CollectAllCached([]thread.ScanRoot{{Root: base, Agents: []string{thread.HumanHandle}, CountReads: true}}, cutoff, cache, func(path string, err error) error {
		scanErrors = append(scanErrors, fmt.Errorf("%s: %w", path, err))
		return nil
	})
	if err != nil {
		return standingOrderRead{}, err
	}
	entries := make([]thread.Entry, 0, len(scan.Entries)+len(cached))
	seen := map[string]bool{}
	for _, entry := range append(slices.Clone(scan.Entries), cached...) {
		if entry.Thread != board.OrdersThread || seen[entry.ID] {
			continue
		}
		seen[entry.ID] = true
		entries = append(entries, entry)
	}
	cacheComplete := len(scanErrors) == 0
	for _, entry := range entries {
		if len(entry.Occurrences) == 0 || !entry.Occurrences[0].Version.Fields().Complete() || !entry.Occurrences[0].Version.Fields().Exists {
			cacheComplete = false
			break
		}
	}
	advanceScan := previousScan.IsZero() || !now.Before(previousScan) && now.Sub(previousScan) >= standingOrderCacheScanMargin
	if cacheComplete {
		if advanceScan {
			cache.scannedAt = scanStarted.Format(time.RFC3339Nano)
		}
		cache.Store(thread.ScanResult{Entries: entries})
	} else if writeCache && (!cache.loaded || fullScan) {
		// An owner action leaves an unadvanced baseline after an incomplete
		// scan. Seats then rescan fully and report unread files. An import
		// also resets an existing baseline: its historical IDs can predate
		// the incremental cutoff even though their files are new.
		if fullScan {
			cache.scannedAt = ""
		}
		cache.forceWrite = true
		cache.Store(thread.ScanResult{Entries: entries})
	}
	result := standingOrderRead{headerReads: scan.HeaderReads}
	if len(scanErrors) > 0 {
		result.warning = fmt.Errorf("%d file(s), first: %w", len(scanErrors), scanErrors[0])
	}
	role := ""
	agent, err := agentidentity.Read(root, me)
	if err != nil && !os.IsNotExist(err) {
		return standingOrderRead{}, fmt.Errorf("read launch role: %w", err)
	}
	if err == nil && agent.Launch != nil {
		role = agent.Launch.Role
	}
	orders := board.StandingOrdersForSeat(entries, session, role)
	result.orders = orders
	ids := make([]string, len(orders))
	for i, order := range orders {
		ids[i] = order.ID
	}
	if len(ids) == 0 {
		return result, deliveryRoot.VerifyBase()
	}
	withBodies, err := thread.CollectNamedRoot(deliveryRoot, board.OrdersThread, []string{thread.HumanHandle}, ids, true)
	if err != nil {
		return standingOrderRead{}, err
	}
	bodies := make(map[string]string, len(withBodies))
	for _, entry := range withBodies {
		bodies[entry.ID] = entry.Body
	}
	for i := range orders {
		orders[i].Body = bodies[orders[i].ID]
	}
	result.orders = orders
	return result, deliveryRoot.VerifyBase()
}

func coopHookStandingOrderText(body string) string {
	body = strings.Map(func(r rune) rune {
		if format.IsControl(r) || format.IsBidiControl(r) {
			return ' '
		}
		return r
	}, body)
	return strings.Join(strings.Fields(body), " ")
}

// coopHookPeers lists the other mailboxes under root, with "(active)" on
// each peer whose presence is recent.
func coopHookPeers(root, me string, now time.Time) []string {
	agents, _ := fsq.ListAgents(root)
	var peers []string
	for _, agent := range agents {
		if agent == me {
			continue
		}
		if _, err := normalizeHandle(agent); err != nil {
			continue
		}
		if p, err := presence.Read(root, agent); err == nil {
			if seen, err := time.Parse(time.RFC3339Nano, p.LastSeen); err == nil && now.Sub(seen) < coopHookPeerActive {
				agent += "(active)"
			}
		}
		peers = append(peers, agent)
	}
	return peers
}

// coopWaitRings reports whether the waiter is this session's doorbell when
// no wake rings: amq coop install-hooks installed it, and the session keeps
// it in the background. optIn is the seat's opt-in from its one seat read.
func coopWaitRings(optIn bool) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	commands, err := claude.MarkedHookCommands(home, "Stop", coopHookMarker)
	if err != nil || !slices.ContainsFunc(commands, ownsCoopHook(true)) {
		return false
	}
	return coopWaitRunsInBackground(optIn)
}

// coopHookUnread counts messages in inbox/new the way amq list --new does.
func coopHookUnread(root, me string) (int, error) {
	pending, err := coopStopPending(root, me)
	return len(pending), err
}

// coopHookClaimedBeads queries the local Beads tracker read-only for
// in-progress beads assigned to me. Any error or missing binary fails open
// with nil so SessionStart stays fast and tracker-optional.
func coopHookClaimedBeads(me string) []string {
	bdPath, err := exec.LookPath("bd")
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), coopHookBeadTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bdPath, "--readonly", "--sandbox", "list", "--status", "in_progress", "--assignee", me, "--json", "--brief", "--limit", "20")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return parseClaimedBeadIDs(out)
}

func parseClaimedBeadIDs(raw []byte) []string {
	type row struct {
		ID string `json:"id"`
	}
	var rows []row
	if err := json.Unmarshal(raw, &rows); err != nil {
		var env struct {
			Data []row `json:"data"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return nil
		}
		rows = env.Data
	}
	var ids []string
	for _, r := range rows {
		id := strings.TrimSpace(r.ID)
		if id != "" && !strings.ContainsAny(id, " \t\r\n") && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}
