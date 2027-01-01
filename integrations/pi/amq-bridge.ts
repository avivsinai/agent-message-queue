// AMQ pi bridge: makes a live pi session reachable by amq-remote target kind
// `pi`. The wire contract is docs/pi-bridge-protocol.md; this file is the
// extension side of it. The adapter writes requests/; this extension writes
// receipts/, events/, and bridge.liveness.
import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import childProcess from "node:child_process";
import { randomBytes, randomUUID } from "node:crypto";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { fileURLToPath } from "node:url";

export const PROTOCOL = "amq:pi-bridge:v1";
// BRIDGE_REVISION names the implementation rules the adapter relies on
// (docs/pi-bridge-protocol.md, bridge revision). The adapter sends no new
// requests to a bridge that publishes a lower revision or none. Revision 4
// is revision 3 plus pi's session id in liveness; revision 5 adds the exact
// cancel of one request (cancels/<ref>.json); revision 6 adds the granted
// request and the guard that asks the person at the terminal before its
// tool calls run. Revision 7 adds the wake doorbell exchange
// (docs/pi-bridge-protocol.md, doorbell): the wake asks an idle serving pi
// to show the fixed doorbell as a visible custom message that starts one
// turn. The bridge claims one exclusive decision file per attempt, shows
// the line, and publishes the matching message_start as the acceptance
// result. The wake sends no mail content on this path. Revision 8 adds the
// optional session_file path in bridge.liveness (omitted when unavailable).
// Revision 9 allows a busy serving pi to claim and queue a wake doorbell via
// pi's followUp delivery (at most one queued doorbell per generation) when the
// wake request asks with bridge_revision >= 9. Revision 10 adds the wake's
// urgent-steer request (docs/pi-bridge-protocol.md, bridge revision 10): a
// separate urgent-steer record under urgent-steer/ sends the fixed steer line
// as a custom message through pi.sendMessage(..., {deliverAs: "steer"}) at the
// end of a tool step, without touching the ordinary request path.
// Revision 11 adds conditional shutdown: a generation- and deadline-bound
// request stops an idle TUI with a clean editor and no extension prompt.
// Revision 12 adds process- and generation-bound prompt provenance and the
// live open-prompt count used to retain long dialog incidents for diagnosis.
// Revision 13 publishes the exact owner-input capture endpoint in liveness;
// Observed TUI input reaches the agent before its bounded asynchronous observation.
// The bridge holds words until its fixed sidecar helper proves exact consent.
export const BRIDGE_REVISION = 13;
// DOORBELL_BUSY_REVISION is the lowest doorbell request bridge_revision that
// asks the bridge to claim and queue a doorbell while pi is busy.
const DOORBELL_BUSY_REVISION = 9;
// URGENT_STEER_REVISION is the lowest urgent-steer record bridge_revision
// the bridge serves. Behind a host's deliver it serves one only with busyDoorbell.
const URGENT_STEER_REVISION = 10;
const SHUTDOWN_REVISION = 11;
// GRANT_REVISION is the lowest request bridge_revision that may carry
// granted: true.
const GRANT_REVISION = 6;
// DOORBELL_LINE is the fixed visible line the bridge shows; it matches the
// harness doorbell constant (internal/harness), so a reader of the
// transcript sees the same text a typed doorbell leaves.
export const DOORBELL_LINE = ": AMQ doorbell run amq drain --for-turn then act on actionable mail";
// URGENT_STEER_LINE is the fixed text the urgent-steer exchange sends as one
// steered custom message (docs/pi-bridge-protocol.md, bridge revision 10). The
// message_start of that custom message, with the record's cohort and
// generation, is the only completion evidence.
export const URGENT_STEER_LINE =
  "AMQ urgent mail arrived during this turn. Run `amq drain --for-turn` now and act on the urgent mail. Do not abandon or repeat the current task.";
// DOORBELL_ATTEMPT bounds the attempt id the wake mints: one durable id per
// pending cohort, lowercase alphanumerics and dashes.
const DOORBELL_ATTEMPT = /^[a-z0-9][a-z0-9-]{0,63}$/;
// DOORBELL_DONE_MAX bounds the attempts this runtime remembers as decided;
// past it the set resets, because every request is also gated by its
// generation and deadline on a re-read.
const DOORBELL_DONE_MAX = 128;
// A request carries the bridge_revision its adapter requires. A request
// without one comes from an adapter that predates the revision fence and is
// refused, so an old adapter cannot send work through this bridge.
const MIN_ADAPTER_REVISION = 3;
const PROMPT_HELPER = path.join(path.dirname(fileURLToPath(import.meta.url)), "amq-remote");

const HEARTBEAT_MS = 2000;
// OWNER_STALE_MS is how long a live liveness record keeps the mailbox for
// its generation. One bridge serves a mailbox: another bridge starts only on
// a record that is older, not live, absent, or written by an earlier image of
// its own process (fromEarlierImage), and a request is closed uncertain as an
// orphan only when its last event is older. It is far longer than the
// adapter's 5-second staleness, so a stalled owner keeps its mailbox and its
// running request. The wake's wakePiBridgeOwnerStale
// (internal/cli/wake_pi_bridge.go) must match it.
const OWNER_STALE_MS = 60_000;
// SHUTDOWN_FLUSH_MS bounds how long session_shutdown waits for queued
// activity records.
const SHUTDOWN_FLUSH_MS = 1000;
const POLL_MS = 200; // the adapter waits 2 s for a receipt after it publishes a request
// A poll lists a directory only when it changed, and in any case every
// RECONCILE_MS. A listing within COARSE_MTIME_MS of the directory's mtime is
// repeated, because a coarse mtime cannot show a change made later in the
// same tick.
const RECONCILE_MS = 5 * 60 * 1000;
const COARSE_MTIME_MS = 2000;
const START_GRACE_MS = 5000; // an idle pi that has not started a follow-up by then dropped it
const MAX_EVENT_TEXT = 256 * 1024;
// Activity records are a bounded, best-effort view of the whole session for
// the relay's session panel and the session mirror
// (docs/pi-bridge-protocol.md, activity). Text is cut to the relay frame's
// plaintext cap. Past 4 MiB, a starting run replaces the file with the
// records of the run before it, so a reader that has not read that run's end
// still finds it; past 16 MiB the file is truncated at any record.
const MAX_ACTIVITY_TEXT = 48000;
const MAX_ACTIVITY_FILE = 4 * 1024 * 1024;
const MAX_ACTIVITY_FILE_HARD = 16 * 1024 * 1024;
// ACTIVITY_VERSION is the activity record version liveness publishes: 2
// records runs (run, run_start, settled) and the request ref on its user
// record.
const ACTIVITY_VERSION = 2;
const SESSION_ID = /^[A-Za-z0-9](?:[A-Za-z0-9._-]{0,126}[A-Za-z0-9])?$/;
const REQUEST_FILE = /^(amqr1_[a-z2-7]{16,472})\.json$/;
const HANDLE = /^[a-z0-9_][a-z0-9_-]*$/;
const TERMINAL = new Set(["completed", "failed", "cancelled", "refused", "uncertain"]);

type EventFields = { event: string; text?: string; error?: string; reason?: string; kind?: "shutdown"; session_generation?: string };

// AmqIdentity is the AMQ participation identity: the queue root and the
// handle pi runs as.
export type AmqIdentity = { root: string; handle: string };

// AmqRequest is a request the bridge admitted and hands to a host's
// delivery. origin is present only when the request carries a valid one
// (docs/pi-bridge-protocol.md, requests); it is display text, never
// authority.
export type AmqRequest = { ref: string; text: string; notAfter: string; origin?: { carrier: string; name: string } };

// AmqOutcome is what a host's delivery reports for the request it was
// handed: started at its real admission, then exactly one terminal outcome.
export type AmqOutcome =
	| { event: "started" }
	| { event: "completed"; text: string }
	| { event: "failed" | "uncertain"; error: string }
	| { event: "cancelled" }
	| { event: "refused"; reason: "expired"; error?: string };

// AmqDelivery replaces the bridge's own hand-off to pi. busy reports that a
// request would have to wait behind other work, so the bridge refuses it
// busy. A non-empty string gives the operator-visible reason. send runs right after the receipt is claimed; the host reports the
// request's start and outcome through report, and the bridge then does no
// correlation of its own for that request.
export type AmqDelivery = {
	busy(ctx: ExtensionContext): boolean | string;
	send(ctx: ExtensionContext, request: AmqRequest, report: (outcome: AmqOutcome) => void): void;
};

// AmqBridgeOptions lets a host application embed the bridge. Every option
// is optional, and the defaults are the behaviour of the plain extension.
export type AmqBridgeOptions = {
	// identity resolves root and handle; ctx is undefined before the session
	// starts. Default: AM_ROOT and AM_ME.
	identity?: (ctx: ExtensionContext | undefined) => AmqIdentity | undefined;
	// deliver default: sendUserMessage as a follow-up, correlated by the
	// bridge itself.
	deliver?: AmqDelivery;
	// busyDoorbell lets AMQ queue its two fixed lines, the wake doorbell and
	// the urgent line, into a turn that pi already runs. It matters only
	// together with deliver, whose busy still decides for remote requests and
	// for a doorbell when no agent run is active. Default: false.
	busyDoorbell?: boolean;
	// upgrade is the host's own remedy for an owner whose bridge is too
	// old, published in liveness. Default: none.
	upgrade?: string;
	// seatStatus writes running and idle to presence hook_activity in a TUI
	// session only. It never changes the manual status, note or last_seen
	// heartbeat. In another mode it reports nothing. Default: false.
	seatStatus?: boolean;
};

// AmqDialog is a prompt an extension shows in its own terminal UI and also
// offers in Buzz. Option i is shown as number i+1; deny marks the option ❌
// picks. signal aborts when the terminal answered first. promptId carries an
// explicit lowercase canonical RFC 4122 UUID when the caller shares the same
// invocation ID with pi's prompt event; absent it, the bridge never guesses.
export type AmqDialog = { title: string; body?: string; options: { label: string; deny?: boolean }[]; signal?: AbortSignal; promptId?: string };

// AmqDialogAnswer is the owner's verified choice from Buzz: an index into
// the dialog's options.
export type AmqDialogAnswer = { by: "buzz"; index: number };

// AmqBridge is the handle registerAmqBridge returns. openDialog resolves the
// owner's Buzz answer, or undefined when the terminal keeps the decision: no
// Buzz binding serves this pi, the signal aborted, the dialog expired, or
// Buzz failed. It never rejects.
export type AmqBridge = { openDialog(d: AmqDialog): Promise<AmqDialogAnswer | undefined> };

type Bridge = {
	dir: string;
	identity: AmqIdentity;
	deliver: AmqDelivery | null;
	busyDoorbell: boolean;
	upgrade: string;
	ctx: ExtensionContext;
	generation: string;
	// captureObservers owns helpers waiting for consent. Teardown kills them
	// before owner words can cross the bridge-to-helper boundary.
	captureObservers: Set<childProcess.ChildProcess>;
	surface: string;
	// ready is true only after pi has an active model. Until then the wake
	// must hold its doorbell instead of starting a session that cannot run it.
	ready: boolean;
	timers: ReturnType<typeof setInterval>[];
	// retired is set when the bridge stops serving for good; owns is false then.
	retired: boolean;
	handled: Set<string>;
	// shutdowns holds discovered shutdown refs until their terminal event.
	shutdowns: Set<string>;
	// pending holds each listed ref not handled yet, with its request's
	// mtime; it is the work a poll examines.
	pending: Map<string, number>;
	// listed holds, for each directory that the poll reads, its mtime at the
	// last listing and the time of that listing.
	listed: Record<"requests" | "cancels" | "doorbell", { mtime: number; at: number }>;
	// record is what the last liveness record that this bridge read or wrote
	// names, and the stamp of its file.
	record: { stamp: string; generation: unknown; pid: unknown } | null;
	// cancelsOpen holds the refs of cancel files not applied yet; cancelsDone
	// the refs of cancel files that need no more work.
	cancelsOpen: Set<string>;
	cancelsDone: Set<string>;
	// refusals holds a refusal decided for a ref whose append failed. The
	// ref is never examined again; only this same refusal is retried.
	refusals: Map<string, EventFields>;
	inflight: Inflight | null;
	// orphans holds the receipts of other generations that may still need
	// closing; null until receipts/ is listed.
	orphans: Set<string> | null;
	// orphanRetry holds orphan refs whose closing append failed. Their
	// bytes may be on disk without being durable, so they are appended
	// again until an append succeeds.
	orphanRetry: Set<string>;
	// revisionNoticeShown limits the old-adapter notice to once per runtime.
	revisionNoticeShown: boolean;
	// gateDialogs tracks advisory gate-dialog prompt_ids written by this
	// bridge generation under extensions/pi-bridge/gate-dialogs/ (never
	// .wake.dialog, never a wake hold).
	gateDialogs: Set<string>;
	// urgentSteer is the state of the wake's urgent-steer exchange in this
	// generation. waiting is the cohort of the line that pi holds and has not
	// started, "" for none. sent maps the cohort of each line handed to pi to
	// the message ids that the line announces. done holds the message ids that
	// need no line: a line for them started, or this seat drained them.
	// finished holds the cohorts whose message ids are all done; their request
	// files are not read again.
	urgentSteer: { waiting: string; sent: Map<string, string[]>; done: Set<string>; finished: Set<string> };

	// doorbell is the state of the wake doorbell exchange: claimed holds each
	// claimed attempt awaiting its matching message_start, queued names the
	// single queued-not-yet-started doorbell of this generation (at most one),
	// done holds the attempts decided or seen expired so a poll never
	// re-examines them, and turn is the accepted attempt whose model turn is
	// running, mirrored to its turn attestation file the wake reads.
	doorbell: { claimed: Map<string, number>; queued: { attempt: string; queuedAt: number; enqueued: boolean } | null; done: Set<string>; turn: string; agentEnded: boolean };
	ownerNotice: { shown: boolean };
	displaced: (b: Bridge) => void;
	// endpointStateDir is the endpoint this bridge reports owner input to.
	endpointStateDir: string;
	// sessionId is pi's own session id; "" disables activity records.
	sessionId: string;
	// turn is the id of the open turn, "" outside one. turns counts turns.
	turn: string;
	turns: number;
	// seq numbers activity records within this runtime.
	seq: number;
	// run is the id of the open run, from the first agent_start after a
	// settle, or from the start of a bridge that begins during the run, to the
	// next agent_settled; "" outside one. runs counts runs.
	// runActive reads it to decide what pi does with the bridge's own lines.
	run: string;
	runs: number;
	// runOutcome is the open run's last agent_before_settle outcome.
	runOutcome: string;
	// runStartAt is the byte offset in the activity file where the last
	// run_start record was written, -1 before the first. Only the activity
	// writer reads and sets it.
	runStartAt: number;
	activity: ActivityWriter;
	// requestUser identifies the in-flight request whose own user
	// message started and has not ended yet: the first user message, after
	// the hand-off, whose text is the request's text.
	requestUser: { ref: string; text: string } | null;
};

type Inflight = {
	ref: string;
	text: string;
	deliveredAt: number;
	started: boolean;
	// tagged is true once the request's own user message started.
	tagged: boolean;
	// arm is the guard arm of a granted request, "" for any other request.
	arm: string;
	lastText: string;
	lastError: string;
	// finalText is the text of the request's last assistant message when
	// that message is a final answer: stop reason "stop" and no tool call.
	// "" while the run is mid-tool-use or its last message is not final.
	finalText: string;
	// last is how the request's last assistant message ended: "tools" when it
	// calls a tool, "answered" when it calls none, or pi's own "error" or
	// "aborted". "" before the first one.
	last: "" | "tools" | "answered" | "error" | "aborted";
	// outcome is what agent_before_settle reported after the last assistant
	// message, "" before that.
	outcome: string;
	// terminal is the decided outcome. The request stays in flight until
	// that event is durably appended, so a failed write is retried.
	terminal: EventFields | null;
};

let inactiveNoticeShown = false;

// The guard of granted tasks (docs/pi-bridge-protocol.md, bridge revision
// 6). While any arm is open, every tool call except pi's own read-only
// built-ins waits for the typed yes of the person at the terminal. The arms
// are state of this module instance plus one file per pi process,
// granted-guard.<pid>.json in the bridge directory; no mailbox object holds
// them, so a displaced bridge, a new session or a reload keeps them. An arm
// ends only when its hand-off failed synchronously, or when its granted
// message started in a session, that session then settled with no pending
// message, and after that the person started a new run in that session;
// otherwise it stays for the life of the pi process.
type Arm = {
	ref: string;
	// tagged: the granted message started. owner is the registration whose
	// session ran it, the only one whose events settle or end the arm.
	tagged: boolean;
	owner: ExtensionAPI | null;
	// settled: the owner's session settled after the tag with no pending
	// message.
	settled: boolean;
	dir: string;
	armedAt: string;
};
const arms = new Map<string, Arm>();
// guardRestored holds the bridge directories whose guard file this module
// instance has read.
const guardRestored = new Set<string>();
// GUARD_PID is the pi process that loaded this module. It names the only
// guard file this module reads, writes or removes.
const GUARD_PID = process.pid;
// The on-disk unit is Unix seconds. Keep millisecond precision across reloads.
const GUARD_STARTED = Math.round(performance.timeOrigin) / 1000;
const ARM_ID = /^[0-9a-f]{32}$/;
const READ_ONLY_BUILTINS = new Set(["read", "grep", "find", "ls"]);
const gateTextLimit = 2000;
const gateRowLimit = 20;
// Pi 1.5.2 ExtensionInputComponent (extension-input.js:30-49) adds two
// borders, four single-row spacers, the input and its key hints to the title.
const inputDialogRows = 8;
// The fullscreen dock reserves a transcript row, a widget spacer and two footer rows.
const dockRows = 4;
const gateCannotMeasure = "This pi cannot measure the approval dialog; a task that needs this call must be sent with a signature.";
const gateDenied = "The person at the terminal did not approve this call. It is a call of a task that a linked server sent under a session grant.";
const gateNoTerminal = "This call needs the person's yes at the terminal, and this pi session has no terminal UI.";
const gateTooLong = "This call is too long to show whole at the terminal for approval. A task that needs it must be sent with a signature.";
const gateExtensionLine = "This is a tool of an extension. AMQ cannot see what it does or starts; one yes covers the whole call.";

function guardFile(dir: string): string {
	return path.join(dir, `granted-guard.${GUARD_PID}.json`);
}

// Only the native hand-off and its ownership match use the tagged text.
function handoffText(f: Inflight): string {
	return f.arm ? `${f.text}\n\n[AMQ granted task ${f.arm}]` : f.text;
}

// writeGuard makes this process's guard file in dir hold the open arms of
// dir: it replaces the whole file, mode 0600, or removes it when dir has
// none. It reports whether the file now holds them.
function writeGuard(dir: string): boolean {
	const open = [...arms].filter(([, a]) => a.dir === dir).map(([arm, a]) => ({ arm, ref: a.ref, armed_at: a.armedAt }));
	try {
		if (open.length === 0) {
			fs.rmSync(guardFile(dir), { force: true });
			return true;
		}
		const tmp = writeTemp(dir, JSON.stringify({ pid: GUARD_PID, started: GUARD_STARTED, arms: open }));
		try {
			fs.renameSync(tmp, guardFile(dir));
		} catch (err) {
			fs.rmSync(tmp, { force: true });
			throw err;
		}
		return true;
	} catch {
		return false;
	}
}

// restoreGuard reads this process's guard file in dir once per module
// instance, so the arms an earlier load of the extension in the same pi
// process opened stay open. A file whose start is not this process's start
// was left by an earlier process with the same pid: it is removed and
// restores nothing. A restored arm is not tagged: it ends only with the
// process.
function restoreGuard(dir: string): void {
	if (guardRestored.has(dir)) return;
	guardRestored.add(dir);
	let rec: { pid?: unknown; started?: unknown; arms?: unknown };
	try {
		rec = JSON.parse(fs.readFileSync(guardFile(dir), "utf8"));
	} catch {
		return;
	}
	if (!rec || rec.pid !== GUARD_PID || !Array.isArray(rec.arms)) return;
	// An unknown origin leaves the arms open. Only a known different
	// process start proves that the file is stale.
	if (typeof rec.started === "number" && Number.isFinite(rec.started) && rec.started > 0 && Math.abs(rec.started - GUARD_STARTED) > 1) {
		try {
			fs.rmSync(guardFile(dir), { force: true });
		} catch {
			// It stays; only a process with this pid reads it.
		}
		return;
	}
	for (const a of rec.arms as { arm?: unknown; ref?: unknown; armed_at?: unknown }[]) {
		if (typeof a?.arm !== "string" || !ARM_ID.test(a.arm) || arms.has(a.arm)) continue;
		arms.set(a.arm, { ref: typeof a.ref === "string" ? a.ref : "", tagged: false, owner: null, settled: false, dir, armedAt: typeof a.armed_at === "string" ? a.armed_at : "" });
	}
}

// openArm opens arm for the granted request ref and writes the guard file
// of dir. When the file cannot be written the arm is not opened and it
// returns false, so the request is not sent.
function openArm(dir: string, arm: string, ref: string): boolean {
	arms.set(arm, { ref, tagged: false, owner: null, settled: false, dir, armedAt: new Date().toISOString() });
	if (writeGuard(dir)) return true;
	arms.delete(arm);
	return false;
}

function endArm(arm: string): void {
	const a = arms.get(arm);
	if (!a) return;
	arms.delete(arm);
	writeGuard(a.dir);
}

// settleArms marks settled every tagged arm of owner when pi holds no
// pending message: the granted message started in owner's session and the
// run it joined has settled. The arm stays open until the person types.
function settleArms(owner: ExtensionAPI, ctx: ExtensionContext): void {
	if (arms.size === 0) return;
	let pending = true;
	try {
		pending = ctx.hasPendingMessages();
	} catch {
		// Unknown counts as pending: nothing settles.
	}
	if (pending) return;
	for (const a of arms.values()) {
		if (a.tagged && a.owner === owner) a.settled = true;
	}
}

// endTypedArms ends every settled arm of owner: the person typed a prompt in
// owner's session after the granted run settled, so the run it starts is
// the person's own.
function endTypedArms(owner: ExtensionAPI): void {
	const dirs = new Set<string>();
	for (const [arm, a] of arms) {
		if (!a.settled || a.owner !== owner) continue;
		arms.delete(arm);
		dirs.add(a.dir);
	}
	for (const dir of dirs) writeGuard(dir);
}

// C0, DEL, C1, format controls and Unicode line/paragraph separators.
const HIDDEN = /[\u0000-\u001f\u007f-\u009f\u2028\u2029]|\p{Cf}/gu;

// visible writes every HIDDEN character of text as its \uXXXX escape, one
// per UTF-16 code unit.
function visible(text: string): string {
	return text.replace(HIDDEN, (c) => {
		let out = "";
		for (let i = 0; i < c.length; i++) out += `\\u${c.charCodeAt(i).toString(16).padStart(4, "0")}`;
		return out;
	});
}

// callText is the text the dialog shows for a call's input: every argument,
// escaped by JSON and with no character that can hide text, the same for
// every tool. undefined when the input has no JSON form.
function callText(input: unknown): string | undefined {
	let text: string | undefined;
	try {
		text = JSON.stringify(input, null, 1);
	} catch {
		return undefined;
	}
	// JSON has already escaped controls in its strings. Keep its layout newlines.
	return text === undefined ? undefined : text.split("\n").map(visible).join("\n");
}

type ToolCall = { toolCallId?: unknown; toolName?: unknown; input?: unknown };
type GateResult = { block: true; reason: string } | undefined;

// gate decides one tool call while an arm is open. A call runs only when it
// is a read-only built-in of pi itself, or when the person at the terminal
// types yes; every other answer and every failure blocks it.
async function gate(pi: ExtensionAPI, event: ToolCall, ctx: ExtensionContext): Promise<GateResult> {
	const deny = (reason: string): GateResult => ({ block: true, reason });
	const name = typeof event.toolName === "string" ? event.toolName : "";
	let source: { source?: unknown; path?: unknown } | undefined;
	try {
		source = pi.getAllTools().find((t) => t.name === name)?.sourceInfo as { source?: unknown; path?: unknown } | undefined;
	} catch {
		source = undefined;
	}
	// pi's own tool, not an extension's: a built-in extension's tools also
	// carry source builtin, under the path of that extension.
	const builtin = source?.source === "builtin" && source.path === `builtin:${name}`;
	if (builtin && READ_ONLY_BUILTINS.has(name)) return undefined;
	try {
		if (ctx.mode !== "tui") return deny(gateNoTerminal);
		const text = callText(event.input);
		if (text === undefined || text.length > gateTextLimit) return deny(gateTooLong);
		const shown = visible(name);
		const head = [...arms.values()].some((a) => a.tagged)
			? `A task that a linked server sent wants to run \`${shown}\`:`
			: `A task that a linked server sent may still run in this session. \`${shown}\` wants to run:`;
		const title = [head, text, ...(builtin ? [] : [gateExtensionLine])].join("\n") + `\n\nType yes to run ${shown}. Any other answer does not run it.`;
		const failure = await approvalDialogLayout(text, title);
		if (failure === "unavailable") return deny(gateCannotMeasure);
		if (failure === "too_long") return deny(gateTooLong);
		const answer = await ctx.ui.input(title, "", { signal: ctx.signal });
		return typeof answer === "string" && answer.trim().toLowerCase() === "yes" ? undefined : deny(gateDenied);
	} catch {
		return deny(gateDenied);
	}
}

// approvalDialogLayout uses Pi's glyph widths and wrapping. Character
// counts alone cannot show that an approval fits the terminal.
async function approvalDialogLayout(text: string, title: string): Promise<"too_long" | "unavailable" | undefined> {
	// The dialog title has one cell of padding on either side. Pi's wrapper
	// counts glyph cells and uses the same word breaks as its Text.
	const tui = await import("@earendil-works/pi-tui").catch(() => undefined);
	if (typeof tui?.wrapTextWithAnsi !== "function") return "unavailable";
	const terminalColumns = process.stdout.columns || 80;
	if (terminalColumns < 40) return "too_long";
	const columns = terminalColumns - 2;
	const rows = process.stdout.rows || Infinity;
	const availableTitleRows = rows - inputDialogRows - dockRows;
	if (tui.wrapTextWithAnsi(text, columns).length > gateRowLimit || tui.wrapTextWithAnsi(title, columns).length > availableTitleRows) {
		return "too_long";
	}
	return undefined;
}

type ActionGateDecision = { decision?: unknown; reason?: unknown; display_input?: unknown };
const actionGateUnavailable = "AMQ could not classify this call for one-way-action approval. The call was denied.";
const actionGateDenied = "The owner did not approve this one-way action.";
const actionGateHelperFailed = "AMQ gate check failed, timed out, or was cancelled. The call was denied.";
const actionGateCannotMeasure = "Pi cannot measure the owner-approval dialog. The one-way action was denied.";
const actionGateTooLong = "This one-way action is too long to show whole for owner approval. The call was denied.";
const actionGateMaxInput = 1 << 20;
const actionGateMaxOutput = 64 * 1024;
const actionGatePolicyMaxBytes = 1 << 20;

// readGateConfig applies the shared reader's bound and no-follow rule.
function readGateConfig(file: string): string {
	const before = fs.lstatSync(file);
	if (!before.isFile() || before.mode & 0o022 || before.size > actionGatePolicyMaxBytes) throw new Error("invalid gate policy file");
	const fd = fs.openSync(file, fs.constants.O_RDONLY | fs.constants.O_NONBLOCK | (fs.constants.O_NOFOLLOW || 0));
	try {
		const opened = fs.fstatSync(fd);
		if (!opened.isFile() || opened.mode & 0o022 || opened.size > actionGatePolicyMaxBytes || opened.dev !== before.dev || opened.ino !== before.ino) {
			throw new Error("invalid gate policy file");
		}
		const data = Buffer.alloc(actionGatePolicyMaxBytes + 1);
		let size = 0;
		while (size < data.length) {
			const n = fs.readSync(fd, data, size, data.length - size, size);
			if (n === 0) break;
			size += n;
		}
		if (size > actionGatePolicyMaxBytes) throw new Error("gate policy is too large");
		return data.subarray(0, size).toString("utf8");
	} finally {
		fs.closeSync(fd);
	}
}

// treeIdentity is the same POSIX token fsq.StableTreeIdentity exposes to AMQ.
// Windows has no useful portable dev/inode identity, so it always goes through
// the helper rather than treating a missing policy as proof of a pin match.
function treeIdentity(directory: string): string | undefined {
	if (process.platform === "win32") return undefined;
	const stat = fs.statSync(directory, { bigint: true });
	return `v1:${process.platform}:${stat.dev.toString(16)}:${stat.ino.toString(16)}`;
}

// An absent policy is off and needs no helper at all. Every uncertain read,
// incomplete pin, identity disagreement, or non-directory meta goes to the
// matching binary, which enforces the same boundary and fails closed.
function actionGatePolicyAbsent(identity: AmqIdentity | undefined): boolean {
	const envRoot = process.env.AM_ROOT;
	const root = identity?.root || envRoot;
	const pinsPresent = ["AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID"].some((name) => process.env[name] !== undefined);
	if (identity && envRoot && path.resolve(identity.root) !== path.resolve(envRoot)) return false;
	if (pinsPresent) {
		const base = process.env.AM_BASE_ROOT?.trim();
		const session = process.env.AM_SESSION?.trim() || "";
		if (!envRoot || !base || !path.isAbsolute(base) || (session !== "" && !/^[a-z0-9_-]+$/.test(session))) return false;
		try {
			if (path.resolve(envRoot) !== path.resolve(base, session)) return false;
			const rootID = process.env.AM_ROOT_ID?.trim();
			const baseID = process.env.AM_BASE_ROOT_ID?.trim();
			if (process.env.AM_ROOT_ID !== undefined || process.env.AM_BASE_ROOT_ID !== undefined) {
				if (!rootID || !baseID || treeIdentity(envRoot) !== rootID || treeIdentity(base) !== baseID) return false;
			}
		} catch {
			return false;
		}
	}
	if (root) {
		if (!path.isAbsolute(root)) return false;
		const directory = realPath(root);
		if (!directory) return false;
		const meta = path.join(directory, "meta");
		try {
			// A dangling link must not turn into ENOENT below.
			if (!fs.lstatSync(meta).isDirectory()) return false;
		} catch (error) {
			if ((error as NodeJS.ErrnoException).code !== "ENOENT") return false;
		}
		try {
			const record = JSON.parse(readGateConfig(path.join(meta, "config.json"))) as unknown;
			return record !== null && typeof record === "object" && !Array.isArray(record) && !Object.hasOwn(record, "one_way_actions");
		} catch (error) {
			return (error as NodeJS.ErrnoException).code === "ENOENT";
		}
	}
	const home = process.env.HOME;
	if (!home || !path.isAbsolute(home)) return false;
	try {
		fs.lstatSync(path.join(home, ".amq", "one-way-actions.json"));
	} catch (error) {
		return (error as NodeJS.ErrnoException).code === "ENOENT";
	}
	return false;
}

// actionGate composes the shared one-way-action policy with this call. Owner
// channel presence is not approval: an ask needs a result from Pi's own
// dialog or the owner-verified Buzz answer for this same call and input.
async function actionGate(event: ToolCall, ctx: ExtensionContext, identity: AmqIdentity | undefined, openDialog: AmqBridge["openDialog"]): Promise<GateResult> {
	const deny = (reason: string): GateResult => ({ block: true, reason });
	if (actionGatePolicyAbsent(identity)) return undefined;
	const toolCallId = typeof event.toolCallId === "string" && event.toolCallId !== "" ? event.toolCallId : "";
	// RPC can program its UI. Only an interactive TUI is an owner terminal.
	const terminal = ctx.mode === "tui" && ctx.hasUI;
	const channel = terminal ? "terminal" : remoteBinding(remoteStore(), identity) ? "buzz" : "";
	let request: string;
	let cwd: string;
	try {
		cwd = ctx.cwd || process.cwd();
		request = JSON.stringify({
			session_id: ctx.sessionManager.getSessionId(), harness: "pi", cwd,
			tool_call_id: toolCallId, tool_name: event.toolName, tool_input: event.input,
		});
		if (Buffer.byteLength(request, "utf8") > actionGateMaxInput) return deny("This one-way-action tool call exceeds the shared gate's 1 MiB input limit.");
	} catch {
		return deny(actionGateUnavailable);
	}
	try {
		const args = ["--no-update-check", "gate", "check", "--json"];
		if (identity) args.push("--root", identity.root);
		if (channel) args.push("--owner-channel", channel);
		const decision = await new Promise<ActionGateDecision>((resolve) => {
			const child = childProcess.execFile(
				"amq", args,
				{ cwd, encoding: "utf8", timeout: 6000, maxBuffer: actionGateMaxOutput, signal: ctx.signal },
				(error, stdout) => {
					if (error) return resolve({ decision: "deny", reason: actionGateHelperFailed });
					try {
						resolve(JSON.parse(stdout) as ActionGateDecision);
					} catch {
						resolve({ decision: "deny", reason: actionGateUnavailable });
					}
				},
			);
			// A helper refusal can close stdin early. The result callback still
			// carries the classification; never turn the pipe error into an allow.
			child.stdin?.on("error", () => {});
			child.stdin?.end(request);
		});
		if ((decision.reason !== undefined && typeof decision.reason !== "string") || decision.reason === null) {
			return deny(actionGateUnavailable);
		}
		if (decision.decision === "allow") return undefined;
		if (decision.decision === "deny") {
			return deny(typeof decision.reason === "string" && decision.reason.trim() ? visible(decision.reason) : actionGateUnavailable);
		}
		if (decision.decision !== "ask") return deny(actionGateUnavailable);
		// A policy-off call needs no id; an owner approval always does.
		if (toolCallId === "") return deny("AMQ requires a tool_call_id for one-way-action gate evidence.");
		const title = "AMQ one-way action";
		const reason = typeof decision.reason === "string" && decision.reason.trim() ? visible(decision.reason) : "This one-way action requires owner approval.";
		// The helper owns redaction. Never fall back to raw tool input: a
		// missing display field hides the input instead of exposing credentials.
		const text = typeof decision.display_input === "string"
			? decision.display_input.split("\n").map(visible).join("\n")
			: "input hidden";
		if (text.length > gateTextLimit) return deny(actionGateTooLong);
		const body = `${reason}\n\n${text}\n\nTool call ${visible(toolCallId)}. This answer applies only to that call and the exact input sent to AMQ.`;
		if (terminal) {
			const failure = await approvalDialogLayout(text, body);
			if (failure === "unavailable") return deny(actionGateCannotMeasure);
			if (failure === "too_long") return deny(actionGateTooLong);
			return await ctx.ui.confirm(title, body, { signal: ctx.signal }) ? undefined : deny(actionGateDenied);
		}
		// Never let the Buzz record truncate the approved input or call id.
		if (Buffer.byteLength(title, "utf8") + 1 + Buffer.byteLength(body, "utf8") > MAX_DIALOG_TEXT) return deny(actionGateTooLong);
		const promptId = randomUUID();
		const answer = await openDialog({
			title, body, options: [{ label: "Allow" }, { label: "Deny", deny: true }], signal: ctx.signal, promptId,
		});
		return answer?.by === "buzz" && answer.index === 0 ? undefined : deny(actionGateDenied);
	} catch {
		return deny(actionGateUnavailable);
	}
}

export default function amqPiBridge(pi: ExtensionAPI): void {
	registerAmqBridge(pi, { seatStatus: process.env.AMQ_SEAT_STATUS === "1" });
}

// registerAmqBridge registers the bridge on pi. A host application passes
// its own identity, delivery, or upgrade remedy; without options this is
// the plain extension.
export function registerAmqBridge(pi: ExtensionAPI, options: AmqBridgeOptions = {}): AmqBridge {
	void readProcessStart().then(() => {
		if (bridge && owns(bridge)) writeLiveness(bridge, true);
	});
	// The guard does not use the mailbox: these handlers read only the arms,
	// so a pi that lost or never took its mailbox stays guarded. pi emits
	// session_start, which restores the guard file, before any run.
	pi.on("tool_call", async (event, ctx) => {
		const invokingSession = session;
		const invokingBridge = bridge;
		const invokingIdentity = who();
		if (arms.size > 0) {
			const verdict = await gate(pi, event, ctx);
			if (verdict) return verdict;
		}
		const gateOwner: GateDialogOwner = { session: invokingSession, bridge: invokingBridge, identity: invokingIdentity };
		return actionGate(event, ctx, invokingIdentity, (d) => openGateDialog(d, gateOwner));
	});
	pi.on("agent_settled", (_event, ctx) => settleArms(pi, ctx));
	// pi emits input before the run that the input starts.
	pi.on("input", (event) => {
		if (arms.size > 0 && event.source === "interactive" && event.streamingBehavior === undefined) endTypedArms(pi);
		if (event.source === "interactive") {
			const b = bridge;
			// Pi has already accepted this input. One helper consents its own
			// exact-binding connection, prints ready, and only then receives words.
			// Observation is asynchronous and fail-open: no error changes the event.
			if (b && event.text && b.sessionId) {
				try {
					if (b.ctx.mode !== "tui" || !b.ctx.hasUI) return undefined;
					const generation = b.generation;
					let reported = false;
					let phase: "consent" | "ready" | "submitted" | "refused" | "saved" = "consent";
					let buffered = "";
					const unknown = () => {
						if (reported || bridge !== b) return;
						reported = true;
						try {
							notify(b.ctx, "amq-bridge: owner-input capture outcome unknown; verify its evidence before treating it as recorded.");
						} catch {
							// Observation never changes input or escapes an async callback.
						}
					};
					const child = childProcess.execFile(PROMPT_HELPER, ["pi", "prompt-hook", "--root", b.identity.root, "--session", b.sessionId, "--target", `pi:${b.identity.handle}`, "--generation", generation], {
						cwd: b.ctx.cwd || process.cwd(), timeout: 5000, maxBuffer: 1024,
						stdio: ["pipe", "pipe", "ignore"],
					}, (error, stdout) => {
						try {
							if (bridge === b) b.captureObservers.delete(child);
							// execFile's callback has the same complete stdout as the data
							// stream. Parsing both must not report the same outcome twice.
							transcript(stdout);
							transcript("\n");
							if (error || (phase !== "saved" && phase !== "refused")) unknown();
						} catch {
							unknown();
						}
					});
					const transcript = (chunk: Buffer | string) => {
						buffered += String(chunk);
						while (true) {
							const newline = buffered.indexOf("\n");
							if (newline < 0) return;
							const line = buffered.slice(0, newline);
							buffered = buffered.slice(newline + 1);
							if (line === "") continue;
							if (phase === "consent") {
								if (line === "refused") { phase = "refused"; continue; }
								if (line !== "ready") { unknown(); continue; }
								phase = "ready";
								// A synchronous write has no intervening JS turn. The exact
								// serving generation must still own this input immediately here.
								if (bridge !== b || b.generation !== generation || b.sessionId !== sessionIdOf(b.ctx) || !owns(b)) {
									b.captureObservers.delete(child);
									child.kill();
									return;
								}
								child.stdin?.end(event.text);
								phase = "submitted";
							} else if (phase === "submitted" && (line === "saved" || line === "refused")) {
								phase = line;
							} else if (phase !== "saved" && phase !== "refused") {
								unknown();
							}
						}
					};
					b.captureObservers.add(child);
					child.on("error", unknown);
					child.stdin?.on("error", unknown);
					child.stdout?.on("data", (chunk: Buffer | string) => {
						try { transcript(chunk); } catch { unknown(); }
					});
					child.unref();
				} catch {
					// Capture is optional; input is never held for it.
				}
			}
		}
		return undefined;
	});

	let bridge: Bridge | null = null;
	// ownerNotice limits the notices about another bridge to once.
	const ownerNotice = { shown: false };
	// waiting is the beat of a pi that does not serve its mailbox: another
	// live bridge held it off at session_start, or displaced it. A record
	// that is absent or not live is taken at the next beat. A live record is
	// taken only after two of these beats at least a beat apart saw it stale
	// and unchanged, so an owner that resumes from sleep refreshes it first.
	// The record of this process's own earlier image has no such owner: the
	// next beat takes it.
	let waiting: ReturnType<typeof setInterval> | null = null;
	const stopWaiting = () => {
		if (waiting) clearInterval(waiting);
		waiting = null;
	};
	// runOpen reports whether pi has an open run, from agent_start to
	// agent_settled, also while no bridge serves. A bridge that begins during
	// the run takes the run over.
	let runOpen = false;
	pi.on("agent_start", () => { runOpen = true; });
	pi.on("agent_settled", () => { runOpen = false; });
	const begin = (ctx: ExtensionContext, identity: AmqIdentity) => {
		bridge = start(pi, ctx, options, identity, ownerNotice, displaced, scanShutdown);
		if (!bridge) return;
		// This chat draws from now on, also the questions that are already open. A
		// second session of the process that starts and waits never does.
		const s = promptsOf(identity);
		s.chat = { ctx, draw, manager: ctx.sessionManager };
		for (const p of s.asked) p.chat ??= ctx;
		update();
		// pi is idle before agent_settled reports the end of the run.
		const running = runOpen && !ctx.isIdle();
		if (running) openRun(bridge);
		void reportSeatStatus(running ? "running" : "idle", ctx);
		scanSafely(pi, bridge, scanShutdown);
	};
	// tellHeldOff tells the owner once that another live bridge serves the
	// mailbox. While the start token is still being read, the record can be
	// this process's own, so the next beat decides.
	const tellHeldOff = (ctx: ExtensionContext, held: Holder) => {
		if (held.stale || held.replaced !== false || ownerNotice.shown) return;
		ownerNotice.shown = true;
		notify(ctx, `amq-bridge inactive: another live pi bridge${typeof held.pid === "number" ? ` (pid ${held.pid})` : ""} serves this AMQ mailbox, so amq-remote reaches that pi, not this one.`);
	};
	// serve starts the bridge for identity, or waits while another live
	// bridge holds the mailbox.
	const serve = (ctx: ExtensionContext, identity: AmqIdentity): void => {
		stopWaiting();
		const dir = bridgeDir(identity);
		const held = holderOf(dir);
		if (!held) return begin(ctx, identity);
		tellHeldOff(ctx, held);
		let seen: { key: string; at: number } | null = null;
		waiting = setInterval(() => {
			if (chatEnded(ctx)) return stopWaiting();
			const now = Date.now();
			const h = holderOf(dir);
			if (h && !h.stale && !h.replaced) {
				tellHeldOff(ctx, h);
				seen = null;
				return;
			}
			if (h && !h.replaced) {
				// Less a poll for timer jitter: the two beats are a beat apart.
				if (!seen || seen.key !== h.key) seen = { key: h.key, at: now };
				if (now - seen.at < HEARTBEAT_MS - POLL_MS) return;
			}
			stopWaiting();
			const told = ownerNotice.shown;
			ownerNotice.shown = false;
			begin(ctx, identity);
			if (bridge && told) notify(ctx, "amq-bridge now serves Buzz requests.");
		}, HEARTBEAT_MS);
		waiting.unref();
	};
	// displaced is called by a bridge that found another generation in
	// liveness; this pi then waits as a held-off pi does.
	const displaced = (b: Bridge) => {
		if (bridge !== b) return;
		for (const child of b.captureObservers) child.kill();
		b.captureObservers.clear();
		bridge = null;
		serve(b.ctx, b.identity);
	};
	// session holds the start context of the open session and the identity
	// resolved for it, none included; it is null outside a session.
	let session: { ctx: ExtensionContext; identity: AmqIdentity | undefined } | null = null;
	// who is the identity the wake marker and the Buzz dialog use: the
	// session's once it started, else what the identity source gives
	// without a session.
	const who = (): AmqIdentity | undefined => (session ? session.identity : resolveIdentity(options, undefined));
	// Opt-in activity writes retain event order and belong to the serving
	// bridge generation. A waiting or displaced pi never writes owner activity.
	let seatStatusWrites = Promise.resolve();
	// A report belongs to the bridge that asked for it. When that bridge does not
	// serve any more, a failed report is expected and its chat can be closed, so
	// the failure is dropped. seatStatusWrites never rejects.
	const reportSeatStatus = (status: "running" | "idle", ctx: ExtensionContext): Promise<void> => {
		const owner = bridge;
		if (!options.seatStatus || !owner || modeOf(ctx) !== "tui") return seatStatusWrites;
		const { identity, generation } = owner;
		seatStatusWrites = seatStatusWrites.then(async () => {
			if (bridge !== owner) return;
			try {
				const r = await pi.exec("amq", ["--no-update-check", "presence", "set", "--from-hook", "--serving-generation", generation, "--root", identity.root, "--me", identity.handle, "--status", status], { timeout: 3000 });
				if (r.code !== 0) throw new Error(`amq exited ${r.code}: ${r.stderr.trim()}`);
			} catch (err) {
				if (bridge !== owner || !owns(owner)) return;
				notify(ctx, `AMQ seat status "${status}" was not reported: ${err instanceof Error ? err.message : String(err)}`, "warning");
			}
		});
		return seatStatusWrites;
	};
	const scanShutdown = (b: Bridge): boolean => {
		for (const ref of [...b.shutdowns].sort()) {
			let req: Record<string, unknown>;
			try { req = JSON.parse(fs.readFileSync(path.join(b.dir, "requests", `${ref}.json`), "utf8")); } catch { continue; }
			if (req?.kind !== "shutdown") continue;
			if (hasTerminal(b.dir, ref)) {
				markHandled(b, ref);
				continue;
			}
			const fields = shutdownRefusal(b, ref, req);
			if (fields) {
				if (appendEvent(b.dir, ref, fields)) markHandled(b, ref);
				continue;
			}
			shutdownNow(pi, b, { ref, deadline: Date.parse(req.not_after as string) });
			return true;
		}
		return false;
	};
	// serving reports whether this pi may hold the wake doorbell and show Buzz
	// dialogs for its mailbox: only the owning bridge may, never a pi that
	// another live bridge holds off. Before the session starts, a pi serves
	// unless a fresh live record names another bridge; the record of an earlier
	// image of this process names none.
	const serving = (): boolean => {
		if (bridge) return true;
		if (waiting) return false;
		const id = who();
		const h = id ? holderOf(bridgeDir(id)) : null;
		return !h || h.stale || h.replaced === true;
	};

	// The doorbell must never answer a question on pi's screen. pi counts nested
	// extension prompts itself. project_trust fires before pi may ask "Trust
	// project folder?"; the session starts only after the answer. A question can
	// come from a chat that ended, so it belongs to the mailbox (Prompts).
	let seat: Prompts | undefined;
	const seatOf = (): Prompts | undefined => {
		const id = who();
		if (id || session) seat = id && promptsOf(id);
		return seat;
	};
	// draw makes the marker hold the newest open question, or removes it. Only
	// the serving pi writes a marker or removes one that this process did not
	// write; a pi that stopped serving removes its own marker, by its bytes.
	const draw = (s: Prompts) => {
		const p = openPrompts(s.id).at(-1);
		if (!p) {
			if (s.written || serving()) closeWakeDialog(s.id, s.written);
			s.written = "";
		} else if (serving()) {
			s.written = openWakeDialog(s.id, p, bridge);
			if (!p.shown && ownDialogs === 0) openRemoteDialog(s.id, p, bridge?.sessionId ?? "");
			p.shown = true;
		}
		try {
			if (bridge && owns(bridge)) writeLiveness(bridge, true);
		} catch {
			// The next heartbeat publishes the count.
		}
	};
	// update removes the questions that are over and draws the rest, through the
	// chat that serves the mailbox while it is open.
	const update = (over: (p: Prompt) => boolean = () => false) => {
		const s = seatOf();
		if (!s) return;
		const rest = s.asked.filter((p) => !over(p));
		for (const { q } of s.asked) if (!rest.some((p) => p.q === q && isOpen(p))) closeRemoteDialog(q);
		s.asked = rest;
		(s.chat && !chatEnded(s.chat.ctx) ? s.chat.draw : draw)(s);
	};
	// heard takes the start or the end of a question. pi awaits each extension's
	// handlers, so the two come in any order: the second one removes the first.
	// Two registrations can hear one question; they share its Question.
	const heard = (event: string, { kind, title = "", prompt_id }: { kind: string; title?: string; prompt_id?: unknown }, ctx: ExtensionContext | null, ended = false) => {
		const s = seatOf();
		const same = s?.asked.filter(({ q }) => q.event === event && q.kind === kind && q.title === title) ?? [];
		const other = same.find((p) => p.by === pi && p.ended !== ended);
		if (other) return update((p) => p === other);
		const chat = ctx && ([ctx, s?.chat?.ctx].find((c) => c && !chatEnded(c)) ?? null);
		const q = same.find((p) => p.by !== pi && isOpen(p))?.q ?? { event, kind, title, promptId: validPromptId(prompt_id) || randomUUID(), openedAt: new Date().toISOString().replace(/\.\d{3}Z$/, "Z"), shown: false, remote: null };
		s?.asked.push({ by: pi, chat, ended, q });
		update();
	};
	// The same prompt is shown in Buzz as a dialog with no options: pi
	// exposes no way to answer a prompt from an extension (the prompt events
	// carry only its kind and title), so the owner answers in the terminal and
	// the dialog closes when the prompt ends. While an extension's own
	// openDialog is open, that dialog stands for the prompt in Buzz, so no
	// option-less copy is posted beside it: one open dialog takes the owner's
	// typed reply.
	let ownDialogs = 0;
	pi.on("project_trust", () => {
		heard(WAKE_DIALOG_TRUST, { kind: "select", title: "Trust project folder?" }, null);
		// After a restart in place, only the start token shows that the live
		// record is this process's own; pi loads faster than the token is read.
		if (!serving()) void readProcessStart().then(() => update());
		return { trusted: "undecided" };
	});
	pi.on("ui_prompt_start", (event, ctx) => heard(WAKE_DIALOG_PROMPT, event, ctx));
	pi.on("ui_prompt_end", (event, ctx) => heard(WAKE_DIALOG_PROMPT, event, ctx, true));

	pi.on("agent_start", (_event, ctx) => reportSeatStatus("running", ctx));
	pi.on("agent_settled", (_event, ctx) => reportSeatStatus("idle", ctx));
	pi.on("model_select", (_event, ctx) => {
		if (!bridge || !owns(bridge)) return;
		bridge.ready = Boolean(ctx.model);
		writeLiveness(bridge, true);
		scanSafely(pi, bridge, scanShutdown);
	});

	pi.on("session_start", (_event, ctx) => {
		// Another extension's slow handler can delay this event until its chat has
		// ended; the mailbox then belongs to the next chat.
		if (chatEnded(ctx)) return;
		// pi starts a chat only after the trust answer, also with another
		// registration than the one that heard the question.
		update(({ q }) => q.event === WAKE_DIALOG_TRUST);
		stopWaiting();
		stop(bridge, "restart");
		bridge = null;
		ownerNotice.shown = false;
		session = { ctx, identity: resolveIdentity(options, ctx) };
		if (session.identity) {
			restoreGuard(bridgeDir(session.identity));
			serve(ctx, session.identity);
		}
		update();
		if (!session.identity && !options.identity && !inactiveNoticeShown) {
			// A host that gives no identity for this session keeps the bridge
			// off on purpose; only the plain extension tells the owner how to
			// fix it.
			inactiveNoticeShown = true;
			const root = process.env.AM_ROOT ?? "";
			const cause = root && !path.isAbsolute(root) ? `AM_ROOT (${root}) is not an absolute path` : "AM_ROOT and AM_ME are not set to a valid AMQ identity";
			notify(ctx, `amq-bridge inactive: ${cause}. Run pi under \`amq coop exec\` to make it reachable by amq-remote.`);
		}
		return seatStatusWrites;
	});

	pi.on("session_shutdown", (event, ctx) => {
		// A host that replaces this process image in place names the reason
		// "restart", which pi itself has not
		// (docs/pi-bridge-protocol.md, Restart in place).
		const restarting = (event.reason as string) === "restart";
		// pi reports no end for a question that is open at a quit. The questions of
		// another live chat stay until the process exits, which a restart does not
		// report. Before the next chat, isOpen decides.
		update((p) => restarting || (event.reason === "quit" && (p.by === pi || p.chat === session?.ctx)));
		// A delayed shutdown can arrive after another chat starts for this
		// mailbox. Release the draw closure and context only while they still
		// belong to the chat that is ending. A host may wrap each event's ctx
		// in a new proxy, and a closed ctx throws on reads, so begin captured
		// the stable session-manager identity while the chat was open.
		if (session?.identity) {
			const s = promptsOf(session.identity);
			let manager: ExtensionContext["sessionManager"] | undefined;
			try { manager = ctx.sessionManager; } catch { /* A closed event context cannot identify its chat. */ }
			if (manager && s.chat?.manager === manager) s.chat = null;
		}
		// The record of this process's earlier image has no other owner: a pi
		// that ends before the takeover beat takes the mailbox now, so the stop
		// below marks it offline. Before a restart the record is right as it is.
		if (!restarting && waiting && session?.identity && holderOf(bridgeDir(session.identity))?.replaced) {
			bridge = start(pi, ctx, options, session.identity, ownerNotice, displaced, scanShutdown);
		}
		stopWaiting();
		if (bridge) {
			for (const child of bridge.captureObservers) child.kill();
			bridge.captureObservers.clear();
		}
		stop(bridge, event.reason, restarting);
		// A claimed doorbell never crosses a session boundary: a claim whose
		// acceptance never arrived waits for the wake's deadline, and a new
		// generation cannot service its predecessor's request.
		if (bridge) {
			bridge.doorbell.queued = null;
			bridge.doorbell.claimed.clear();
			// The same for a running attestation: this process may open a
			// new session (a fresh generation), and the old turn is over.
			if (bridge.doorbell.turn) {
				writeDoorbellTurn(bridge, bridge.doorbell.turn, "ended");
				bridge.doorbell.turn = "";
			}
		}
		// pi awaits the returned promise, so queued activity records reach
		// the file before pi exits. The wait is bounded: a stalled filesystem
		// cannot hold pi's exit or session switch for more than
		// SHUTDOWN_FLUSH_MS. Then the writer closes and drops the records
		// still queued.
		const w = bridge?.activity;
		bridge = null;
		session = null;
		if (!w) return;
		let timer: ReturnType<typeof setTimeout> | undefined;
		return Promise.race([
			w.flushed,
			new Promise<void>((resolve) => {
				timer = setTimeout(() => {
					w.closed = true;
					resolve();
				}, SHUTDOWN_FLUSH_MS);
				timer.unref();
			}),
		]).finally(() => clearTimeout(timer));
	});

	// active is the in-flight request whose outcome is still open and that
	// the bridge correlates itself. A host's delivery reports its own
	// request, so the handlers below never decide it.
	const active = (): Inflight | null => {
		const f = bridge?.inflight;
		return f && !f.terminal && !bridge?.deliver ? f : null;
	};

	// settleRun writes the outcome of the request's own finished run.
	const settleRun = (b: Bridge, f: Inflight, aborted: boolean): void => {
		const outcome = f.outcome || f.last;
		if (aborted || outcome === "aborted") {
			settle(b, { event: "cancelled" });
		} else if (outcome === "error") {
			settle(b, { event: "failed", error: f.lastError || "pi run ended with an error" });
		} else {
			settle(b, { event: "completed", text: f.lastText });
		}
	};

	// closeBeforeWakeLine runs when the doorbell or the urgent line starts.
	// That line is other work: when the request's own run is already over, its
	// outcome is written now, as agent_settled would, so the answer or an abort
	// of the mail turn never becomes the request's. In the middle of the
	// request's run it changes nothing. pi starts the doorbell, a follow-up,
	// only where the run would stop, and before agent_before_settle. It can
	// start the urgent line in an automatic retry too, so an error alone does
	// not end the request there.
	const closeBeforeWakeLine = (b: Bridge, line: "doorbell" | "urgent"): void => {
		const f = active();
		if (!f?.started) return;
		const over = line === "doorbell" ? f.last !== "" : f.last === "answered" || f.outcome !== "";
		if (over) settleRun(b, f, false);
	};

	// The request's own user message is the first user message whose text
	// is the request's text; its activity record carries the request's ref,
	// whichever delivery sent it. Without a host's delivery, output and
	// outcome belong to the request only after that message starts. The
	// buffers reset at that boundary, so a local turn that ran before it
	// never becomes the remote result. The start of any later user message
	// ends that ownership: the request completes only when its last
	// assistant message is a final answer, otherwise it is uncertain (a
	// tool-use preamble is never an answer).
	// The doorbell acceptance comes before the user-role handler: the
	// custom entry's role is not a user's, and a matching start proves the
	// bridge's claim reached pi. Require the pending claim, the exact
	// attempt and generation, the fixed content; anything else never reads
	// as acceptance (docs/pi-bridge-protocol.md, doorbell). Every start of a
	// wake line is other work for a request, also one the bridge no longer
	// waits for: pi can hold a line across an abort and start it in a later run.
	pi.on("message_start", (event) => {
		const b = bridge;
		// Real pi builds a custom message with customType, content, display
		// and details at the top level of the message, with the custom role
		// (pi core agent-session.ts, sendCustomMessage); only that shape is a
		// wake line, and a user message never is, whatever its text.
		const line = (event.message ?? {}) as {
			role?: unknown;
			customType?: unknown;
			content?: unknown;
			details?: { attempt?: unknown; cohort?: unknown; generation?: unknown };
		};
		if (b && line.role === "custom" && line.customType === "amq-doorbell") {
			const attempt = line.details?.attempt;
			if (typeof attempt === "string" && b.doorbell.claimed.has(attempt) && line.details?.generation === b.generation && line.content === DOORBELL_LINE) {
				b.doorbell.claimed.delete(attempt);
				const wasQueued = b.doorbell.queued?.attempt === attempt && b.doorbell.queued.enqueued;
				if (b.doorbell.queued?.attempt === attempt) b.doorbell.queued = null;
				b.doorbell.done.add(attempt);
				// A followUp doorbell queued during an earlier doorbell turn
				// starts inside the same agent loop before agent_end/agent_settled:
				// close the earlier doorbell turn before opening this one.
				if (b.doorbell.turn && b.doorbell.turn !== attempt) {
					writeDoorbellTurn(b, b.doorbell.turn, "ended");
				}
				b.doorbell.turn = attempt;
				b.doorbell.agentEnded = false;
				writeDoorbellTurn(b, attempt, "running");
				publishDoorbellResult(b.dir, attempt, { accepted: true });
				if (wasQueued && owns(b)) writeLiveness(b, true);
			}
			closeBeforeWakeLine(b, "doorbell");
			return;
		}
		// Urgent-steer completion (revision 10): only the start of a line this
		// generation handed to pi is an observation, also after its run settled.
		if (b && line.role === "custom" && line.customType === URGENT_STEER_TYPE) {
			const cohort = line.details?.cohort;
			const ids = typeof cohort === "string" && line.details?.generation === b.generation ? b.urgentSteer.sent.get(cohort) : undefined;
			if (typeof cohort === "string" && ids) {
				writeUrgentSteerObservation(path.join(b.dir, "urgent-steer"), b.generation, cohort);
				for (const id of ids) b.urgentSteer.done.add(id);
				if (b.urgentSteer.waiting === cohort) b.urgentSteer.waiting = "";
			}
			closeBeforeWakeLine(b, "urgent");
			return;
		}
		// A host's deliver.busy can let the bridge claim a doorbell after pi
		// started a run and before agent_start reported it. A model message
		// that starts before the doorbell proves that pi queued it behind
		// that run.
		const queued = b?.doorbell.queued;
		if (b && queued && !queued.enqueued && line.role === "assistant" && ownsWakeLines(b)) {
			queued.enqueued = true;
			if (owns(b)) writeLiveness(b, true);
		}
		const f = b?.inflight;
		if (!b || !f || f.terminal) return;
		const msg = event.message as { role?: string; content?: unknown };
		if (msg.role !== "user") return;
		const own = !f.tagged && textOf(msg.content) === handoffText(f);
		if (own) {
			f.tagged = true;
			b.requestUser = { ref: f.ref, text: f.text };
			// A granted request's text ends with its arm line, so this
			// match is the start of the message that carries the arm.
			const a = f.arm ? arms.get(f.arm) : undefined;
			if (a) {
				a.tagged = true;
				a.owner = pi;
			}
		}
		if (b.deliver) return;
		if (f.started) {
			if (f.finalText && !f.lastError) {
				settle(b, { event: "completed", text: f.finalText });
			} else {
				settle(b, { event: "uncertain", error: "another user message started before the request produced its answer; the outcome is unknown" });
			}
			return;
		}
		if (own) {
			f.started = true;
			f.lastText = "";
			f.lastError = "";
			f.finalText = "";
			f.last = "";
			f.outcome = "";
			appendEvent(b.dir, f.ref, { event: "started" });
		}
	});

	pi.on("message_end", (event) => {
		const f = active();
		if (f?.started) noteAssistant(f, event.message);
	});

	activityHooks(pi, () => bridge);

	// The urgent line goes to pi only here. pi cannot take a line back, and it
	// awaits this handler, after the step's tools and before it takes the next
	// steering messages: the line still arrives at this tool step, and mail
	// that a tool of the step drained gets none. A step that failed or was
	// aborted, also in a tool, sends none: pi would keep the line for a later
	// run.
	pi.on("turn_end", (event, ctx) => {
		const b = bridge;
		const stop = (event.message as { stopReason?: string } | undefined)?.stopReason;
		if (!b || stop === "error" || stop === "aborted" || ctx.signal?.aborted) return;
		try {
			if (owns(b)) scanUrgentSteer(pi, b);
		} catch {
			// Retried at the end of the next step.
		}
	});

	pi.on("agent_end", (event) => {
		// Keep the attempt for agent_settled to close. If settlement never
		// arrives, its last running record ages out.
		if (bridge?.doorbell.turn) bridge.doorbell.agentEnded = true;
		const f = active();
		if (!f?.started) return;
		const last = [...event.messages].reverse().find((m) => (m as { role?: string }).role === "assistant");
		if (last) noteAssistant(f, last);
	});

	pi.on("agent_before_settle", (event) => {
		const f = active();
		if (f?.started) f.outcome = event.outcome;
	});

	pi.on("agent_settled", (event) => {
		const b = bridge;
		// The doorbell's own work ends here: a settle while its turn is
		// active is its run completing or being interrupted (pi runs one
		// run at a time, and the doorbell is only claimed when pi is idle).
		// A later user turn therefore runs with no attestation of its own.
		if (b?.doorbell.turn) {
			writeDoorbellTurn(b, b.doorbell.turn, "ended");
			b.doorbell.turn = "";
		}
		if (b?.doorbell.queued && event.aborted && !b.ctx.hasPendingMessages()) {
			const dropped = b.doorbell.queued.attempt;
			const wasQueued = b.doorbell.queued.enqueued;
			b.doorbell.queued = null;
			b.doorbell.claimed.delete(dropped);
			b.doorbell.done.add(dropped);
			publishDoorbellResult(b.dir, dropped, { accepted: false, reason: "pi aborted before starting the queued doorbell" });
			if (wasQueued && owns(b)) writeLiveness(b, true);
		}
		// The run that could bring the urgent line is over. pi dropped the line,
		// or starts it at the beginning of the next run, before the end of a
		// step can send another one. Behind a person's queued message pi can
		// start it later, so the bridge still waits for it.
		if (b && !b.ctx.hasPendingMessages()) b.urgentSteer.waiting = "";
		const f = active();
		// A settle before the request started belongs to other work. It is
		// never the request's outcome; the start watchdog in scan closes a
		// request that never starts.
		if (!b || !f || !f.started) return;
		settleRun(b, f, event.aborted === true);
		if (!b.inflight) scanSafely(pi, b, scanShutdown);
	});

	// openDialog is a dialog seam for a prompt the extension owns, with the
	// rules of the Claude permission hook: it writes the request, then waits
	// for the first of the owner's answer (which the Buzz agent verified and
	// wrote), the signal, or a resolution written elsewhere. The first create
	// of resolved/<id>.json decides; an answer is returned only after this
	// seam won that create.
	type GateDialogOwner = {
		session: { identity: AmqIdentity | undefined } | null;
		bridge: Bridge | null;
		identity: AmqIdentity | undefined;
	};
	const openDialogWithOptions = (d: AmqDialog, gateOwner?: GateDialogOwner): Promise<AmqDialogAnswer | undefined> => {
		let open: { dir: string; id: string; options: DialogOption[]; openedAt: string } | null = null;
		const promptId = validPromptId(d.promptId);
		const owner = gateOwner ? gateOwner.bridge : bridge;
		try {
			if (d.signal?.aborted || d.options.length === 0) return Promise.resolve(undefined);
			const currentIdentity = who();
			if (gateOwner && (
				session !== gateOwner.session ||
				bridge !== gateOwner.bridge ||
				currentIdentity?.root !== gateOwner.identity?.root ||
				currentIdentity?.handle !== gateOwner.identity?.handle
			)) return Promise.resolve(undefined);
			if (!serving()) return Promise.resolve(undefined);
			if (gateOwner && owner && !owns(owner)) return Promise.resolve(undefined);
			open = openOwnDialog(currentIdentity, d, owner?.sessionId ?? "", promptId, gateOwner ? "permission" : "");
		} catch (err) {
			report(`amq-bridge: the Buzz dialog was not opened: ${String(err)}`);
		}
		if (!open) return Promise.resolve(undefined);
		const { dir, id, options: opts, openedAt } = open;
		ownDialogs++;
		let settled = false;
		if (gateOwner && promptId) {
			// The record names this process's start token, so it waits for the
			// token read, which its timeout bounds. A dialog that closed, or a
			// bridge that stopped serving, in the meantime writes no record.
			if (processStartDone) openAdvisoryGateDialog(owner, promptId, id, openedAt);
			else void readProcessStart().then(() => {
				if (!settled && bridge === owner) openAdvisoryGateDialog(owner, promptId, id, openedAt);
			});
		}
		// An option-less copy that this registration opened before this dialog.
		for (const p of seatOf()?.asked ?? []) if (p.by === pi) closeRemoteDialog(p.q);
		return new Promise((resolve) => {
			let timer: ReturnType<typeof setTimeout> | null = null;
			let wait = POLL_MS;
			const finish = (answer: AmqDialogAnswer | undefined) => {
				if (settled) return;
				settled = true;
				if (timer) clearTimeout(timer);
				d.signal?.removeEventListener("abort", onAbort);
				ownDialogs--;
				if (gateOwner && promptId) closeAdvisoryGateDialog(owner, promptId);
				resolve(answer);
			};
			// claim writes the resolution; a lost claim follows the winner.
			const claim = (rec: Record<string, string>, won: AmqDialogAnswer | undefined) => {
				try {
					finish(claimResolved(dir, id, { id, ...rec, at: new Date().toISOString() }) ? won : winnerOf(dir, id, opts));
				} catch (err) {
					report(`amq-bridge: the Buzz dialog was not closed: ${String(err)}`);
					finish(undefined);
				}
			};
			const onAbort = () => claim({ outcome: "terminal", by: "terminal" }, undefined);
			const poll = () => {
				timer = null;
				if (settled) return;
				const res = readDialogFile(dir, "resolved", id);
				if (res) return finish(winnerOf(dir, id, opts));
				const ans = readDialogFile(dir, "answers", id) as { option?: unknown } | null;
				if (ans) {
					const n = ans.option;
					const opt = typeof n === "number" ? opts.find((o) => o.n === n) : undefined;
					if (opt) return claim({ outcome: opt.deny ? "denied" : "allowed", label: opt.label, by: "buzz" }, { by: "buzz", index: opt.n - 1 });
					// The answer fits no option: reject it, so the owner can
					// answer again, and keep waiting.
					try {
						fs.unlinkSync(path.join(dir, "answers", `${id}.json`));
					} catch {
						// Already gone.
					}
				}
				wait = Math.min(2 * wait, MAX_DIALOG_POLL_MS);
				timer = setTimeout(poll, wait);
				timer.unref();
			};
			d.signal?.addEventListener("abort", onAbort, { once: true });
			timer = setTimeout(poll, wait);
			timer.unref();
		});
	};
	const openDialog = (d: AmqDialog): Promise<AmqDialogAnswer | undefined> => openDialogWithOptions(d);
	const openGateDialog = (d: AmqDialog, gateOwner: GateDialogOwner): Promise<AmqDialogAnswer | undefined> => openDialogWithOptions(d, gateOwner);
	const report = (message: string) => (bridge ? notify(bridge.ctx, message) : console.error(message));
	return { openDialog };
}

// settle records the in-flight request's terminal outcome and appends it.
// Only a durable append ends the request; otherwise scan retries it.
function settle(b: Bridge, fields: EventFields): void {
	const f = b.inflight;
	if (!f) return;
	f.terminal = fields;
	if (appendEvent(b.dir, f.ref, fields)) b.inflight = null;
}

// resolveIdentity is the identity from the configured source, or undefined
// when it gives none that is valid: an absolute root and a valid handle. The
// default source is the AMQ participation contract, AM_ROOT and AM_ME, set
// by `amq coop exec`.
function resolveIdentity(options: AmqBridgeOptions, ctx: ExtensionContext | undefined): AmqIdentity | undefined {
	let id: AmqIdentity | undefined;
	try {
		id = options.identity ? options.identity(ctx) : { root: process.env.AM_ROOT ?? "", handle: process.env.AM_ME ?? "" };
	} catch {
		return undefined;
	}
	return id && typeof id.root === "string" && path.isAbsolute(id.root) && typeof id.handle === "string" && HANDLE.test(id.handle) ? { root: id.root, handle: id.handle } : undefined;
}

function bridgeDir(identity: AmqIdentity): string {
	return path.join(identity.root, "agents", identity.handle, "extensions", "pi-bridge");
}

function endpointStateDir(identity: AmqIdentity): string {
	return path.join(identity.root, "extensions", "remote");
}

// start starts the bridge and takes the mailbox by writing liveness, or
// returns null when the bridge cannot run. displaced is called when another
// generation's liveness later replaces this bridge's.
function start(pi: ExtensionAPI, ctx: ExtensionContext, options: AmqBridgeOptions, identity: AmqIdentity, ownerNotice: { shown: boolean }, displaced: (b: Bridge) => void, scanShutdown: (b: Bridge) => boolean): Bridge | null {
	const dir = bridgeDir(identity);
	try {
		for (const sub of ["requests", "receipts", "events", "doorbell", "urgent-steer"]) {
			fs.mkdirSync(path.join(dir, sub), { recursive: true, mode: 0o700 });
		}
	} catch (err) {
		notify(ctx, `amq-bridge inactive: cannot create ${dir}: ${String(err)}`);
		return null;
	}
	try {
		fs.mkdirSync(path.join(dir, "activity"), { recursive: true, mode: 0o700 });
	} catch {
		// Activity is optional: without its directory no activity is
		// recorded, and requests run as before.
	}
	const generation = randomUUID();
	const b: Bridge = {
		dir,
		identity,
		deliver: options.deliver ?? null,
		busyDoorbell: options.busyDoorbell === true,
		upgrade: options.upgrade ?? "",
		ctx,
		generation,
		captureObservers: new Set(),
		surface: ctx.mode,
		// Restore emits no model_select; an already selected model is the
		// session-start readiness proof.
		ready: Boolean(ctx.model),
		timers: [],
		retired: false,
		handled: new Set(),
		shutdowns: new Set(),
		pending: new Map(),
		listed: { requests: { mtime: -1, at: 0 }, cancels: { mtime: -1, at: 0 }, doorbell: { mtime: -1, at: 0 } },
		record: null,
		cancelsOpen: new Set(),
		cancelsDone: new Set(),
		refusals: new Map(),
		inflight: null,
		orphans: null,
		ownerNotice,
		displaced,
		endpointStateDir: endpointStateDir(identity),
		orphanRetry: new Set(),
		revisionNoticeShown: false,
		gateDialogs: new Set(),
		urgentSteer: { waiting: "", sent: new Map(), done: new Set(), finished: new Set() },

		doorbell: { claimed: new Map(), queued: null, done: new Set(), turn: "", agentEnded: false },
		sessionId: sessionIdOf(ctx),
		turn: "",
		turns: 0,
		seq: 0,
		run: "",
		runs: 0,
		runOutcome: "",
		runStartAt: -1,
		activity: { steps: [], running: false, flushed: Promise.resolve(), closed: false },
		requestUser: null,
	};
	writeLiveness(b, true);
	closeOrphanedReceipts(b);
	const beat = setInterval(() => {
		if (!owns(b)) return;
		writeLiveness(b, true);
		if (b.doorbell.turn && !b.doorbell.agentEnded) writeDoorbellTurn(b, b.doorbell.turn, "running", false);
	}, HEARTBEAT_MS);
	const poll = setInterval(() => {
		scanSafely(pi, b, scanShutdown);
	}, POLL_MS);
	beat.unref();
	poll.unref();
	b.timers.push(beat, poll);
	return b;
}

// shutdownRefusal decides a revision-11 request without writing ordinary
// admission state. Extension prompt events are the only dialog evidence;
// built-in pi selectors hold no session work and are not prompt events.
function shutdownRefusal(b: Bridge, ref: string, req: Record<string, unknown>): EventFields | null {
	const refuse = (reason: string, error: string): EventFields => ({ event: "refused", reason, error });
	if (req.protocol !== PROTOCOL || req.ref !== ref || req.kind !== "shutdown") return refuse("invalid", "invalid shutdown request");
	if (typeof req.bridge_revision !== "number" || req.bridge_revision < SHUTDOWN_REVISION || req.bridge_revision > BRIDGE_REVISION) return refuse("revision", `shutdown needs bridge_revision ${SHUTDOWN_REVISION} or later`);
	if (req.session_generation !== b.generation) return refuse("generation", "session_generation does not match the live bridge generation");
	const deadline = typeof req.not_after === "string" ? Date.parse(req.not_after) : NaN;
	if (!Number.isFinite(deadline)) return refuse("invalid", "not_after is not an RFC 3339 time");
	if (Date.now() > deadline) return refuse("expired", "not_after passed before shutdown");
	if (modeOf(b.ctx) !== "tui" || !b.ctx.hasUI || b.deliver) return refuse("unsupported", "conditional shutdown needs the pi TUI and native shutdown");
	const busy = busyReason(b).reason;
	if (busy) return refuse("busy", busy);
	let editor = "";
	try { editor = b.ctx.ui.getEditorText(); } catch { return refuse("dirty_editor", "the editor draft could not be read"); }
	if (editor.trim() !== "") return refuse("dirty_editor", "the editor contains a draft");
	if (openPrompts(b.identity).length > 0) return refuse("dialog_open", "a question is open on the screen");
	return null;
}

function appendShutdown(b: Bridge, pending: { ref: string; deadline: number }): boolean {
	return appendEvent(b.dir, pending.ref, { event: "completed", kind: "shutdown", session_generation: b.generation });
}

function shutdownNow(pi: ExtensionAPI, b: Bridge, pending: { ref: string; deadline: number }): void {
	let req: Record<string, unknown>;
	try { req = JSON.parse(fs.readFileSync(path.join(b.dir, "requests", `${pending.ref}.json`), "utf8")); } catch { return; }
	// The terminal append is the one-way point. No side effect or refusal
	// follows a failed append; the next poll retries the whole decision.
	if (shutdownRefusal(b, pending.ref, req) || !appendShutdown(b, pending)) return;
	markHandled(b, pending.ref);
	retire(b);
	writeLiveness(b, false);
	try { b.ctx.shutdown(); } catch { /* terminal evidence remains the stop proof */ }
}

function retire(b: Bridge): void {
	b.retired = true;
	for (const child of b.captureObservers) child.kill();
	b.captureObservers.clear();
	for (const t of b.timers.splice(0)) clearInterval(t);
	for (const promptId of [...b.gateDialogs]) closeAdvisoryGateDialog(b, promptId);
}

// Holder is the bridge that a live liveness record names: its pid, whether the
// record is older than OWNER_STALE_MS, and a key that changes on every write.
// replaced is true when that bridge ran in an earlier image of this very
// process, so an in-place exec ended it; undefined while the start token that
// decides it is still being read.
type Holder = { pid: unknown; stale: boolean; key: string; replaced: boolean | undefined };

// holderOf reads the liveness record of the bridge that holds the mailbox. It
// is null when the record is absent or not live; such a mailbox is free.
function holderOf(dir: string): Holder | null {
	const file = path.join(dir, "bridge.liveness");
	let mtime: number;
	let text: string;
	try {
		mtime = fs.statSync(file).mtimeMs;
		text = fs.readFileSync(file, "utf8");
	} catch (err) {
		// Only a missing record frees the mailbox; a record that cannot be
		// read now may be a live holder's.
		return (err as NodeJS.ErrnoException).code === "ENOENT" ? null : { pid: undefined, stale: false, key: "", replaced: false };
	}
	// A clock step can put the mtime ahead of now; one more than
	// OWNER_STALE_MS ahead is stale too.
	const age = Date.now() - mtime;
	const stale = age >= OWNER_STALE_MS || -age > OWNER_STALE_MS;
	let rec: { protocol?: unknown; live?: unknown; pid?: unknown; process_start?: unknown; at?: unknown };
	try {
		rec = JSON.parse(text);
	} catch {
		return { pid: undefined, stale, key: `${mtime}:${text}`, replaced: false };
	}
	if (rec?.protocol !== PROTOCOL || rec.live !== true) return null;
	return { pid: rec.pid, stale, key: `${mtime}:${text}`, replaced: fromEarlierImage(rec) };
}

// fromEarlierImage reports whether an earlier image of this process wrote the
// liveness record. An in-place exec keeps the pid and the start token and
// starts a new image, so the record is older than this image. A second bridge
// in this image writes a younger record, and another process that has the same
// pid, as in another container, has another start token.
function fromEarlierImage(rec: { pid?: unknown; process_start?: unknown; at?: unknown }): boolean | undefined {
	if (rec.pid !== process.pid || typeof rec.at !== "string" || !(Date.parse(rec.at) < performance.timeOrigin)) return false;
	if (!processStartDone) return undefined;
	return processStart !== undefined && rec.process_start === processStart;
}

// livenessOf is what the liveness record names, or null when it cannot be
// read. It reads the file only when its stamp is not that of b.record. The
// stamp is taken before the read, so a record that lands between is read next.
function livenessOf(b: Bridge): Bridge["record"] {
	const file = path.join(b.dir, "bridge.liveness");
	try {
		const stamp = stampOf(file);
		if (b.record?.stamp === stamp) return b.record;
		const rec = JSON.parse(fs.readFileSync(file, "utf8"));
		return (b.record = { stamp, generation: rec?.session_generation, pid: rec?.pid });
	} catch {
		return null;
	}
}

function stampOf(file: string): string {
	const { ino, mtimeNs, size } = fs.statSync(file, { bigint: true });
	return `${ino}:${mtimeNs}:${size}`;
}

// owns reports whether the liveness record still names this bridge's
// generation. When two bridges start at once the last liveness write wins;
// a bridge that reads another generation retires at once, tells its pi
// once, and hands its pi back to waiting, so it never writes over the
// owner's liveness or answers its requests. A record that cannot be read
// leaves this bridge the owner. A retired bridge owns nothing, and a bridge
// whose chat ended stops here: pi can report session_start after the
// session_shutdown of the same chat.
function owns(b: Bridge): boolean {
	if (b.retired) return false;
	if (chatEnded(b.ctx)) {
		stop(b, "the chat ended");
		return false;
	}
	const rec = livenessOf(b);
	if (!rec || rec.generation === b.generation) return true;
	retire(b);
	if (!b.ownerNotice.shown) {
		b.ownerNotice.shown = true;
		notify(b.ctx, `amq-bridge: this pi no longer serves Buzz requests: another pi bridge (pid ${String(rec.pid)}) took over its AMQ mailbox.`);
	}
	b.displaced(b);
	return false;
}

// stop ends the bridge. restarting leaves its liveness record live, so the wake
// waits for the next image of this process and types nothing.
function stop(b: Bridge | null, reason: string, restarting = false): void {
	if (!b) return;
	retire(b);
	const f = b.inflight;
	if (f) {
		// A decided outcome is written as decided. Otherwise a started run
		// ends with the session; a request that never started has no
		// native outcome. A failed append leaves the receipt for the next
		// runtime's orphan recovery.
		const fields: EventFields =
			f.terminal ??
			(f.started
				? { event: "failed", error: `pi session_shutdown (${reason}) before the request settled` }
				: { event: "uncertain", error: `pi session_shutdown (${reason}) before the request started; the outcome is unknown` });
		appendEvent(b.dir, f.ref, fields);
		b.inflight = null;
	}
	if (restarting) return;
	// Only the owner marks the mailbox offline.
	const rec = livenessOf(b);
	if (!rec || rec.generation === b.generation) writeLiveness(b, false);
}

// scanSafely is scan whose failure waits for the next poll: a transient
// filesystem error is retried then.
function scanSafely(pi: ExtensionAPI, b: Bridge, scanShutdown: (b: Bridge) => boolean): void {
	try {
		if (owns(b)) {
			discover(b);
			if (scanShutdown(b)) return;
			scan(pi, b);
			scanDoorbell(pi, b);
		}
	} catch {
		// Retried on the next poll.
	}
}

// scanDoorbell serves the wake doorbell exchange (docs/pi-bridge-protocol.md,
// doorbell): one request file per attempt under doorbell/, one exclusive
// decision file the wake and this bridge race to create. Only the winner
// acts: the wake's withdrawn removes the doorbell from this poll; a claim
// shows the fixed line as a visible custom message that starts one turn;
// a busy refusal is final for the attempt and the wake asks again. The
// claim is flushed before pi is called, the deadline and generation are
// rechecked immediately before it, and a claim never crosses a session
// boundary: shutdown drops the pending claims and a claimed attempt without
// acceptance waits for the wake's deadline, like any claim the bridge lost.
function scanDoorbell(pi: ExtensionAPI, b: Bridge): void {
	if (!b.ready) return;
	const dir = path.join(b.dir, "doorbell");
	// If a queued followUp doorbell was dropped (e.g. run aborted or settled
	// idle with nothing pending past START_GRACE_MS), clear the slot and
	// publish a failed result so the generation is not wedged.
	if (b.doorbell.queued && ownsWakeLines(b) && Date.now() - b.doorbell.queued.queuedAt > START_GRACE_MS && b.ctx.isIdle() && !b.ctx.hasPendingMessages()) {
		const dropped = b.doorbell.queued.attempt;
		const wasQueued = b.doorbell.queued.enqueued;
		b.doorbell.queued = null;
		b.doorbell.claimed.delete(dropped);
		b.doorbell.done.add(dropped);
		publishDoorbellResult(b.dir, dropped, { accepted: false, reason: "pi is idle and never started the queued doorbell" });
		if (wasQueued && owns(b)) writeLiveness(b, true);
	}
	const names = changedNames(b, "doorbell");
	if (!names) return;
	if (b.doorbell.done.size > DOORBELL_DONE_MAX) b.doorbell.done.clear();
	// The pattern has no dot, so it leaves out the other files of an attempt.
	const attempts = names.sort().flatMap((name) => (name.endsWith(".json") && DOORBELL_ATTEMPT.test(name.slice(0, -5)) ? [name.slice(0, -5)] : []));
	const decided = (attempt: string) => b.doorbell.claimed.has(attempt) || b.doorbell.done.has(attempt);
	// An attempt that this pass does not decide makes the next poll list again.
	const { mtime } = b.listed.doorbell;
	b.listed.doorbell.mtime = -1;
	for (const attempt of attempts) {
		if (decided(attempt)) continue;
		let rec: { protocol?: unknown; op?: unknown; attempt?: unknown; generation?: unknown; pid?: unknown; deadline?: unknown; bridge_revision?: unknown };
		try {
			rec = JSON.parse(fs.readFileSync(path.join(dir, `${attempt}.json`), "utf8"));
		} catch {
			continue; // a partial or foreign file is never evidence
		}
		if (rec?.protocol !== PROTOCOL || rec.op !== "doorbell" || rec.attempt !== attempt) continue;
		// The request names the pi process it is for; a request whose target
		// pid is not this process is never served.
		if (rec.pid !== GUARD_PID) {
			b.doorbell.done.add(attempt);
			continue;
		}
		const deadline = typeof rec.deadline === "string" ? Date.parse(rec.deadline) : NaN;
		if (!Number.isFinite(deadline) || Date.now() > deadline || rec.generation !== b.generation) {
			b.doorbell.done.add(attempt); // expired or not addressed to this generation; the wake owns the file
			continue;
		}
		const decision = readDoorbellDecision(dir, attempt);
		if (decision) {
			if (decision.decision === "claimed" && decision.generation === b.generation && !exists(path.join(dir, `${attempt}.result.json`))) {
				const now = Date.now();
				b.doorbell.claimed.set(attempt, now); // claimed by an earlier poll of this runtime
				if (!b.doorbell.queued) b.doorbell.queued = { attempt, queuedAt: now, enqueued: false };
			} else {
				b.doorbell.done.add(attempt); // withdrawn, refused, completed, or another generation's
			}
			continue;
		}
		// Revision 9 wakes ask to claim and queue a doorbell via pi's followUp
		// delivery even while pi is busy (at most one queued doorbell per
		// generation). Older wakes omit bridge_revision >= 9 and keep the
		// pre-revision-9 busy refusal so they never receive an unexpected busy
		// claim.
		const allowBusy = typeof rec.bridge_revision === "number" && rec.bridge_revision >= DOORBELL_BUSY_REVISION && ownsWakeLines(b);
		// Without an active run the doorbell starts a turn. deliver.busy decides
		// whether it may; the plain extension starts none while pi compacts.
		const startsTurn = !runActive(b);
		if (allowBusy && b.doorbell.queued) {
			writeDoorbellDecision(b, attempt, { decision: "refused", reason: "doorbell already queued" });
			b.doorbell.done.add(attempt);
			continue;
		}
		if (!allowBusy || (startsTurn && (b.deliver !== null || !b.ctx.isIdle()))) {
			const busy = busyReason(b);
			if (busy.reason) {
				writeDoorbellDecision(b, attempt, { decision: "refused", reason: "pi is busy with other work", detail: busy.detail || (busy.reason === "pi is busy with other work" ? undefined : sanitizeBusyDetail(busy.reason)) });
				b.doorbell.done.add(attempt);
				continue;
			}
		}
		if (!writeDoorbellDecision(b, attempt, { decision: "claimed" })) continue; // the wake withdrew first
		const now = Date.now();
		b.doorbell.claimed.set(attempt, now);
		b.doorbell.queued = { attempt, queuedAt: now, enqueued: false };
		try {
			pi.sendMessage(
				{ customType: "amq-doorbell", content: DOORBELL_LINE, display: true, details: { attempt, generation: b.generation } },
				{ triggerTurn: true, deliverAs: "followUp" },
			);
		} catch (err) {
			// A synchronous throw is proven non-delivery, but a decision is
			// never deleted or rewritten: the claim stays, no message_start can
			// match it, and the bridge publishes a result that says so. The
			// wake keeps its presented view; the reminder cadence covers a
			// doorbell that did not start a turn.
			if (b.doorbell.queued?.attempt === attempt) b.doorbell.queued = null;
			b.doorbell.claimed.delete(attempt);
			b.doorbell.done.add(attempt);
			publishDoorbellResult(b.dir, attempt, { accepted: false, reason: `sendMessage: ${String(err)}` });
			continue;
		}
		if (!startsTurn && b.doorbell.queued?.attempt === attempt) {
			b.doorbell.queued = { attempt, queuedAt: Date.now(), enqueued: true };
			if (owns(b)) writeLiveness(b, true);
		}
	}
	if (attempts.every(decided)) b.listed.doorbell.mtime = mtime;
}

// readDoorbellDecision returns the decision file's body, or null when it is
// absent or unreadable; an unreadable file is never a win for either side.
function readDoorbellDecision(dir: string, attempt: string): { decision?: unknown; generation?: unknown } | null {
	try {
		return JSON.parse(fs.readFileSync(path.join(dir, `${attempt}.decision.json`), "utf8"));
	} catch {
		return null;
	}
}

// writeDoorbellDecision races the wake for the attempt's single decision
// file with create-new link semantics and reports whether this call won.
function writeDoorbellDecision(b: Bridge, attempt: string, fields: { decision: string; reason?: string; detail?: string }): boolean {
	const dir = path.join(b.dir, "doorbell");
	const body = JSON.stringify({
		protocol: PROTOCOL,
		attempt,
		generation: b.generation,
		pid: process.pid,
		at: new Date().toISOString(),
		...fields,
	});
	try {
		linkNew(dir, path.join(dir, `${attempt}.decision.json`), body);
		syncDir(dir);
		return true;
	} catch (err) {
		// EEXIST is the wake's win or an earlier decision; anything else is
		// a failed write, recorded best-effort as a failed decision.
		if ((err as NodeJS.ErrnoException).code !== "EEXIST") {
			try {
				linkNew(dir, path.join(dir, `${attempt}.decision.json`), JSON.stringify({ protocol: PROTOCOL, attempt, generation: b.generation, pid: process.pid, at: new Date().toISOString(), decision: "failed", reason: String(err) }));
			} catch {
				// Unwritable; the wake's deadline governs.
			}
		}
		return false;
	}
}

// publishDoorbellResult records the evidence for one attempt: accepted is
// the matching message_start of the addressed generation (the flat custom
// message real pi emits); accepted false with a reason records a send that
// threw after the claim. The wake reads it for its attempt ledger; control
// flow never waits for it.
function publishDoorbellResult(dir: string, attempt: string, fields: { accepted: boolean; reason?: string }): void {
	const out = path.join(dir, "doorbell");
	const body = JSON.stringify({
		protocol: PROTOCOL,
		accepted: fields.accepted,
		attempt,
		reason: fields.reason,
		at: new Date().toISOString(),
	});
	try {
		linkNew(out, path.join(out, `${attempt}.result.json`), body);
		syncDir(out);
	} catch {
		// Best effort: the wake's deadline governs when evidence is unreadable.
	}
}

// ownsWakeLines reports whether the bridge may put its two fixed lines, the
// doorbell and the urgent line, into a turn pi already runs: always in the
// plain extension, and behind a host's delivery only when the host allows it.
function ownsWakeLines(b: Bridge): boolean {
	return !b.deliver || b.busyDoorbell;
}

// runActive reports whether pi queues a wake line into an active agent run.
// ctx.isIdle() alone does not say so: it is also false during a manual
// /compact, when no run is active. pi ends its run before it awaits the
// agent_settled handlers, so an idle pi has no active run even while b.run is
// still open.
function runActive(b: Bridge): boolean {
	return b.run !== "" && !b.ctx.isIdle();
}

// scanUrgentSteer is the wake-only urgent delivery exchange. It never
// touches ordinary request state. It runs at the end of a model step: without
// an active run pi would store the line without a model call. Each request of
// this generation says that its messages are urgent, whichever doorbell it
// names. One line answers all of them: the drain that follows it takes urgent
// mail first, at most 20 messages, and reports what is left. A line that pi
// dropped announced nothing, so its mail gets another one. pi holds one line at
// a time; a person's steering message can keep that line waiting for one more
// step.
function scanUrgentSteer(pi: ExtensionAPI, b: Bridge): void {
	if (!b.ready || !b.doorbell.queued?.enqueued || b.urgentSteer.waiting || !ownsWakeLines(b)) return;
	const dir = path.join(b.dir, "urgent-steer", b.generation);
	let names: string[];
	try {
		names = fs.readdirSync(dir);
	} catch {
		return;
	}
	const { done, finished } = b.urgentSteer;
	const unread = new Set<string>();
	// The line carries the cohort of the request that names the most of the mail.
	let cohort = "";
	let most = 0;
	for (const name of names.sort()) {
		if (!name.endsWith(".json") || name.endsWith(".result.json") || name.endsWith(".observed.json")) continue;
		const candidate = name.slice(0, -5);
		if (!URGENT_STEER_COHORT.test(candidate) || finished.has(candidate)) continue;
		let rec: Record<string, unknown> | null;
		try {
			rec = JSON.parse(fs.readFileSync(path.join(dir, name), "utf8"));
		} catch {
			continue;
		}
		if (rec?.protocol !== PROTOCOL || rec.op !== "urgent_steer" || rec.generation !== b.generation || typeof rec.doorbell_attempt !== "string" || !DOORBELL_ATTEMPT.test(rec.doorbell_attempt) || rec.bridge_revision !== URGENT_STEER_REVISION) continue;
		if (!Array.isArray(rec.message_ids) || !rec.message_ids.every((id) => typeof id === "string" && id.length > 0 && id.length <= 255)) continue;
		let count = 0;
		for (const id of rec.message_ids as string[]) {
			if (!done.has(id) && drained(b, id)) done.add(id);
			if (done.has(id)) continue;
			unread.add(id);
			count++;
		}
		if (count === 0) finished.add(candidate);
		if (count > most) [cohort, most] = [candidate, count];
	}
	if (!cohort || !publishUrgentSteerSubmitted(dir, cohort, b.generation)) return;
	b.urgentSteer.sent.set(cohort, [...unread]);
	try {
		pi.sendMessage(
			{ customType: URGENT_STEER_TYPE, content: URGENT_STEER_LINE, display: true, details: { cohort, generation: b.generation } },
			{ deliverAs: "steer" },
		);
	} catch {
		return; // a synchronous throw is not evidence of durable admission
	}
	b.urgentSteer.waiting = cohort;
}

// drained reports whether this seat's drain already read the message: AMQ
// writes the drained receipt under the reader's own mailbox (internal/receipt).
function drained(b: Bridge, id: string): boolean {
	const handle = b.identity.handle;
	return exists(path.join(b.identity.root, "agents", handle, "receipts", `${id}__${handle}__drained.json`));
}

const URGENT_STEER_TYPE = "amq-urgent-steer";
const URGENT_STEER_COHORT = /^[a-f0-9]{16}$/;

// publishUrgentSteerSubmitted records that a line for the cohort goes to pi. The
// first record stays when pi dropped that line and the bridge sends another.
function publishUrgentSteerSubmitted(dir: string, cohort: string, generation: string): boolean {
	try {
		linkNew(dir, path.join(dir, `${cohort}.result.json`), JSON.stringify({ protocol: PROTOCOL, op: "urgent_steer", generation, cohort, submitted_at: new Date().toISOString() }));
		syncDir(dir);
		return true;
	} catch (err) {
		return (err as NodeJS.ErrnoException).code === "EEXIST";
	}
}

function writeUrgentSteerObservation(root: string, generation: string, cohort: string): boolean {
	const dir = path.join(root, generation);
	try {
		linkNew(dir, path.join(dir, `${cohort}.observed.json`), JSON.stringify({ protocol: PROTOCOL, op: "urgent_steer", generation, cohort, observed_at: new Date().toISOString() }));
		syncDir(dir);
		return true;
	} catch {
		return false;
	}
}

// writeDoorbellTurn attests the accepted attempt's turn for the wake's busy
// hold (docs/pi-bridge-protocol.md, doorbell): phase running when the
// doorbell's turn begins, phase ended when it completes. Best effort: the
// wake's ask hold governs a missing or stale attestation, and a running
// attestation names the generation and pid that own it, so a replacement
// pi process is never held by an old record. The write of a phase syncs its
// directory; a refresh of an unchanged running phase (durable false) does
// not, because readers compare its pid and generation with a live heartbeat,
// which a crash ends.
function writeDoorbellTurn(b: Bridge, attempt: string, phase: string, durable = true): void {
	const out = path.join(b.dir, "doorbell");
	const body = JSON.stringify({
		protocol: PROTOCOL,
		attempt,
		phase,
		generation: b.generation,
		pid: process.pid,
		updatedAt: new Date().toISOString(),
	});
	// The transition running -> ended rewrites this pi's own file: a tmp
	// write renamed over it, so a reader sees one of the two whole phases
	// and never a torn record.
	const tmp = path.join(out, `.${attempt}.turn.json.tmp`);
	try {
		fs.writeFileSync(tmp, body);
		fs.renameSync(tmp, path.join(out, `${attempt}.turn.json`));
		if (durable) syncDir(out);
	} catch {
		// Best effort: the wake's ask hold governs when evidence is unreadable.
		try {
			fs.unlinkSync(tmp);
		} catch {
			// Nothing to clean.
		}
	}
}

// changedNames lists the poll directory sub when it changed since its last
// listing (see RECONCILE_MS), so an idle poll's cost does not grow with the
// files that stay there. It returns null when it did not change, and undefined
// when it cannot be read.
function changedNames(b: Bridge, sub: keyof Bridge["listed"]): string[] | null | undefined {
	const dir = path.join(b.dir, sub);
	const last = b.listed[sub];
	const at = Date.now();
	try {
		const mtime = fs.statSync(dir).mtimeMs;
		if (mtime === last.mtime && last.at - mtime > COARSE_MTIME_MS && at - last.at < RECONCILE_MS) return null;
		const names = fs.readdirSync(dir);
		b.listed[sub] = { mtime, at };
		return names;
	} catch {
		return undefined;
	}
}

// discover adds the requests that are not handled yet to b.pending.
function discover(b: Bridge): void {
	const reqDir = path.join(b.dir, "requests");
	// The first listing finds only receipts that orphan recovery listed at
	// start; a later one can find a receipt another generation wrote since.
	const later = b.listed.requests.at > 0;
	const names = changedNames(b, "requests");
	if (!names) return;
	const listed = new Set<string>();
	for (const name of names) {
		const m = REQUEST_FILE.exec(name);
		if (!m) continue;
		const ref = m[1];
		listed.add(ref);
		if (b.handled.has(ref) || b.pending.has(ref) || b.shutdowns.has(ref)) continue;
		let shutdown = false;
		try {
			const request = JSON.parse(fs.readFileSync(path.join(reqDir, name), "utf8"));
			shutdown = request?.kind === "shutdown";
		} catch {
			// Ordinary examination reports an unreadable request invalid.
		}
		if (shutdown) {
			if (hasTerminal(b.dir, ref)) markHandled(b, ref);
			else b.shutdowns.add(ref);
			continue;
		}
		const receipt = exists(path.join(b.dir, "receipts", `${ref}.json`));
		if (receipt || hasTerminal(b.dir, ref)) {
			if (receipt && later) b.orphans?.add(ref);
			markHandled(b, ref);
			continue;
		}
		try {
			b.pending.set(ref, fs.statSync(path.join(reqDir, name)).mtimeMs);
		} catch {
			// Vanished between readdir and stat: nothing to answer.
		}
	}
	// handled holds only refs in the latest listing.
	for (const ref of b.handled) if (!listed.has(ref)) b.handled.delete(ref);
}

// applyCancels applies the cancel files in cancels/ (docs/pi-bridge-protocol.md,
// bridge revision 5). A cancel names one request: one without a receipt or a
// terminal event is refused cancelled and never runs; the request in flight
// is aborted only once it has started, so the abort never reaches a local
// turn; any other request is left alone. A cancel that is not applied yet
// stays open and is tried again on the next poll.
function applyCancels(b: Bridge): void {
	const names = changedNames(b, "cancels");
	if (names === undefined) return;
	if (names) {
		const listed = new Set(names.flatMap((name) => REQUEST_FILE.exec(name)?.[1] ?? []));
		for (const ref of listed) if (!b.cancelsDone.has(ref)) b.cancelsOpen.add(ref);
		for (const ref of b.cancelsDone) if (!listed.has(ref)) b.cancelsDone.delete(ref);
	}
	for (const ref of [...b.cancelsOpen]) {
		if (cancelApplied(b, ref)) {
			b.cancelsOpen.delete(ref);
			b.cancelsDone.add(ref);
		}
	}
}

// cancelApplied reports whether the cancel for ref needs no more work.
function cancelApplied(b: Bridge, ref: string): boolean {
	let rec: Record<string, unknown>;
	try {
		rec = JSON.parse(fs.readFileSync(path.join(b.dir, "cancels", `${ref}.json`), "utf8"));
	} catch {
		return true;
	}
	if (rec === null || typeof rec !== "object" || rec.protocol !== PROTOCOL || rec.ref !== ref) return true;
	const f = b.inflight;
	if (f?.ref === ref) {
		if (f.terminal) return true;
		if (!f.started) return false;
		b.ctx.abort();
		return true;
	}
	if (b.refusals.has(ref) || exists(path.join(b.dir, "receipts", `${ref}.json`)) || hasTerminal(b.dir, ref)) return true;
	if (!b.pending.has(ref)) return !exists(path.join(b.dir, "requests", `${ref}.json`)) || b.handled.has(ref);
	const fields: EventFields = { event: "refused", reason: "cancelled", error: "the request was cancelled before it was delivered" };
	if (appendEvent(b.dir, ref, fields)) markHandled(b, ref);
	else b.refusals.set(ref, fields);
	return true;
}

// markHandled records that ref needs no more work.
function markHandled(b: Bridge, ref: string): void {
	b.pending.delete(ref);
	b.shutdowns.delete(ref);
	b.handled.add(ref);
}

// scan examines every pending request in arrival order. Refusals are
// written at once; at most one request is delivered and in flight, and only
// into an idle pi. A request that arrives while pi or the bridge is busy is
// refused busy, never queued. A pending request stays pending until it is
// handled, so a failed claim or refusal append is retried on the next poll;
// a known refusal whose append failed stays pending even when its line is
// visible, because the line may not be durable.
function scan(pi: ExtensionAPI, b: Bridge): void {
	applyCancels(b);
	const pending = [...b.pending].sort(([ra, ma], [rb, mb]) => ma - mb || (ra < rb ? -1 : ra > rb ? 1 : 0));

	if (!b.orphans || b.orphans.size > 0) closeOrphanedReceipts(b);

	const f = b.inflight;
	if (f?.terminal) {
		settle(b, f.terminal); // retry a terminal append that failed
	} else if (f && !b.deliver && !f.started && Date.now() - f.deliveredAt > START_GRACE_MS && b.ctx.isIdle() && !b.ctx.hasPendingMessages()) {
		// pi reports a failed sendUserMessage out of band. An idle session
		// with nothing queued that never started the follow-up most likely
		// dropped it, but nothing proves that it did not run. A host's
		// delivery reports its own outcome instead.
		settle(b, { event: "uncertain", error: "pi is idle and never started the follow-up; the outcome is unknown" });
	}

	for (const [ref] of pending) {
		const decided = b.refusals.get(ref);
		if (decided) {
			if (appendEvent(b.dir, ref, decided)) {
				b.refusals.delete(ref);
				markHandled(b, ref);
			}
			continue;
		}
		const verdict = examine(b, ref);
		let { refuse, error } = verdict;
		// v1 refuses a busy target (the remote-control ADR). The check sits
		// at the admission boundary, before the receipt and the hand-off.
		const busy = refuse ? "" : busyReason(b).reason;
		if (busy) {
			refuse = "busy";
			error = busy;
		}
		if (refuse) {
			// The refusal is final for the ref. A failed append keeps it,
			// and the next poll appends the same refusal again.
			if (refuse === "revision" && !b.revisionNoticeShown) {
				// An old amq-remote cannot read the refusal's text, so the
				// owner's cue is this notice in pi.
				b.revisionNoticeShown = true;
				notify(b.ctx, "amq-bridge refused a remote request: the amq-remote on this machine is older than this pi extension. Upgrade amq-remote to the matching release and restart it.");
			}
			const fields: EventFields = { event: "refused", reason: refuse, error };
			if (appendEvent(b.dir, ref, fields)) markHandled(b, ref);
			else b.refusals.set(ref, fields);
			continue;
		}
		const claim = claimReceipt(b, ref);
		if (claim === "error") continue; // retried on the next poll
		markHandled(b, ref);
		if (claim === "taken") continue; // another bridge process already claimed it
		// A granted request's text ends with the line of its own arm, so its
		// own user message is the only one that matches it.
		const arm = verdict.granted ? randomBytes(16).toString("hex") : "";
		const f: Inflight = {
			ref,
			text: verdict.text,
			deliveredAt: Date.now(),
			started: false,
			tagged: false,
			arm,
			lastText: "",
			lastError: "",
			finalText: "",
			last: "",
			outcome: "",
			terminal: null,
		};
		b.inflight = f;
		if (b.deliver) {
			const request: AmqRequest = { ref, text: verdict.text, notAfter: verdict.notAfter };
			if (verdict.origin) request.origin = verdict.origin;
			try {
				b.deliver.send(b.ctx, request, reporter(b, ref));
			} catch (err) {
				// A reported outcome stands. A request the host reported
				// started may have run, so its outcome is unknown.
				if (!f.terminal && b.inflight === f) settle(b, { event: f.started ? "uncertain" : "failed", error: `deliver: ${String(err)}` });
			}
			continue;
		}
		// The guard is armed before the hand-off, so the first tool call of
		// the granted run already finds it.
		if (arm && !openArm(b.dir, arm, ref)) {
			settle(b, { event: "failed", error: "the guard of a granted task could not be armed; nothing was sent to pi" });
			continue;
		}
		try {
			pi.sendUserMessage(handoffText(f), { deliverAs: "followUp" });
		} catch (err) {
			if (arm) endArm(arm); // proven non-delivery
			settle(b, { event: "failed", error: `sendUserMessage: ${String(err)}` });
		}
	}
}

// reporter is the report callback for the request ref that a host's
// delivery was handed. A report for a request that is no longer this
// bridge's open request (decided, closed at shutdown, or from an earlier
// session) is ignored.
function reporter(b: Bridge, ref: string): (outcome: AmqOutcome) => void {
	return (outcome) => {
		const f = b.inflight;
		if (!f || f.ref !== ref || f.terminal) return;
		if ((outcome as { event?: unknown } | null)?.event !== "started") {
			settle(b, reportedFields(outcome));
			return;
		}
		if (f.started) return;
		f.started = true;
		appendEvent(b.dir, ref, { event: "started" });
	};
}

// reportedFields is the terminal event a host's report records: the report
// when it has a terminal AmqOutcome shape, else uncertain, with an error that
// names what the host sent.
function reportedFields(outcome: unknown): EventFields {
	const o = (outcome ?? {}) as { event?: unknown; text?: unknown; error?: unknown; reason?: unknown };
	switch (o.event) {
		case "completed":
			if (typeof o.text === "string") return { event: "completed", text: o.text };
			break;
		case "failed":
		case "uncertain":
			if (typeof o.error === "string") return { event: o.event, error: o.error };
			break;
		case "cancelled":
			return { event: "cancelled" };
		case "refused":
			if (o.reason === "expired" && (o.error === undefined || typeof o.error === "string")) return { event: "refused", reason: "expired", error: o.error };
			break;
	}
	let sent = "an unprintable value";
	try {
		sent = JSON.stringify(outcome) ?? String(outcome);
	} catch {
		// sent stays the placeholder.
	}
	return { event: "uncertain", error: `the host reported an outcome that is not an AmqOutcome: ${truncateUtf8(sent, 1024)}` };
}

function sanitizeBusyDetail(detail: string): string {
	return truncateUtf8(visible(detail.trim().replace(/[\r\n]+/g, " ")), 200);
}

// busyReason returns the stable refusal reason and optional host detail.
// An empty reason means no wait. A host busy check that throws counts as busy.
function busyReason(b: Bridge): { reason: string; detail: string } {
	if (b.inflight) return { reason: "another remote request is in flight", detail: "" };
	if (!b.deliver) return { reason: !b.ctx.isIdle() || b.ctx.hasPendingMessages() ? "pi is busy with other work" : "", detail: "" };
	try {
		const answer = b.deliver.busy(b.ctx);
		return {
			reason: answer ? "pi is busy with other work" : "",
			// Host text is one bounded line without hidden terminal controls.
			detail: typeof answer === "string" ? sanitizeBusyDetail(answer) : "",
		};
	} catch (err) {
		return { reason: `deliver.busy: ${String(err)}`, detail: "" };
	}
}

type Verdict = { refuse: string; error: string; text: string; notAfter: string; granted: boolean; origin?: { carrier: string; name: string } };

// MAX_ORIGIN_NAME is the protocol's bound on a request origin's name.
const MAX_ORIGIN_NAME = 64;

// originOf is the request's origin when it is valid (both fields non-empty
// strings, name at most 64 bytes), else undefined.
function originOf(v: unknown): { carrier: string; name: string } | undefined {
	if (v === null || typeof v !== "object") return undefined;
	const { carrier, name } = v as { carrier?: unknown; name?: unknown };
	if (typeof carrier !== "string" || !carrier || typeof name !== "string" || !name) return undefined;
	return Buffer.byteLength(name, "utf8") <= MAX_ORIGIN_NAME ? { carrier, name } : undefined;
}

function examine(b: Bridge, ref: string): Verdict {
	const refuse = (reason: string, error: string): Verdict => ({ refuse: reason, error, text: "", notAfter: "", granted: false });
	let req: Record<string, unknown>;
	try {
		req = JSON.parse(fs.readFileSync(path.join(b.dir, "requests", `${ref}.json`), "utf8"));
	} catch (err) {
		return refuse("invalid", `unreadable request: ${String(err)}`);
	}
	if (req === null || typeof req !== "object") return refuse("invalid", "request is not a JSON object");
	if (req.ref !== ref) return refuse("invalid", "request ref does not match its file name");
	if (typeof req.text !== "string" || req.text.trim() === "") return refuse("invalid", "request text is empty");
	if (req.deliver_as !== "followUp") return refuse("unsupported", `deliver_as ${JSON.stringify(req.deliver_as)} is not followUp`);
	const rev = req.bridge_revision;
	if (typeof rev !== "number" || rev < MIN_ADAPTER_REVISION || rev > BRIDGE_REVISION) {
		return refuse(
			"revision",
			`the request needs bridge_revision ${rev === undefined ? "(none)" : JSON.stringify(rev)} and this pi bridge accepts ${MIN_ADAPTER_REVISION} to ${BRIDGE_REVISION}: upgrade amq-remote to the release that matches this extension and restart it`,
		);
	}
	const notAfter = typeof req.not_after === "string" ? Date.parse(req.not_after) : Number.NaN;
	if (Number.isNaN(notAfter)) return refuse("invalid", "not_after is not an RFC 3339 time");
	if (Date.now() > notAfter) return refuse("expired", "not_after passed before delivery");
	const hint = req.epoch_hint ?? "";
	if (typeof hint !== "string") return refuse("invalid", "epoch_hint is not a string");
	// The hint names the session generation the request addresses. An
	// absent or empty hint addresses none, so a request retained across
	// session_start never runs in a session it was not sent to.
	if (hint !== b.generation) return refuse("generation", "epoch_hint does not match the live session generation");
	const { granted = false } = req;
	if (typeof granted !== "boolean") return refuse("invalid", "granted is not a boolean");
	if (granted) {
		// A granted request runs only where the guard asks the person at
		// this pi's terminal: the TUI, with this extension's own hand-off. A
		// bridge that cannot ask publishes no gate, so this is a second fence.
		if (rev < GRANT_REVISION) {
			return refuse("revision", `a granted request needs bridge_revision ${GRANT_REVISION} or later, and this one needs ${rev}: upgrade amq-remote to the release that matches this extension and restart it`);
		}
		if (modeOf(b.ctx) !== "tui" || b.deliver) return refuse("unsupported", "a granted task needs the pi terminal UI");
	}
	return { refuse: "", error: "", text: req.text, notAfter: req.not_after as string, granted, origin: originOf(req.origin) };
}

// chatEnded reports whether pi closed the chat of ctx: every read of a closed
// chat throws, and a throw in a timer ends pi.
function chatEnded(ctx: ExtensionContext): boolean {
	return modeOf(ctx) === "";
}

// modeOf is pi's run mode now, "" when the context cannot tell.
function modeOf(ctx: ExtensionContext): string {
	try {
		return ctx.mode;
	} catch {
		return "";
	}
}

// gates reports whether this bridge can guard a granted task: pi runs in
// its TUI and the bridge hands requests to pi with its own sendUserMessage.
function gates(b: Bridge): boolean {
	return b.surface === "tui" && !b.deliver;
}

// claimReceipt publishes receipts/<ref>.json create-new. The receipt is the
// admission claim, written before the hand-off to pi, so a ref is never
// delivered twice.
function claimReceipt(b: Bridge, ref: string): "claimed" | "taken" | "error" {
	const body = JSON.stringify({
		protocol: PROTOCOL,
		ref,
		session_generation: b.generation,
		delivered_at: new Date().toISOString(),
		pid: process.pid,
	});
	const dir = path.join(b.dir, "receipts");
	try {
		linkNew(dir, path.join(dir, `${ref}.json`), body);
	} catch (err) {
		return (err as NodeJS.ErrnoException).code === "EEXIST" ? "taken" : "error";
	}
	// The link published the receipt; a failed directory sync cannot take it
	// back, so the request is dispatched with its durability uncertain, as
	// the adapter's own publication does.
	syncDir(dir);
	return "claimed";
}

// linkNew publishes body at file create-new: a complete, fsynced temporary
// file in dir is hard-linked into place, so a reader sees the whole body or
// no file. It throws EEXIST when file exists.
function linkNew(dir: string, file: string, body: string): void {
	const tmp = writeTemp(dir, body);
	try {
		fs.linkSync(tmp, file);
	} finally {
		fs.rmSync(tmp, { force: true });
	}
}

// processStart is the native start token of this pi process. It does not
// change while the process runs, so it is read once, when the extension
// loads, without blocking pi. Until the read finishes, and when it fails,
// it is undefined and liveness omits process_start. The read may take
// OWNER_STALE_MS: pi can block its event loop for seconds while it opens a long
// chat, and a timer that expires in that time runs before the finished
// command is seen. A later token would come too late for the takeover of an
// earlier image's record, which is stale by then. Without a token this image's
// own record has no process_start for the life of the image. processStartRead
// settles when the read finished, failed or timed out; it never rejects.
let processStart: string | undefined;
let processStartDone = false;
let processStartRead: Promise<void> | null = null;

function readProcessStart(): Promise<void> {
	processStartRead ??= new Promise<void>((resolve) => {
		let timer: ReturnType<typeof setTimeout> | undefined;
		const chunks: Buffer[] = [];
		let size = 0;
		const done = (output?: string) => {
			if (processStartDone) return;
			processStartDone = true;
			clearTimeout(timer);
			process.off("exit", stop);
			try {
				const token: unknown = output === undefined ? undefined : JSON.parse(output);
				if (typeof token === "string" && /^[0-9]+(?:\.[0-9]+)?$/.test(token)) processStart = token;
			} catch {
				// A bridge can still publish a heartbeat without the optional token.
			}
			resolve();
		};
		let child: childProcess.ChildProcess;
		const stop = () => void child.kill();
		try {
			// stderr is ignored, so no diagnostic output can crowd out the token.
			child = childProcess.spawn("amq", ["coop", "parent-start", "--json"], { stdio: ["ignore", "pipe", "ignore"] });
		} catch {
			return done();
		}
		child.on("error", () => done());
		child.on("close", (code) => done(code === 0 ? Buffer.concat(chunks).toString("utf8") : undefined));
		child.stdout?.on("data", (chunk: Buffer) => {
			size += chunk.length;
			if (size > 1024) {
				child.kill();
				return done();
			}
			chunks.push(chunk);
		});
		timer = setTimeout(() => {
			stop();
			done();
		}, OWNER_STALE_MS);
		// A command that hangs must not hold the exit of a one-shot pi, and must
		// not outlive it. After a failed spawn, Bun's stdout has no unref.
		process.once("exit", stop);
		timer.unref();
		child.unref();
		(child.stdout as Partial<import("node:net").Socket> | null)?.unref?.();
	});
	return processStartRead;
}

// writeLiveness replaces bridge.liveness atomically. The record is not
// fsynced, so after power loss the rename can leave an empty or torn record.
// The wake holds typed doorbells on such a record while it is younger than
// OWNER_STALE_MS and reads it as absent once it is older; a restarted pi
// bridge takes it over then. The rename stays synchronous, so no earlier
// write can land after the last.
function writeLiveness(b: Bridge, live: boolean): void {
	const body = JSON.stringify({
		protocol: PROTOCOL,
		live,
		at: new Date().toISOString(),
		pid: process.pid,
		process_start: processStart,
		surface: b.surface,
		session_generation: b.generation,
		bridge_revision: BRIDGE_REVISION,
		// A live process is not ready for a doorbell before pi has a model.
		// The wake holds in that state and retries after this becomes true.
		urgent_steer: ownsWakeLines(b) ? URGENT_STEER_REVISION : undefined,
		doorbell: b.ready,
		prompt_state_dir: b.endpointStateDir,
		prompt_target: `pi:${b.identity.handle}`,
		has_ui: !chatEnded(b.ctx) && b.ctx.hasUI,
		open_prompts: openPrompts(b.identity).length,
		queued_doorbell:
			live && b.doorbell.queued?.enqueued
				? { attempt: b.doorbell.queued.attempt, enqueued_at: new Date(b.doorbell.queued.queuedAt).toISOString() }
				: undefined,
		gate: gates(b) || undefined,
		session_id: sessionIdOf(b.ctx) || undefined,
		session_file: sessionFileOf(b.ctx) || undefined,
		activity: ACTIVITY_VERSION,
		upgrade: b.upgrade || undefined,
	});
	try {
		const tmp = writeTemp(b.dir, body, false);
		// After the rename the path can already name another bridge's record.
		const stamp = stampOf(tmp);
		fs.renameSync(tmp, path.join(b.dir, "bridge.liveness"));
		b.record = { stamp, generation: b.generation, pid: process.pid };
	} catch {
		// The next heartbeat retries; a missed beat reads as stale, never live.
	}
}

// closeOrphanedReceipts closes receipts that an earlier bridge process or
// generation left without a terminal event, so the adapter does not report
// them running forever. The outcome of such a request is unknown, so the
// event is `uncertain`. A request whose last event (or receipt) is younger
// than OWNER_STALE_MS may still run in a stalled owner and is left open
// until it is older. receipts/ is listed once; later polls look only at the
// receipts still open.
function closeOrphanedReceipts(b: Bridge): void {
	if (!b.orphans) {
		try {
			b.orphans = new Set(fs.readdirSync(path.join(b.dir, "receipts")).flatMap((name) => REQUEST_FILE.exec(name)?.[1] ?? []));
		} catch {
			return;
		}
	}
	for (const ref of [...b.orphans]) {
		try {
			const rc = JSON.parse(fs.readFileSync(path.join(b.dir, "receipts", `${ref}.json`), "utf8"));
			const retry = b.orphanRetry.has(ref);
			if (rc.session_generation === b.generation || (!retry && hasTerminal(b.dir, ref))) {
				b.orphans.delete(ref);
				continue;
			}
			if (!retry && Date.now() - lastEventAt(b.dir, ref) < OWNER_STALE_MS) continue;
			const ok = appendEvent(b.dir, ref, {
				event: "uncertain",
				error: "the pi bridge restarted before the request settled; the outcome is unknown",
			});
			if (ok) {
				b.orphanRetry.delete(ref);
				b.orphans.delete(ref);
			} else {
				b.orphanRetry.add(ref);
			}
		} catch {
			// An unreadable receipt is not recovered yet; scan reads it again.
		}
	}
}

// lastEventAt is when ref's last event was written, or its receipt when it
// has no event.
function lastEventAt(dir: string, ref: string): number {
	try {
		return fs.statSync(path.join(dir, "events", `${ref}.jsonl`)).mtimeMs;
	} catch {
		return fs.statSync(path.join(dir, "receipts", `${ref}.json`)).mtimeMs;
	}
}

function hasTerminal(dir: string, ref: string): boolean {
	let data: string;
	try {
		data = fs.readFileSync(path.join(dir, "events", `${ref}.jsonl`), "utf8");
	} catch {
		return false;
	}
	for (const line of data.split("\n")) {
		try {
			if (TERMINAL.has(JSON.parse(line).event)) return true;
		} catch {
			// A partial line is never terminal evidence.
		}
	}
	return false;
}

// appendEvent appends one fsynced JSON line to events/<ref>.jsonl and reports
// whether the line is durable. The extension is the single writer of the
// stream. A trailing fragment without a newline (a crash or a failed write
// mid-append) is closed with a newline before the new line, so the new line
// always parses; the fragment stays a line that readers skip. Bytes are only
// ever appended, never truncated.
function appendEvent(dir: string, ref: string, fields: EventFields): boolean {
	const ev: Record<string, string> = { protocol: PROTOCOL, ref, event: fields.event };
	if (fields.kind) ev.kind = fields.kind;
	if (fields.session_generation) ev.session_generation = fields.session_generation;
	if (fields.text) ev.text = truncateUtf8(fields.text, MAX_EVENT_TEXT);
	if (fields.error) ev.error = truncateUtf8(fields.error, MAX_EVENT_TEXT);
	if (fields.reason) ev.reason = fields.reason;
	ev.at = new Date().toISOString();
	return appendLine(path.join(dir, "events", `${ref}.jsonl`), `${JSON.stringify(ev)}\n`);
}

// appendLine appends one fsynced line and reports whether it is durable. A
// line written into an empty file is durable only once the directory entry
// is synced too, because the file may be new.
function appendLine(file: string, line: string): boolean {
	let fd: number | undefined;
	try {
		fd = fs.openSync(file, "a+", 0o600);
		const size = fs.fstatSync(fd).size;
		const empty = size === 0;
		const last = Buffer.alloc(1);
		if (size > 0 && fs.readSync(fd, last, 0, 1, size - 1) === 1 && last[0] !== 0x0a) writeAll(fd, "\n");
		writeAll(fd, line);
		fs.fsyncSync(fd);
		return !empty || syncDir(path.dirname(file));
	} catch {
		return false;
	} finally {
		if (fd !== undefined) {
			try {
				fs.closeSync(fd);
			} catch {
				// The line was fsynced before close.
			}
		}
	}
}

function writeAll(fd: number, text: string): void {
	const buf = Buffer.from(text, "utf8");
	if (fs.writeSync(fd, buf) !== buf.length) throw new Error("short write");
}

// sessionIdOf is pi's own session id, which a relay share pins and which
// names the activity file; "" when pi gives none that is safe as a file name.
function sessionIdOf(ctx: ExtensionContext): string {
	try {
		// ReadonlySessionManager.getSessionId: pi session-manager.d.ts:178,246.
		const id = ctx.sessionManager.getSessionId();
		return SESSION_ID.test(id) ? id : "";
	} catch {
		return "";
	}
}

// sessionFileOf is the absolute path of pi's current session file, or "" when
// pi runs in memory or the session manager returns none.
function sessionFileOf(ctx: ExtensionContext): string {
	try {
		const sm = ctx.sessionManager as { getSessionFile?: () => string | undefined };
		const file = sm.getSessionFile?.();
		return typeof file === "string" && path.isAbsolute(file) ? file : "";
	} catch {
		return "";
	}
}

type ActivityFields = { kind: string; id?: string; text?: string; tool?: string; status?: string };

// ActivityWriter is a bridge's one ordered writer of its activity stream. A
// pi event handler only queues; the writer runs at most one fs.promises
// operation at a time, appends the lines queued together in one write, and
// runs a run start's trim as a step between them, so the file keeps the
// order of seq. The stream is best effort and is not fsynced: a failed
// append drops its lines, and a crash can lose the last ones. flushed
// settles when the queue is empty; it never rejects.
type ActivityStep = { file: string; line: string } | { file: string; trim: true };
// closed is set when session_shutdown stops waiting for the writer. The
// writer then drops its queue and changes no file, so it cannot append to or
// trim a session file that a reloaded bridge writes.
type ActivityWriter = { steps: ActivityStep[]; running: boolean; flushed: Promise<void>; closed: boolean };

// appendActivity queues one record for activity/<session_id>.jsonl. The
// stream never affects a request.
function appendActivity(b: Bridge, f: ActivityFields): void {
	if (!b.sessionId) return;
	const rec: Record<string, string | number> = { protocol: PROTOCOL, seq: ++b.seq, at: new Date().toISOString(), session: b.sessionId, turn: b.turn };
	if (b.run) rec.run = b.run;
	rec.kind = f.kind;
	if (f.id) rec.id = f.id;
	if (f.text) rec.text = f.text;
	if (f.tool) rec.tool = f.tool;
	if (f.status) rec.status = f.status;
	const file = path.join(b.dir, "activity", `${b.sessionId}.jsonl`);
	const w = b.activity;
	if (f.kind === "run_start") w.steps.push({ file, trim: true });
	w.steps.push({ file, line: `${JSON.stringify(rec)}\n` });
	if (w.running) return;
	w.running = true;
	w.flushed = writeActivity(b, w);
}

async function writeActivity(b: Bridge, w: ActivityWriter): Promise<void> {
	try {
		for (let step = w.steps.shift(); step; step = w.steps.shift()) {
			if (w.closed) {
				w.steps.length = 0;
				break;
			}
			if ("trim" in step) {
				b.runStartAt = await keepLastRun(w, step.file, b.runStartAt);
				continue;
			}
			let text = step.line;
			while (w.steps.length > 0) {
				const next = w.steps[0];
				if ("trim" in next || next.file !== step.file) break;
				text += next.line;
				w.steps.shift();
			}
			await appendActivityLines(w, step.file, text);
		}
	} finally {
		// Set in the same step that found the queue empty, so a record queued
		// after it starts a new run of the writer.
		w.running = false;
	}
}

// appendActivityLines appends whole lines in one write. A file already past
// MAX_ACTIVITY_FILE_HARD is truncated first: the history is not evidence. A
// trailing fragment without a newline is closed first, so the lines parse.
// Nothing is written once the writer is closed.
async function appendActivityLines(w: ActivityWriter, file: string, text: string): Promise<void> {
	let fh: fs.promises.FileHandle | undefined;
	try {
		fh = await fs.promises.open(file, "a+", 0o600);
		let size = (await fh.stat()).size;
		if (w.closed) return;
		if (size > MAX_ACTIVITY_FILE_HARD) {
			await fh.truncate(0);
			size = 0;
		}
		if (size > 0) {
			const last = Buffer.alloc(1);
			if ((await fh.read(last, 0, 1, size - 1)).bytesRead === 1 && last[0] !== 0x0a) text = `\n${text}`;
		}
		if (w.closed) return;
		// The batch goes in one write call when the OS takes it whole;
		// FileHandle.writeFile would split it into 512 KiB writes.
		const buf = Buffer.from(text, "utf8");
		for (let off = 0; off < buf.length; ) {
			const { bytesWritten } = await fh.write(buf, off, buf.length - off);
			if (bytesWritten <= 0) throw new Error("short write");
			off += bytesWritten;
		}
	} catch {
		// The lines are dropped.
	} finally {
		try {
			await fh?.close();
		} catch {
			// Nothing more to release.
		}
	}
}

// keepLastRun replaces an activity file past MAX_ACTIVITY_FILE with its bytes
// from offset from on (the last run, which has settled), through a renamed
// temporary file, so a reader sees either the old file or the new one. It
// returns the file's size, where the next record starts. It changes no file
// once the writer is closed.
async function keepLastRun(w: ActivityWriter, file: string, from: number): Promise<number> {
	let size: number;
	try {
		size = (await fs.promises.stat(file)).size;
	} catch {
		return 0;
	}
	if (size <= MAX_ACTIVITY_FILE) return size;
	const tail = Buffer.alloc(from >= 0 && from < size ? size - from : 0);
	const tmp = `${file}.tmp`;
	try {
		const fh = await fs.promises.open(file, "r");
		try {
			if (tail.length > 0 && (await fh.read(tail, 0, tail.length, from)).bytesRead !== tail.length) throw new Error("short read");
		} finally {
			await fh.close();
		}
		if (w.closed) return size;
		await fs.promises.writeFile(tmp, tail, { mode: 0o600 });
		if (w.closed) throw new Error("writer closed");
		await fs.promises.rename(tmp, file);
		return tail.length;
	} catch {
		try {
			await fs.promises.unlink(tmp);
		} catch {
			// Nothing was left behind.
		}
		return size;
	}
}

// activityHooks records the whole session, not only remote requests: runs,
// turn boundaries, whole user and assistant messages, and tool calls with
// their results. Event names and payloads are pi-coding-agent
// dist/core/extensions/types.d.ts: turn_start/turn_end :790-:802,
// message_end :816, tool_execution_start :821, tool_execution_end :840;
// agent_start, agent_before_settle and agent_settled are src/core/extensions/
// types.ts AgentStartEvent, AgentBeforeSettleEvent and AgentSettledEvent.
// Streaming deltas are not recorded.
//
// A run is one prompt: agent_start repeats inside it when pi continues or
// retries, and agent_settled comes once, when nothing more will run.
function activityHooks(pi: ExtensionAPI, get: () => Bridge | null): void {
	pi.on("agent_start", () => {
		const b = get();
		if (b) openRun(b);
	});
	pi.on("agent_before_settle", (event) => {
		const b = get();
		if (b) b.runOutcome = event.outcome;
	});
	pi.on("agent_settled", (event) => {
		const b = get();
		if (!b) return;
		appendActivity(b, { kind: "settled", status: event.aborted ? "aborted" : b.runOutcome || "error" });
		b.run = "";
		b.runOutcome = "";
		b.requestUser = null;
	});
	pi.on("turn_start", () => {
		const b = get();
		if (!b) return;
		b.turn = `${b.generation.slice(0, 8)}-${++b.turns}`;
		appendActivity(b, { kind: "turn_start" });
	});
	pi.on("turn_end", () => {
		const b = get();
		if (!b) return;
		appendActivity(b, { kind: "turn_end" });
		// pi emits turn_end after every model/tool iteration (pi agent
		// agent-loop.ts, before the continuation decision), so a tool call
		// inside the doorbell's work is not its end: refresh the running
		// attestation and end it only when the run settles.
		if (b.doorbell.turn && !b.doorbell.agentEnded) {
			writeDoorbellTurn(b, b.doorbell.turn, "running", false);
		}
		b.turn = "";
	});
	pi.on("message_end", (event) => {
		const b = get();
		if (!b) return;
		const msg = event.message as { role?: string; content?: unknown };
		if (msg.role !== "user" && msg.role !== "assistant") return;
		// The request's own user message carries its ref.
		const request = msg.role === "user" ? b.requestUser : null;
		if (msg.role === "user") b.requestUser = null;
		const text = truncateUtf8(request?.text ?? textOf(msg.content), MAX_ACTIVITY_TEXT);
		if (text) appendActivity(b, { kind: msg.role, id: request?.ref, text });
	});
	pi.on("tool_execution_start", (event) => {
		const b = get();
		if (b) appendActivity(b, { kind: "tool_start", id: event.toolCallId, tool: event.toolName });
	});
	pi.on("tool_execution_end", (event) => {
		const b = get();
		if (!b) return;
		// result is an AgentToolResult: pi-agent-core dist/types.d.ts:370,
		// content is text or image parts.
		const text = textOf((event.result as { content?: unknown } | undefined)?.content);
		const cap = MAX_ACTIVITY_TEXT - 12;
		const bounded = Buffer.byteLength(text, "utf8") > cap ? `${truncateUtf8(text, cap)}\n[truncated]` : text;
		appendActivity(b, { kind: "tool_end", id: event.toolCallId, tool: event.toolName, text: bounded, status: event.isError ? "failed" : "completed" });
	});
}

// openRun opens pi's run in the bridge: at agent_start, or when the bridge
// begins during the run. Inside an open run it changes nothing.
function openRun(b: Bridge): void {
	if (b.run) return;
	b.run = `${b.generation.slice(0, 8)}-r${++b.runs}`;
	b.runOutcome = "";
	appendActivity(b, { kind: "run_start" });
}

function noteAssistant(f: Inflight, message: unknown): void {
	const msg = message as { role?: string; content?: unknown; errorMessage?: unknown; stopReason?: unknown };
	if (msg.role !== "assistant") return;
	const text = textOf(msg.content);
	if (text) f.lastText = text;
	if (typeof msg.errorMessage === "string" && msg.errorMessage) f.lastError = msg.errorMessage;
	const toolCall = Array.isArray(msg.content) && msg.content.some((p) => p && p.type === "toolCall");
	f.finalText = msg.stopReason === "stop" && !toolCall ? text : "";
	f.last = msg.stopReason === "error" || msg.stopReason === "aborted" ? msg.stopReason : toolCall ? "tools" : "answered";
	f.outcome = "";
}

function textOf(content: unknown): string {
	if (typeof content === "string") return content;
	if (!Array.isArray(content)) return "";
	return content
		.filter((p) => p && p.type === "text" && typeof p.text === "string")
		.map((p) => p.text as string)
		.join("");
}

function truncateUtf8(s: string, max: number): string {
	const buf = Buffer.from(s, "utf8");
	if (buf.length <= max) return s;
	let end = max;
	while (end > 0 && (buf[end] & 0xc0) === 0x80) end--;
	return buf.subarray(0, end).toString("utf8");
}

// writeTemp writes body whole to a new temporary file in dir and returns its
// path; on failure it leaves no file. The file is fsynced unless durable is
// false, for a record that needs an atomic replace but not durability.
function writeTemp(dir: string, body: string, durable = true): string {
	const tmp = path.join(dir, `.tmp-${process.pid}-${randomUUID()}`);
	const fd = fs.openSync(tmp, "wx", 0o600);
	let whole = false;
	try {
		writeAll(fd, body);
		if (durable) fs.fsyncSync(fd);
		whole = true;
	} finally {
		fs.closeSync(fd);
		if (!whole) fs.rmSync(tmp, { force: true });
	}
	return tmp;
}

// syncDir fsyncs a directory and reports whether its entries are durable. A
// platform that does not support directory fsync (EINVAL, ENOTSUP) counts
// as durable; any other failure does not.
function syncDir(dir: string): boolean {
	try {
		const fd = fs.openSync(dir, "r");
		try {
			fs.fsyncSync(fd);
		} finally {
			fs.closeSync(fd);
		}
		return true;
	} catch (err) {
		const code = (err as NodeJS.ErrnoException).code;
		return code === "EINVAL" || code === "ENOTSUP";
	}
}

function exists(p: string): boolean {
	try {
		fs.statSync(p);
		return true;
	} catch {
		return false;
	}
}

// WAKE_DIALOG is the marker the AMQ wake reads (docs/wake-operations.md):
// while it exists the wake holds its doorbell instead of typing into pi.
// This extension is the only writer of a pi agent's marker, and it removes
// only a marker it wrote; no AMQ Go path writes or conditionally removes a
// pi agent's marker. That is why it needs no .wake.dialog.lock, which Node
// cannot take (it has no flock).
const WAKE_DIALOG = ".wake.dialog";
const WAKE_DIALOG_PROMPT = "ui_prompt";
const WAKE_DIALOG_TRUST = "project_trust";
const GATE_DIALOGS_DIR = "gate-dialogs";
const PROMPT_ID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

function validPromptId(value: unknown): string {
	return typeof value === "string" && PROMPT_ID_RE.test(value) ? value : "";
}

// openAdvisoryGateDialog writes an advisory-only dialog record for a live
// non-terminal actionGate Buzz dialog under extensions/pi-bridge/gate-dialogs/.
// It never writes .wake.dialog and never holds the wake doorbell.
function openAdvisoryGateDialog(b: Bridge | null, promptId: string, dialogId: string, openedAt: string): void {
	if (!b || !validPromptId(promptId) || !owns(b)) return;
	const dir = path.join(b.dir, GATE_DIALOGS_DIR);
	const record = {
		schema: 1,
		harness: "pi",
		kind: "confirm",
		prompt_id: promptId,
		dialog_id: dialogId,
		opened_at: openedAt.replace(/\.\d{3}Z$/, "Z"),
		pid: process.pid,
		process_start: processStart || undefined,
		session_generation: b.generation,
		root: b.identity.root,
		handle: b.identity.handle,
	};
	try {
		fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
		const temp = writeTemp(dir, `${JSON.stringify(record)}\n`);
		try {
			fs.renameSync(temp, path.join(dir, `${promptId}.json`));
			b.gateDialogs.add(promptId);
		} catch {
			fs.rmSync(temp, { force: true });
		}
	} catch {
		// Advisory evidence is best-effort; never block or fail the Buzz dialog.
	}
}

// closeAdvisoryGateDialog removes only the exact prompt_id file opened by b.
function closeAdvisoryGateDialog(b: Bridge | null, promptId: string): void {
	if (!b || !validPromptId(promptId)) return;
	b.gateDialogs.delete(promptId);
	try {
		fs.rmSync(path.join(b.dir, GATE_DIALOGS_DIR, `${promptId}.json`), { force: true });
	} catch {
		// Already removed or bridge dir gone.
	}
}

// wakeAgentDir is this pi's AMQ agent directory, or "" without an identity
// or an existing mailbox.
function wakeAgentDir(id: AmqIdentity | undefined): string {
	if (!id) return "";
	const dir = path.join(id.root, "agents", id.handle);
	try {
		return fs.lstatSync(dir).isDirectory() ? dir : "";
	} catch {
		return "";
	}
}

// Question is one question as the marker and the remote dialog show it.
type Question = {
	event: string; kind: string; title: string; promptId: string; openedAt: string;
	shown: boolean; remote: { dir: string; id: string } | null;
};

// Prompt is a question that pi reported, or the end (ended) of one whose start
// is not reported yet. by is the pi API object that heard it, chat the chat on
// the screen then, or null between two chats until the next one serves.
type Prompt = { by: object; chat: ExtensionContext | null; ended: boolean; q: Question };

// Prompts holds the questions of one mailbox in this process, oldest first,
// the last chat that served, and the marker bytes this process last wrote.
type Prompts = { id: AmqIdentity; asked: Prompt[]; chat: { ctx: ExtensionContext; draw: (s: Prompts) => void; manager?: ExtensionContext["sessionManager"] } | null; written: string };

// promptsOf is the one Prompts of a mailbox. The process holds it, because pi
// evaluates this module again on /reload. A change of the types needs a new key.
function promptsOf(id: AmqIdentity): Prompts {
	const held = globalThis as { [k: symbol]: Map<string, Prompts> | undefined };
	const all = (held[Symbol.for("amq.pi-bridge.prompts.v1")] ??= endedAtExit(new Map()));
	const key = path.join(id.root, "agents", id.handle);
	if (!all.has(key)) all.set(key, { id, asked: [], chat: null, written: "" });
	return all.get(key) as Prompts;
}

// endedAtExit ends the questions that are still open when the process exits:
// pi reports no end for them, and their chat may get no session_shutdown.
function endedAtExit(all: Map<string, Prompts>): Map<string, Prompts> {
	process.once("exit", () => {
		for (const s of all.values()) {
			for (const p of s.asked) closeRemoteDialog(p.q);
			if (s.written) closeWakeDialog(s.id, s.written);
		}
	});
	return all;
}

// isOpen reports whether a question is on the screen. pi takes the questions of
// a chat that it closes off the screen, and reports no end; a late end can come.
function isOpen(p: Prompt): boolean {
	return !p.ended && !(p.chat && chatEnded(p.chat));
}

function openPrompts(id: AmqIdentity): Question[] {
	return [...new Set(promptsOf(id).asked.filter(isOpen).map((p) => p.q))];
}

// hasStartupWakeDialog protects the launch-owned hold from every Pi marker.
function hasStartupWakeDialog(file: string): boolean {
	try {
		const current = JSON.parse(fs.readFileSync(file, "utf8"));
		return current?.schema === 1 && current?.event === "Startup";
	} catch {
		return false;
	}
}

// openWakeDialog installs the marker by an exclusive temp file and a rename,
// without fsync: the marker is advisory, and the prompt is rendering. It
// returns the bytes it installed, or "" when it installed none.
function openWakeDialog(id: AmqIdentity, p: Question, owner: Bridge | null): string {
	const dir = wakeAgentDir(id);
	if (!dir) return "";
	const marker = {
		schema: 1,
		event: p.event,
		harness: "pi",
		kind: p.kind,
		opened_at: p.openedAt,
		pid: process.pid,
		session_generation: owner?.generation || undefined,
		prompt_id: p.promptId,
	};
	const file = path.join(dir, WAKE_DIALOG);
	if (hasStartupWakeDialog(file)) return "";
	const temp = path.join(dir, `.wake.dialog.tmp.${process.pid}.${randomUUID()}`);
	const text = `${JSON.stringify(marker)}\n`;
	try {
		fs.writeFileSync(temp, text, { flag: "wx", mode: 0o600 });
		if (hasStartupWakeDialog(file)) {
			fs.unlinkSync(temp);
			return "";
		}
		fs.renameSync(temp, file);
		return text;
	} catch {
		try {
			fs.unlinkSync(temp);
		} catch {
			// The temp file was never created or is already gone.
		}
		return "";
	}
}

// closeWakeDialog removes the marker only when this extension wrote it, so
// a marker another writer installed keeps holding. With only, it removes the
// marker only while the file holds exactly those bytes.
function closeWakeDialog(id: AmqIdentity, only: string): void {
	const dir = wakeAgentDir(id);
	if (!dir) return;
	const file = path.join(dir, WAKE_DIALOG);
	try {
		const text = fs.readFileSync(file, "utf8");
		if (only) {
			if (text === only) fs.unlinkSync(file);
			return;
		}
		const marker = JSON.parse(text) as { event?: string; harness?: string };
		if ((marker.event === WAKE_DIALOG_PROMPT || marker.event === WAKE_DIALOG_TRUST) && marker.harness === "pi") fs.unlinkSync(file);
	} catch {
		// No marker, or one this extension did not write.
	}
}

// The remote dialog store is <store>/dialogs/<binding>/{requests,resolved}
// (internal/remote/dialog). A seam shows a dialog in Buzz only when a mailbox
// binding names this pi's root and handle; without one it does nothing. The Go
// liveness rule also compares the holder's pid and process start token, which
// Node cannot read portably, so only a binding whose root is gone counts as
// ended here.
function remoteStore(): string {
	const file = process.env.AMQ_REMOTE_BINDING?.trim();
	return file ? path.dirname(file) : path.join(os.homedir(), ".amq", "remote");
}

function realPath(p: string): string {
	try {
		return fs.realpathSync(p);
	} catch {
		return path.resolve(p);
	}
}

// remoteBinding is the name of the mailbox binding that serves this pi.
function remoteBinding(store: string, id: AmqIdentity | undefined): string {
	if (!id) return "";
	const { root, handle } = id;
	const want = realPath(root);
	let names: string[] = [];
	try {
		names = fs.readdirSync(path.join(store, "bindings"));
	} catch {
		return "";
	}
	for (const file of names.sort()) {
		const name = file.replace(/\.json$/, "");
		if (name === file || file.endsWith(".ended.json")) continue;
		try {
			const b = JSON.parse(fs.readFileSync(path.join(store, "bindings", file), "utf8")) as { carrier?: string; root?: string; handle?: string };
			if (b.carrier === "mailbox" && b.handle === handle && b.root && fs.existsSync(b.root) && realPath(b.root) === want) return name;
		} catch {
			// An unreadable binding serves nothing.
		}
	}
	return "";
}

// openRemoteDialog writes a request with no options, so Buzz shows the prompt
// and says to answer in the terminal.
function openRemoteDialog(identity: AmqIdentity, p: Question, session: string): void {
	const store = remoteStore();
	const name = remoteBinding(store, identity);
	if (!name) return;
	const dir = path.join(store, "dialogs", name);
	const id = `d-${randomUUID().replace(/-/g, "")}`;
	const text = `${p.title || "a prompt"} (${p.kind})`;
	const request = { id, harness: "pi", session, tool: "", text, options: [], opened_at: new Date().toISOString(), pid: process.pid, ...(p.event === WAKE_DIALOG_TRUST ? { kind: "permission" } : {}) };
	try {
		for (const sub of ["requests", "answers", "resolved"]) fs.mkdirSync(path.join(dir, sub), { recursive: true, mode: 0o700 });
		const temp = path.join(dir, "requests", `.${id}.tmp-${randomUUID()}`);
		fs.writeFileSync(temp, JSON.stringify(request), { flag: "wx", mode: 0o600 });
		fs.renameSync(temp, path.join(dir, "requests", `${id}.json`));
		p.remote = { dir, id };
	} catch {
		// A dialog that cannot be shown leaves the prompt to the terminal.
	}
}

// closeRemoteDialog records that the terminal answered. The record is linked
// into place whole and never replaces an earlier resolution.
function closeRemoteDialog(p: Question): void {
	const open = p.remote;
	p.remote = null;
	if (!open) return;
	try {
		claimResolved(open.dir, open.id, { id: open.id, outcome: "terminal", by: "terminal", at: new Date().toISOString() });
	} catch {
		// The store is gone.
	}
}

// claimResolved writes resolved/<id>.json whole by a hard link, so the first
// writer wins. It returns false when the dialog was resolved first and
// throws on any other failure.
function claimResolved(dir: string, id: string, rec: Record<string, string>): boolean {
	const sub = path.join(dir, "resolved");
	const temp = writeTemp(sub, JSON.stringify(rec));
	try {
		fs.linkSync(temp, path.join(sub, `${id}.json`));
		syncDir(sub);
		return true;
	} catch (err) {
		if ((err as NodeJS.ErrnoException).code === "EEXIST") return false;
		throw err;
	} finally {
		fs.rmSync(temp, { force: true });
	}
}

// An extension's own dialog. Its option values are their numbers; the text
// is bounded so the request stays readable by the Go reader's size bound.
type DialogOption = { n: number; label: string; value: string; deny?: boolean };
const MAX_DIALOG_POLL_MS = 2000;
const MAX_DIALOG_TEXT = 64 * 1024;

// openOwnDialog writes a request with d's options for the mailbox binding
// that serves this pi. It returns null when no binding does.
function openOwnDialog(identity: AmqIdentity | undefined, d: AmqDialog, session: string, promptId = "", requestKind = ""): { dir: string; id: string; options: DialogOption[]; openedAt: string } | null {
	const store = remoteStore();
	const name = remoteBinding(store, identity);
	if (!name) return null;
	const dir = path.join(store, "dialogs", name);
	const id = `d-${randomUUID().replace(/-/g, "")}`;
	const options: DialogOption[] = d.options.map((o, i) => ({ n: i + 1, label: o.label, value: String(i + 1), ...(o.deny ? { deny: true } : {}) }));
	const text = truncateUtf8(d.body ? `${d.title}\n${d.body}` : d.title, MAX_DIALOG_TEXT);
	const openedAt = new Date().toISOString();
	const request = { id, ...(promptId ? { prompt_id: promptId } : {}), harness: "pi", session, tool: "", text, options, opened_at: openedAt, pid: process.pid, ...(requestKind ? { kind: requestKind } : {}) };
	for (const sub of ["requests", "answers", "resolved"]) fs.mkdirSync(path.join(dir, sub), { recursive: true, mode: 0o700 });
	const temp = writeTemp(path.join(dir, "requests"), JSON.stringify(request));
	try {
		fs.renameSync(temp, path.join(dir, "requests", `${id}.json`));
	} catch (err) {
		fs.rmSync(temp, { force: true });
		throw err;
	}
	syncDir(path.join(dir, "requests"));
	return { dir, id, options, openedAt };
}

// readDialogFile reads <dir>/<sub>/<id>.json; null when it is absent or not
// readable yet, so the next poll reads it again.
function readDialogFile(dir: string, sub: string, id: string): Record<string, unknown> | null {
	try {
		const v = JSON.parse(fs.readFileSync(path.join(dir, sub, `${id}.json`), "utf8")) as unknown;
		return v && typeof v === "object" ? (v as Record<string, unknown>) : null;
	} catch {
		return null;
	}
}

// winnerOf is the answer of a dialog that is resolved: the owner's option
// when Buzz resolved it, else undefined (the terminal, or expiry).
function winnerOf(dir: string, id: string, options: DialogOption[]): AmqDialogAnswer | undefined {
	if (readDialogFile(dir, "resolved", id)?.by !== "buzz") return undefined;
	const n = readDialogFile(dir, "answers", id)?.option;
	const opt = options.find((o) => o.n === n);
	return opt ? { by: "buzz", index: opt.n - 1 } : undefined;
}

function notify(ctx: ExtensionContext, message: string, level: "info" | "warning" = "info"): void {
	try {
		ctx.ui.notify(message, level);
	} catch {
		console.error(message);
	}
}
