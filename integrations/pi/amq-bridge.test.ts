import assert from "node:assert/strict";
import childProcess, { execFile as realExecFile } from "node:child_process";
import { EventEmitter } from "node:events";
import * as fs from "node:fs";
import nodeFs from "node:fs";
import { registerHooks, syncBuiltinESMExports } from "node:module";
import * as os from "node:os";
import * as path from "node:path";
import { mock, test } from "node:test";
import amqPiBridge, { type AmqBridgeOptions, type AmqOutcome, type AmqRequest, DOORBELL_LINE, URGENT_STEER_LINE, registerAmqBridge } from "./amq-bridge.ts";

// Pi can run without the TUI package, but approval layout tests need it.
try {
	import.meta.resolve("@earendil-works/pi-tui");
} catch (cause) {
	throw new Error("Pi approval tests require @earendil-works/pi-tui. Run npm ci --legacy-peer-deps --ignore-scripts from the repository root.", { cause });
}

// tokenGate, when set, holds the start token until it resolves.
let tokenGate: Promise<void> | null = null;
// spawnFails, when set, answers as Bun does when amq is not on the PATH: an
// error event and a stdout without unref.
let spawnFails = false;
let tokenKills = 0;
mock.method(childProcess, "spawn", (command: string, args: string[], options: { stdio?: unknown }) => {
	assert.equal(command, "amq");
	assert.deepEqual(args, ["coop", "parent-start", "--json"]);
	assert.deepEqual(options.stdio, ["ignore", "pipe", "ignore"]);
	const child = Object.assign(new EventEmitter(), { stdout: Object.assign(new EventEmitter(), spawnFails ? {} : { unref() {} }), kill() { tokenKills++; }, unref() {} });
	if (spawnFails) {
		queueMicrotask(() => child.emit("error", Object.assign(new Error("spawn amq ENOENT"), { code: "ENOENT" })));
		return child as unknown as childProcess.ChildProcess;
	}
	void (tokenGate ?? Promise.resolve()).then(() => {
		child.stdout.emit("data", Buffer.from(JSON.stringify("12345.000000000")));
		child.emit("close", 0);
	});
	return child as unknown as childProcess.ChildProcess;
});

type ActionGateFixture = {
	calls: { args: string[]; options: Record<string, unknown>; body: string }[];
	reply: unknown;
	error?: Error;
	defer?: Promise<void>;
};
const actionGateFixtures = new Map<string, ActionGateFixture>();
type CaptureFixture = {
	calls: { args: string[]; options: Record<string, unknown> }[];
	words: string[];
	consent: boolean;
	result?: string;
	error?: Error;
	kills: number;
	ready?: () => void;
	delayReady?: boolean;
	readyDelivered?: () => void;
	fragmentReady?: boolean;
	readyPrefix?: () => void;
	finishReady?: () => void;
};
const captureFixtures = new Map<string, CaptureFixture>();
const captureHelper = path.join(import.meta.dirname, "amq-remote");
mock.method(childProcess, "execFile", (
	command: string,
	args: string[],
	options: { cwd?: string },
	callback: (error: Error | null, stdout: string, stderr: string) => void,
) => {
	if (command === captureHelper && args[0] === "pi" && args[1] === "prompt-hook") {
		const input = captureFixtures.get(args[args.indexOf("--session") + 1] ?? "");
		if (!input) throw new Error("unexpected owner-input capture endpoint");
		input.calls.push({ args: [...args], options });
		const listeners = new Map<string, (chunk: Buffer) => void>();
		const emit = (line: string) => listeners.get("data")?.(Buffer.from(`${line}\n`));
		const emitChunk = (chunk: string) => listeners.get("data")?.(Buffer.from(chunk));
		const finish = (error: Error | null = null) => callback(error, error ? "" : input.consent ? `ready\n${input.result ?? "saved"}\n` : "refused\n", "");
		const child = {
			on() { return this; },
			kill() { input.kills += 1; },
			stdin: {
				on() { return this; },
				end(body: string) {
					input.words.push(body);
					queueMicrotask(() => {
						if (!input.error) {
							const result = input.result ?? "saved";
							emitChunk(result.slice(0, 2));
							queueMicrotask(() => { emitChunk(result.slice(2) + "\n"); finish(input.error); });
						} else finish(input.error);
					});
				},
			},
			stdout: { on(name: string, listener: (chunk: Buffer) => void) { listeners.set(name, listener); return this; } },
			unref() {},
		} as unknown as childProcess.ChildProcess;
		let signaled = false;
		const signalReady = () => {
			if (signaled) return;
			signaled = true;
			if (!input.consent) return void queueMicrotask(() => {
				emitChunk("ref");
				queueMicrotask(() => { emitChunk("used\n"); finish(); });
			});
			if (input.fragmentReady) {
				emitChunk("re");
				input.readyPrefix?.();
				input.finishReady = () => queueMicrotask(() => emitChunk("ady\n"));
				return;
			}
			emit("ready");
		};
		input.ready = () => queueMicrotask(() => {
			signalReady();
			input.readyDelivered?.();
		});
		queueMicrotask(() => { if (input.consent && !input.delayReady) signalReady(); });
		return child;
	}
	assert.equal(command, "amq");
	assert.deepEqual(args.slice(0, 4), ["--no-update-check", "gate", "check", "--json"]);
	const fixture = actionGateFixtures.get(options.cwd ?? "") ?? { calls: [], reply: { decision: "allow" } };
	return {
		stdin: {
			on() { return this; },
			end(body: string) {
				fixture.calls.push({ args: [...args], options, body });
				const deliver = () => queueMicrotask(() => callback(fixture.error ?? null, fixture.error ? "" : JSON.stringify(fixture.reply), ""));
				if (fixture.defer) void fixture.defer.then(deliver);
				else deliver();
			},
		},
	} as unknown as childProcess.ChildProcess;
});

// The fixture records policy presence for the preflight check. The mocked
// helper still supplies the decision for the unit under test.
function writeRootGateConfig(root: string, policy?: unknown): void {
	const config: Record<string, unknown> = { schema_version: 1 };
	if (policy !== undefined) config.one_way_actions = policy;
	fs.mkdirSync(path.join(root, "meta"), { mode: 0o700, recursive: true });
	fs.writeFileSync(path.join(root, "meta", "config.json"), JSON.stringify(config), { mode: 0o600 });
}

type Handler = (event: unknown, ctx: unknown) => unknown;

// The goldens under testdata/pi-bridge are the cross-language vector: the Go
// adapter test reads the same bytes with its own readers.
const GOLDEN = path.join(import.meta.dirname, "testdata", "pi-bridge");
const REF = "amqr1_nbxxg5brabygsljraaydambqgaydambngaydambngqydambnhaydambngaydambqgaydambqgayq";
const ORPHAN = "amqr1_nbxxg5brabygsljraaydambqgaydambngaydambngqydambnhaydambngaydambqgaydambqgaza";
const OTHER = "amqr1_nbxxg5brabygsljraaydambqgaydambngaydambngqydambnhaydambngaydambqgaydambqgazq";

// normalize pins the per-run values (pid, clock, generation) so a produced
// record compares byte for byte with its golden.
function normalize(text: string): string {
	return text
		.trim()
		.split("\n")
		.map((line) => {
			const rec = JSON.parse(line);
			if ("pid" in rec) rec.pid = 4242;
			if ("at" in rec) rec.at = "2000-01-01T00:00:00.000Z";
			if ("delivered_at" in rec) rec.delivered_at = "2000-01-01T00:00:00.000Z";
			if ("session_generation" in rec) rec.session_generation = "golden-generation";
			if ("prompt_state_dir" in rec) rec.prompt_state_dir = "/amq/extensions/remote";
			return `${JSON.stringify(rec)}\n`;
		})
		.join("");
}

// aged makes ref's receipt and events older than the bridge's owner
// staleness bound, as an earlier generation's are.
function aged(dir: string, ref: string): void {
	const past = new Date(Date.now() - 120_000);
	for (const rel of [`receipts/${ref}.json`, `events/${ref}.jsonl`]) {
		try {
			fs.utimesSync(path.join(dir, rel), past, past);
		} catch {
			// No such file yet.
		}
	}
}

type BridgeModule = { default: (pi: never) => void; registerAmqBridge: typeof registerAmqBridge };

// freshBridge imports a new instance of the extension module, as pi does on
// every load and reload, so its guard state starts empty. pid, when given,
// is the process id that instance sees at load.
let instances = 0;
async function freshBridge(pid?: number): Promise<BridgeModule> {
	const real = Object.getOwnPropertyDescriptor(process, "pid") as PropertyDescriptor;
	if (pid !== undefined) Object.defineProperty(process, "pid", { ...real, value: pid });
	try {
		return (await import(`./amq-bridge.ts?instance=${++instances}`)) as BridgeModule;
	} finally {
		Object.defineProperty(process, "pid", real);
	}
}

// closeChat makes every read of ctx throw, as pi does once a chat has ended.
// reads names each property that was read since then.
function closeChat(ctx: object): { reads: string[]; reopen: () => void } {
	const open = Object.getOwnPropertyDescriptors(ctx);
	const reads: string[] = [];
	for (const key of Object.keys(open)) {
		Object.defineProperty(ctx, key, { configurable: true, get() { reads.push(key); throw new Error("the chat is closed"); } });
	}
	return { reads, reopen: () => void Object.defineProperties(ctx, open) };
}

type Tool = { name: string; sourceInfo?: { source: string; path: string } };
const builtinTool = (name: string): Tool => ({ name, sourceInfo: { source: "builtin", path: `builtin:${name}` } });

// harness runs the extension against a fake ExtensionAPI and a real bridge
// directory under a temporary AM_ROOT. host, when given, embeds the bridge
// as a host application does, with no AM_ROOT or AM_ME set. shared, when
// given, is another harness's root, which that harness removes. mod, when
// given, is the module instance to load instead of the shared one.
function harness(host?: (root: string) => AmqBridgeOptions, shared?: string, mod?: BridgeModule) {
	const root = shared ?? fs.mkdtempSync(path.join(os.tmpdir(), "amq-pi-bridge-"));
	const pinNames = ["AM_ROOT", "AM_ME", "AM_SESSION", "AM_BASE_ROOT", "AM_ROOT_ID", "AM_BASE_ROOT_ID"];
	const priorPins = new Map(pinNames.map((name) => [name, process.env[name]]));
	for (const name of pinNames) delete process.env[name];
	process.env.AM_ROOT = root;
	process.env.AM_ME = "pi-seat";
	if (host) {
		delete process.env.AM_ROOT;
		delete process.env.AM_ME;
	}
	const handlers = new Map<string, Handler[]>();
	const sent: { content: unknown; options: unknown }[] = [];
	// customSent records pi.sendMessage calls: the wake doorbell's visible
	// custom messages, which never touch sendUserMessage.
	const customSent: { content: unknown; options: unknown }[] = [];
	const execCalls: { command: string; args: string[]; options: unknown }[] = [];
	const state = { idle: true, pending: false, idleChecks: 0, aborts: 0, lookups: 0, throwSend: false, editor: "", shutdowns: 0, exec: async () => ({ code: 0, stdout: "", stderr: "" }) };
	const notices: string[] = [];
	// armedAtSend records, for each sendUserMessage, whether a guard file of
	// this process existed at that moment.
	const armedAtSend: boolean[] = [];
	const tools: Tool[] = ["read", "bash", "edit", "write", "grep", "find", "ls"].map(builtinTool);
	const dialogs: { title: string; placeholder: string | undefined }[] = [];
	const confirmations: { title: string; message: string }[] = [];
	const gate: ActionGateFixture = { calls: [], reply: { decision: "allow" } };
	actionGateFixtures.set(root, gate);
	const guards = () => {
		try {
			return fs.readdirSync(dir).filter((n) => n.startsWith("granted-guard."));
		} catch {
			return [];
		}
	};
	const pi = {
		on(name: string, h: Handler) {
			handlers.set(name, [...(handlers.get(name) ?? []), h]);
			return () => {};
		},
		sendUserMessage(content: unknown, options: unknown) {
			armedAtSend.push(guards().length > 0);
			if (state.throwSend) throw new Error("not delivered");
			sent.push({ content, options });
		},
		sendMessage(content: unknown, options: unknown) {
			if (state.throwSend) throw new Error("not delivered");
			customSent.push({ content, options });
		},
		async exec(command: string, args: string[], options: unknown) {
			execCalls.push({ command, args, options });
			return state.exec();
		},
		getAllTools() {
			state.lookups++;
			return tools;
		},
	};
	// answer is what the person types in a dialog, undefined for Escape;
	// input resolves undefined for an aborted signal, as pi's TUI does. The
	// fake has no select, so a guard that opens one fails.
	let answer: (title: string) => string | undefined | Promise<string | undefined> = () => undefined;
	const ctx = {
		mode: "tui",
		cwd: root,
		hasUI: true,
		model: { provider: "test", id: "model" } as { provider: string; id: string } | undefined,
		signal: undefined as AbortSignal | undefined,
		ui: {
			notify(message: string) {
				notices.push(message);
			},
			async input(title: string, placeholder?: string, opts?: { signal?: AbortSignal }) {
				dialogs.push({ title, placeholder });
				if (opts?.signal?.aborted) return undefined;
				return answer(title);
			},
			async confirm(title: string, message: string) {
				confirmations.push({ title, message });
				return (await answer(title))?.toLowerCase() === "yes";
			},
			getEditorText: () => state.editor,
		},
		shutdown: () => { state.shutdowns++; },
		isIdle: () => {
			state.idleChecks++;
			return state.idle;
		},
		hasPendingMessages: () => state.pending,
		abort: () => {
			state.aborts++;
		},
		sessionManager: { getSessionId: () => "pi-session-1" },
	};
	const dir = path.join(root, "agents", "pi-seat", "extensions", "pi-bridge");
	const register = mod?.registerAmqBridge ?? registerAmqBridge;
	const bridge = host ? register(pi as never, host(root)) : undefined;
	if (!host) (mod?.default ?? amqPiBridge)(pi as never);
	const waitFor = async (cond: () => boolean) => {
		for (let i = 0; i < 100 && !cond(); i++) await new Promise((r) => setTimeout(r, 20));
	};
	const emit = async (name: string, event: object = {}, eventCtx: object = ctx) => {
		for (const h of handlers.get(name) ?? []) await h({ type: name, ...event }, eventCtx);
	};
	return {
		root,
		dir,
		bridge,
		gate,
		confirmations,
		sent,
		customSent,
		execCalls,
		state,
		notices,
		emit,
		ctx,
		tools,
		dialogs,
		armedAtSend,
		guards,
		set answer(fn: (title: string) => string | undefined | Promise<string | undefined>) {
			answer = fn;
		},
		// tool raises pi's tool_call for one call and returns the first
		// block, as pi does, or undefined when every handler let it run.
		async tool(toolName: string, input: unknown, extra: object = {}) {
			for (const h of handlers.get("tool_call") ?? []) {
				const r = (await h({ type: "tool_call", toolCallId: "call-1", toolName, input, ...extra }, ctx)) as { block?: boolean } | undefined;
				if (r?.block) return r;
			}
			return undefined;
		},
		start: () => emit("session_start", { reason: "startup" }),
		generation: () => JSON.parse(fs.readFileSync(path.join(dir, "bridge.liveness"), "utf8")).session_generation as string,
		publish(ref: string, text: string, epochHint: string, fields: Record<string, unknown> = { bridge_revision: 3 }) {
			const request = {
				ref,
				text,
				deliver_as: "followUp",
				not_after: new Date(Date.now() + 60_000).toISOString(),
				epoch_hint: epochHint,
				created_at: new Date().toISOString(),
				...fields,
			};
			this.write(ref, request);
		},
		write(ref: string, request: object) {
			const tmp = path.join(dir, "requests", ".publish-test");
			fs.writeFileSync(tmp, JSON.stringify(request));
			fs.renameSync(tmp, path.join(dir, "requests", `${ref}.json`));
		},
		cancel(ref: string, fields: Record<string, unknown> = {}) {
			const cancels = path.join(dir, "cancels");
			fs.mkdirSync(cancels, { recursive: true });
			const tmp = path.join(cancels, ".publish-test");
			fs.writeFileSync(tmp, JSON.stringify({ protocol: "amq:pi-bridge:v1", ref, at: new Date().toISOString(), ...fields }));
			fs.renameSync(tmp, path.join(cancels, `${ref}.json`));
		},
		events(ref: string): Record<string, string>[] {
			let data: string;
			try {
				data = fs.readFileSync(path.join(dir, "events", `${ref}.jsonl`), "utf8");
			} catch {
				return [];
			}
			return data
				.split("\n")
				.filter((l) => l)
				.map((l) => JSON.parse(l));
		},
		hasReceipt: (ref: string) => fs.existsSync(path.join(dir, "receipts", `${ref}.json`)),
		waitFor,
		// activity reads the activity records once until accepts them: a pi
		// handler only queues its record for the bridge's writer.
		async activity(until: (rows: Record<string, string>[]) => boolean): Promise<Record<string, string>[]> {
			const read = () => {
				let data = "";
				try {
					data = fs.readFileSync(path.join(dir, "activity", "pi-session-1.jsonl"), "utf8");
				} catch {
					// Not written yet.
				}
				return data.split("\n").flatMap((l) => {
					try {
						return [JSON.parse(l)];
					} catch {
						return [];
					}
				});
			};
			await waitFor(() => until(read()));
			return read();
		},
		async done() {
			await emit("session_shutdown", { reason: "quit" });
			if (actionGateFixtures.get(root) === gate) actionGateFixtures.delete(root);
			for (const name of pinNames) {
				const previous = priorPins.get(name);
				if (previous === undefined) delete process.env[name];
				else process.env[name] = previous;
			}
			if (!shared) fs.rmSync(root, { recursive: true, force: true });
		},
	};
}

const userMessage = (text: string) => ({ message: { role: "user", content: [{ type: "text", text }] } });
const assistantMessage = (text: string) => ({ message: { role: "assistant", content: [{ type: "text", text }], stopReason: "stop" } });
const toolUseMessage = (text: string) => ({
	message: {
		role: "assistant",
		content: [
			{ type: "text", text },
			{ type: "toolCall", id: "call-1", name: "read", arguments: { path: "." } },
		],
		stopReason: "toolUse",
	},
});

test("a cancel for a request that has not run refuses it cancelled and it never runs", async () => {
	const h = harness();
	fs.mkdirSync(path.join(h.dir, "requests"), { recursive: true });
	h.write(REF, { ref: REF, text: "remote task", deliver_as: "followUp", not_after: new Date(Date.now() + 60_000).toISOString(), epoch_hint: "x", bridge_revision: 5 });
	h.cancel(REF);
	await h.start();
	try {
		await h.waitFor(() => h.events(REF).length > 0);
		assert.deepEqual(h.sent, []);
		assert.equal(h.hasReceipt(REF), false);
		assert.deepEqual(
			h.events(REF).map((e) => [e.event, e.reason]),
			[["refused", "cancelled"]],
		);
	} finally {
		await h.done();
	}
});

test("a cancel for the request in flight aborts it and its terminal event is cancelled", async () => {
	const h = harness();
	await h.start();
	try {
		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => h.sent.length === 1);
		await h.emit("message_start", userMessage("remote task"));
		h.cancel(REF);
		await h.waitFor(() => h.state.aborts > 0);
		assert.equal(h.state.aborts, 1);
		await h.emit("agent_before_settle", { outcome: "aborted" });
		await h.emit("agent_settled", { aborted: true });
		assert.deepEqual(
			h.events(REF).map((e) => e.event),
			["started", "cancelled"],
		);
	} finally {
		await h.done();
	}
});

// agent-message-queue-kj9z: Pi 1.5.2 skipped agent_before_settle on Escape.
test("a remote request interrupted at the terminal ends cancelled", async () => {
	const h = harness();
	await h.start();
	try {
		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => h.sent.length === 1);
		await h.emit("message_start", userMessage("remote task"));
		await h.emit("agent_end", { messages: [] });
		await h.emit("agent_settled", { aborted: true });
		assert.deepEqual(
			h.events(REF).map((e) => e.event),
			["started", "cancelled"],
		);
	} finally {
		await h.done();
	}
});

test("a cancel for a request that already ended does nothing", async () => {
	const h = harness();
	await h.start();
	try {
		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => h.sent.length === 1);
		await h.emit("message_start", userMessage("remote task"));
		await h.emit("message_end", assistantMessage("done"));
		await h.emit("agent_before_settle", { outcome: "completed" });
		await h.emit("agent_settled");
		h.cancel(REF);
		await new Promise((r) => setTimeout(r, 600));
		assert.equal(h.state.aborts, 0);
		assert.deepEqual(
			h.events(REF).map((e) => e.event),
			["started", "completed"],
		);
	} finally {
		await h.done();
	}
});

// Bead agent-message-queue-vd4.6: the wake holds its doorbell while a pi
// extension prompt is open, so the marker exists exactly while pi waits.
test("an open extension prompt holds the wake doorbell until it ends", async () => {
	const h = harness();
	await h.start();
	const marker = path.join(h.dir, "..", "..", ".wake.dialog");
	await h.emit("ui_prompt_start", { reason: "ui_prompt", kind: "confirm", title: "Run it?" });
	const opened = JSON.parse(fs.readFileSync(marker, "utf8"));
	assert.equal(opened.event, "ui_prompt");
	assert.equal(opened.harness, "pi");
	assert.equal(opened.kind, "confirm");
	assert.equal(opened.pid, process.pid);
	assert.equal(opened.session_generation, h.generation());
	assert.match(opened.prompt_id, /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/);
	assert.equal(fs.statSync(marker).mode & 0o777, 0o600);
	const live = JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8"));
	assert.equal(live.open_prompts, 1);
	await h.emit("ui_prompt_end", { reason: "ui_prompt", kind: "confirm", title: "Run it?" });
	assert.equal(fs.existsSync(marker), false);
	assert.equal(JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8")).open_prompts, 0);
	await h.done();
});

test("an open extension prompt is shown in Buzz as an option-less dialog until it ends", async () => {
	const h = harness();
	const store = fs.mkdtempSync(path.join(os.tmpdir(), "amq-pi-remote-"));
	process.env.AMQ_REMOTE_BINDING = path.join(store, "binding.json");
	fs.mkdirSync(path.join(store, "bindings"), { recursive: true });
	fs.writeFileSync(
		path.join(store, "bindings", "pi-seat.json"),
		JSON.stringify({ carrier: "mailbox", root: process.env.AM_ROOT, handle: "pi-seat", bound_at: "2026-11-02T00:00:00Z" }),
	);
	try {
		await h.start();
		await h.emit("ui_prompt_start", { reason: "ui_prompt", kind: "confirm", title: "Run it?" });
		const dir = path.join(store, "dialogs", "pi-seat");
		const [file] = fs.readdirSync(path.join(dir, "requests")).filter((f) => f.endsWith(".json"));
		const request = JSON.parse(fs.readFileSync(path.join(dir, "requests", file), "utf8"));
		assert.equal(request.harness, "pi");
		assert.equal(request.kind, undefined);
		assert.deepEqual(request.options, []);
		assert.equal(request.text, "Run it? (confirm)");
		assert.equal(fs.existsSync(path.join(dir, "resolved", file)), false);
		await h.emit("ui_prompt_end", { reason: "ui_prompt", kind: "confirm", title: "Run it?" });
		const resolved = JSON.parse(fs.readFileSync(path.join(dir, "resolved", file), "utf8"));
		assert.equal(resolved.id, request.id);
		assert.equal(resolved.by, "terminal");
	} finally {
		delete process.env.AMQ_REMOTE_BINDING;
	}
	await h.done();
});

// remoteStore points the dialog store at a temporary directory with a
// mailbox binding for root's pi-seat; done removes it.
function remoteStore(root: string): { dialogs: string; done: () => void } {
	const store = fs.mkdtempSync(path.join(os.tmpdir(), "amq-pi-remote-"));
	process.env.AMQ_REMOTE_BINDING = path.join(store, "binding.json");
	fs.mkdirSync(path.join(store, "bindings"), { recursive: true });
	fs.writeFileSync(path.join(store, "bindings", "pi-seat.json"), JSON.stringify({ carrier: "mailbox", root, handle: "pi-seat", bound_at: "2026-11-02T00:00:00Z" }));
	return {
		dialogs: path.join(store, "dialogs", "pi-seat"),
		done: () => {
			delete process.env.AMQ_REMOTE_BINDING;
			fs.rmSync(store, { recursive: true, force: true });
		},
	};
}

const hostIdentity = (root: string): AmqBridgeOptions => ({ identity: () => ({ root, handle: "pi-seat" }) });

test("an extension's own dialog takes the owner's Buzz answer", async () => {
	const h = harness(hostIdentity);
	const store = remoteStore(h.root);
	try {
		await h.start();
		const answer = h.bridge!.openDialog({ title: "Deploy?", body: "to prod", options: [{ label: "Yes" }, { label: "No", deny: true }] });
		const [file] = fs.readdirSync(path.join(store.dialogs, "requests")).filter((f) => f.endsWith(".json"));
		const request = JSON.parse(fs.readFileSync(path.join(store.dialogs, "requests", file), "utf8"));
		assert.equal(request.harness, "pi");
		assert.equal(request.kind, undefined);
		assert.equal(request.text, "Deploy?\nto prod");
		assert.deepEqual(request.options, [
			{ n: 1, label: "Yes", value: "1" },
			{ n: 2, label: "No", value: "2", deny: true },
		]);
		// Without explicit same-invocation linkage, an unrelated terminal prompt
		// (e.g. a theme picker opened while Deploy? waits) must never inherit
		// Deploy?'s prompt_id by sole-candidate timing.
		await h.emit("ui_prompt_start", { reason: "ui_prompt", kind: "select", title: "Choose theme" });
		assert.deepEqual(fs.readdirSync(path.join(store.dialogs, "requests")).filter((f) => f.endsWith(".json")), [file]);
		const unlinkedMarker = JSON.parse(fs.readFileSync(path.join(h.root, "agents", "pi-seat", ".wake.dialog"), "utf8"));
		assert.equal(request.prompt_id, undefined);
		assert.match(unlinkedMarker.prompt_id, /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/);
		assert.notEqual(unlinkedMarker.prompt_id, request.prompt_id);
		await h.emit("ui_prompt_end", { reason: "ui_prompt", kind: "select", title: "Choose theme" });
		fs.writeFileSync(path.join(store.dialogs, "answers", file), JSON.stringify({ id: request.id, option: 2, by: "buzz", at: new Date().toISOString() }), { flag: "wx" });
		assert.deepEqual(await answer, { by: "buzz", index: 1 });
		const resolved = JSON.parse(fs.readFileSync(path.join(store.dialogs, "resolved", file), "utf8"));
		assert.equal(resolved.by, "buzz");
		assert.equal(resolved.outcome, "denied");
		assert.equal(resolved.label, "No");

		// Genuine explicit same-invocation linkage: when both openDialog and
		// ui_prompt_start carry the same canonical UUID prompt_id, both files
		// record that prompt_id (distinct from remote request id), whereas an
		// unrelated prompt without that prompt_id gets its own fresh UUID.
		const sharedPromptId = "550e8400-e29b-41d4-a716-446655440000";
		const linkedAbort = new AbortController();
		const linked = h.bridge!.openDialog({
			title: "Deploy?",
			options: [{ label: "Yes" }, { label: "No", deny: true }],
			signal: linkedAbort.signal,
			promptId: sharedPromptId,
		});
		const linkedFile = fs.readdirSync(path.join(store.dialogs, "requests")).find((f) => f.endsWith(".json") && f !== file)!;
		const linkedReq = JSON.parse(fs.readFileSync(path.join(store.dialogs, "requests", linkedFile), "utf8"));
		assert.equal(linkedReq.prompt_id, sharedPromptId);
		assert.notEqual(linkedReq.id, linkedReq.prompt_id);
		await h.emit("ui_prompt_start", { reason: "ui_prompt", kind: "select", title: "Choose theme" });
		const unrelatedMarker = JSON.parse(fs.readFileSync(path.join(h.root, "agents", "pi-seat", ".wake.dialog"), "utf8"));
		assert.notEqual(unrelatedMarker.prompt_id, sharedPromptId);
		await h.emit("ui_prompt_end", { reason: "ui_prompt", kind: "select", title: "Choose theme" });
		await h.emit("ui_prompt_start", { reason: "ui_prompt", kind: "select", title: "Deploy?", prompt_id: sharedPromptId });
		const linkedMarker = JSON.parse(fs.readFileSync(path.join(h.root, "agents", "pi-seat", ".wake.dialog"), "utf8"));
		assert.equal(linkedMarker.prompt_id, sharedPromptId);
		await h.emit("ui_prompt_end", { reason: "ui_prompt", kind: "select", title: "Deploy?" });
		linkedAbort.abort();
		assert.equal(await linked, undefined);
	} finally {
		store.done();
	}
	await h.done();
});

test("an extension's own dialog answered in the terminal closes as terminal", async () => {
	const h = harness(hostIdentity);
	const store = remoteStore(h.root);
	try {
		await h.start();
		const terminal = new AbortController();
		const answer = h.bridge!.openDialog({ title: "Deploy?", options: [{ label: "Yes" }], signal: terminal.signal });
		const [file] = fs.readdirSync(path.join(store.dialogs, "requests")).filter((f) => f.endsWith(".json"));
		terminal.abort();
		assert.equal(await answer, undefined);
		const resolved = JSON.parse(fs.readFileSync(path.join(store.dialogs, "resolved", file), "utf8"));
		assert.equal(resolved.by, "terminal");
		assert.equal(resolved.outcome, "terminal");
	} finally {
		store.done();
	}
	await h.done();
});

// Each step names a chat, what pi reports for it, and after the colon every
// question that is still on pi's screen, the newest last. The marker must hold
// the newest one, and each open question has its own remote dialog. B is the
// next chat, or a second live one that waits because A serves; it runs another
// instance of the module, as after /reload. The orders come from #1199 (one
// chat) and from the reviews and live runs of agent-message-queue-clc3 and
// -wvaw (two chats). pi awaits every extension's handlers, so it can report a
// start or an end late, also after the chat closed, and an extension that kept
// ctx.ui can ask after its chat closed.
const promptOrders: Record<string, string[]> = {
	"one prompt ends after the next one started": ["A starts:", "A asks confirm: confirm", "A asks select: confirm select", "A answers confirm: select", "A answers select:"],
	"an end comes before its start": ["A starts:", "A answers confirm:", "A asks confirm:", "A asks confirm: confirm", "A answers confirm:"],
	"an end comes before its start while another prompt is open": ["A starts:", "A asks select: select", "A answers confirm: select", "A asks confirm: select", "A answers select:"],
	"an end comes before its start and the chat closes between them": ["A starts:", "A answers confirm:", "A closes:", "A asks confirm:", "B starts:"],
	"a closed chat's prompt starts and ends while the next chat asks for trust": ["A starts:", "A closes:", "B trust: trust", "A asks confirm: trust confirm", "A answers confirm: trust", "B starts:"],
	"a closed chat's prompt ends while the next chat asks for trust": ["A starts:", "A asks confirm: confirm", "A closes: confirm", "B trust: trust", "A answers confirm: trust", "B starts:"],
	"a closed chat asks while the next one starts, and again later": ["A starts:", "A closes:", "A asks confirm: confirm", "B starts: confirm", "A answers confirm:", "A asks input: input", "A answers input:"],
	"the next chat's prompt ends before the closed chat's": ["A starts:", "A closes:", "B starts:", "A asks confirm: confirm", "B asks select: confirm select", "B answers select: confirm", "A answers confirm:"],
	"pi takes a prompt off the screen with its chat": ["A starts:", "A asks confirm: confirm", "A closes: confirm", "B starts:", "B asks confirm: confirm", "A answers confirm: confirm", "B answers confirm:"],
	"pi quits with prompts of two chats open": ["A starts:", "A closes:", "B starts:", "A asks confirm: confirm", "B asks select: confirm select", "B quits:"],
	"the trust question goes to another load of the extension than the chat": ["B trust: trust", "A starts:", "A asks confirm: confirm", "A answers confirm:"],
	"two loads of the extension hear the same questions": ["A trust: trust", "B trust: trust", "A starts:", "A asks confirm: confirm", "B asks confirm: confirm", "A answers confirm: confirm", "B answers confirm:"],
	"a second session of the process waits": ["A starts:", "B starts:", "A asks confirm: confirm", "A answers confirm:"],
	"a second session of the process quits": ["A starts:", "A asks confirm: confirm", "B starts: confirm", "B quits: confirm", "A answers confirm:"],
};
for (const [order, steps] of Object.entries(promptOrders)) {
	test(`the doorbell is held for exactly the questions on the screen: ${order}`, async () => {
		const a = harness();
		const store = remoteStore(a.root);
		const chats = { A: a, B: harness(undefined, a.root, await freshBridge()) };
		const names = (sub: string) => {
			const dir = path.join(store.dialogs, sub);
			return fs.existsSync(dir) ? fs.readdirSync(dir).filter((name) => name.endsWith(".json")) : [];
		};
		const read = (file: string) => (fs.existsSync(file) ? JSON.parse(fs.readFileSync(file, "utf8")) : null);
		let closed: ReturnType<typeof closeChat> | undefined;
		fs.mkdirSync(a.dir, { recursive: true });
		try {
			for (const step of steps) {
				const [doing, open] = step.split(":").map((part) => part.trim());
				const [who, verb, kind] = doing.split(" ");
				const chat = chats[who as "A" | "B"];
				if (verb === "starts") await chat.start();
				else if (verb === "trust") await chat.emit("project_trust", { cwd: "/work" });
				else if (verb === "asks") await chat.emit("ui_prompt_start", { reason: "ui_prompt", kind, title: `${kind}?` });
				else if (verb === "answers") await chat.emit("ui_prompt_end", { reason: "ui_prompt", kind, title: `${kind}?` });
				else await chat.emit("session_shutdown", { reason: verb === "quits" ? "quit" : "new" });
				const questions = open ? open.split(" ") : [];
				const marker = read(path.join(a.root, "agents", "pi-seat", ".wake.dialog"));
				assert.equal(marker?.event === "project_trust" ? "trust" : marker?.kind, questions.at(-1), `marker after "${doing}"`);
				const resolved = names("resolved");
				const remote = names("requests").filter((name) => !resolved.includes(name)).map((name) => read(path.join(store.dialogs, "requests", name)).text);
				assert.deepEqual(remote.sort(), questions.map((q) => (q === "trust" ? "Trust project folder? (select)" : `${q}? (${q})`)).sort(), `remote dialogs after "${doing}"`);
				const live = read(path.join(a.dir, "bridge.liveness"));
				if (live?.live) assert.deepEqual([live.open_prompts, marker?.session_generation ?? live.session_generation], [questions.length, live.session_generation]);
				if (verb === "closes") closed = closeChat(chat.ctx);
			}
		} finally {
			closed?.reopen();
			await chats.B.done();
			store.done();
			await a.done();
		}
	});
}

// Regression for agent-message-queue-glem4: a closed chat must not stay
// reachable through the process-global prompt map, and its late shutdown must
// not remove the entry installed by a newer chat for the same mailbox.
test("session shutdown releases only its own prompt chat", async () => {
	const h = harness();
	const key = path.join(h.root, "agents", "pi-seat");
	type HeldPrompts = { chat: { ctx: object; draw: () => void; manager?: object } | null };
	await h.start();
	const all = (globalThis as { [k: symbol]: Map<string, HeldPrompts> | undefined })[Symbol.for("amq.pi-bridge.prompts.v1")];
	assert.ok(all);
	const held = all.get(key);
	assert.ok(held);
	try {
		assert.equal(held.chat?.ctx, h.ctx);
		// The host facade wraps every event in a fresh context proxy. The
		// underlying session manager, not the wrapper, identifies the chat.
		await h.emit("session_shutdown", { reason: "new" }, { ...h.ctx });
		assert.equal(held.chat, null);

		await h.start();
		const newerManager = {};
		const newer = { ctx: { ...h.ctx, sessionManager: newerManager }, draw: () => {}, manager: newerManager };
		held.chat = newer;
		await h.emit("session_shutdown", { reason: "new" }, { ...h.ctx });
		assert.equal(held.chat, newer);
	} finally {
		held.chat = null;
		await h.done();
	}
});

// Review of agent-message-queue-wvaw: pi quit while a second session of its
// process had a question open. Only the exit of the process ends that question.
test("a question that is open when the process exits leaves no hold and no remote dialog", () => {
	const root = fs.mkdtempSync(path.join(os.tmpdir(), "amq-pi-bridge-"));
	const store = remoteStore(root);
	const marker = path.join(root, "agents", "pi-seat", ".wake.dialog");
	fs.mkdirSync(path.dirname(marker), { recursive: true });
	const script = `
		const { default: bridge } = await import(${JSON.stringify(new URL("./amq-bridge.ts", import.meta.url).href)});
		const on = {};
		bridge(new Proxy({}, { get: (_, name) => (name === "on" ? (event, handler) => { on[event] = handler; } : () => {}) }));
		on.ui_prompt_start({ kind: "confirm", title: "Deploy?" }, { mode: "tui" });
		console.log((await import("node:fs")).existsSync(${JSON.stringify(marker)}));`;
	try {
		const run = childProcess.spawnSync(process.execPath, ["--input-type=module", "-e", script], { encoding: "utf8", env: { ...process.env, AM_ROOT: root, AM_ME: "pi-seat" } });
		assert.deepEqual([run.status, run.stdout], [0, "true\n"], run.stderr);
		assert.equal(fs.existsSync(marker), false);
		const dialogs = (sub: string) => fs.readdirSync(path.join(store.dialogs, sub));
		assert.equal(dialogs("requests").length, 1);
		assert.deepEqual(dialogs("resolved"), dialogs("requests"));
	} finally {
		store.done();
		fs.rmSync(root, { recursive: true, force: true });
	}
});

// Bead agent-message-queue-vd4.6: pi's own "Trust project folder?" prompt
// opens before the session starts; the marker holds the doorbell until the
// answer lets the session start.
test("the startup trust prompt holds the wake doorbell until the session starts", async () => {
	const h = harness();
	const store = remoteStore(h.root);
	const agent = path.join(h.dir, "..", "..");
	fs.mkdirSync(agent, { recursive: true, mode: 0o700 });
	const marker = path.join(agent, ".wake.dialog");
	try {
		await h.emit("project_trust", { cwd: "/work" });
		assert.equal(JSON.parse(fs.readFileSync(marker, "utf8")).event, "project_trust");
		const requests = path.join(store.dialogs, "requests");
		const [file] = fs.readdirSync(requests).filter((name) => name.endsWith(".json"));
		const request = JSON.parse(fs.readFileSync(path.join(requests, file), "utf8"));
		assert.equal(request.kind, "permission");
		await h.start();
		assert.equal(fs.existsSync(marker), false);
	} finally {
		store.done();
	}
	await h.done();
});

// Review of the restart in place: the live record of pi's own earlier image hid
// the trust prompt of the new image from the wake and from the owner's remote
// dialog. The trust prompt opens before the start token is read.
test("the trust prompt after a restart in place holds the wake doorbell", async () => {
	let release = () => {};
	tokenGate = new Promise((r) => { release = r; });
	const h = harness(undefined, undefined, await freshBridge());
	tokenGate = null;
	const store = remoteStore(h.root);
	const marker = path.join(h.dir, "..", "..", ".wake.dialog");
	fs.mkdirSync(h.dir, { recursive: true, mode: 0o700 });
	fs.writeFileSync(path.join(h.dir, "bridge.liveness"), JSON.stringify({ protocol: "amq:pi-bridge:v1", live: true, at: new Date(performance.timeOrigin - 1000).toISOString(), pid: process.pid, process_start: "12345.000000000", session_generation: "earlier" }));
	try {
		await h.emit("project_trust", { cwd: "/work" });
		assert.equal(fs.existsSync(marker), false, "the record can still be another pi's");
		release();
		await h.waitFor(() => fs.existsSync(marker));
		assert.equal(JSON.parse(fs.readFileSync(marker, "utf8")).event, "project_trust");
		assert.equal(fs.readdirSync(path.join(store.dialogs, "requests")).filter((name) => name.endsWith(".json")).length, 1);
		await h.start();
		assert.equal(fs.existsSync(marker), false);
	} finally {
		release();
		store.done();
		await h.done();
	}
});

// Review of the restart in place: when /new or /reload ended the session before
// the start token was read, the late trust hold stayed and held all mail.
test("a trust prompt that is over when the start token is read holds nothing", async () => {
	let release = () => {};
	tokenGate = new Promise((r) => { release = r; });
	const h = harness(undefined, undefined, await freshBridge());
	tokenGate = null;
	const store = remoteStore(h.root);
	fs.mkdirSync(h.dir, { recursive: true, mode: 0o700 });
	fs.writeFileSync(path.join(h.dir, "bridge.liveness"), JSON.stringify({ protocol: "amq:pi-bridge:v1", live: true, at: new Date(performance.timeOrigin - 1000).toISOString(), pid: process.pid, process_start: "12345.000000000", session_generation: "earlier" }));
	try {
		await h.emit("project_trust", { cwd: "/work" });
		await h.start();
		await h.emit("session_shutdown", { reason: "new" });
		release();
		await new Promise(setImmediate); // the start token is read
		assert.equal(fs.existsSync(path.join(h.dir, "..", "..", ".wake.dialog")), false);
		assert.equal(fs.existsSync(path.join(store.dialogs, "requests")), false, "no remote dialog");
	} finally {
		release();
		store.done();
		await h.done();
	}
});

// Review of the restart in place: a pi built with Bun did not start when amq
// was not on the PATH, because the failed command's stdout has no unref.
test("pi without amq on the PATH starts and publishes no start token", async () => {
	// pi ends on an unhandled rejection.
	const rejections: unknown[] = [];
	const onRejection = (reason: unknown) => void rejections.push(reason);
	process.on("unhandledRejection", onRejection);
	spawnFails = true;
	try {
		const h = harness(undefined, undefined, await freshBridge());
		spawnFails = false;
		await h.start();
		const live = JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8"));
		assert.equal(live.live, true);
		assert.equal(live.process_start, undefined);
		await h.done();
		await new Promise(setImmediate);
		assert.deepEqual(rejections, []);
	} finally {
		spawnFails = false;
		process.off("unhandledRejection", onRejection);
	}
});

// Review of the restart in place: a start token command that hangs stayed as an
// orphan when pi ended first.
test("pi stops a running start token command when it exits", async () => {
	let release = () => {};
	tokenGate = new Promise((r) => { release = r; });
	const before = process.listeners("exit");
	const h = harness(undefined, undefined, await freshBridge());
	tokenGate = null;
	const added = () => process.listeners("exit").filter((listener) => !before.includes(listener));
	try {
		const [stop] = added();
		assert.ok(stop, "no exit listener while the command runs");
		const kills = tokenKills;
		stop(0);
		assert.equal(tokenKills, kills + 1);
		release();
		await h.waitFor(() => added().length === 0);
	} finally {
		release();
		await h.done();
	}
});

// project_trust must not replace a Startup hold and let the wake type.
test("project_trust leaves a Startup hold byte-identical", async () => {
	const h = harness();
	const store = remoteStore(h.root);
	const agent = path.join(h.dir, "..", "..");
	fs.mkdirSync(agent, { recursive: true, mode: 0o700 });
	const marker = path.join(agent, ".wake.dialog");
	const startup = `${JSON.stringify({ schema: 1, event: "Startup", harness: "pi", kind: "trust", opened_at: "2026-12-18T00:00:00Z" })}\n`;
	fs.writeFileSync(marker, startup, { mode: 0o600 });
	try {
		await h.emit("project_trust", { cwd: "/work" });
		assert.equal(fs.readFileSync(marker, "utf8"), startup);
	} finally {
		store.done();
	}
	await h.done();
});

// Bead agent-message-queue-611.60: a relay share pins pi's session id, so the
// reference bridge publishes it in liveness.
test("the liveness record carries pi's session id", async () => {
	const h = harness();
	await h.start();
	const live = JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8"));
	assert.equal(live.session_id, "pi-session-1");
	await h.emit("session_shutdown", { reason: "quit" });
});

test("a request file becomes a pi follow-up with a receipt and a terminal event", async () => {
	const h = harness();
	const produced = (rel: string) => normalize(fs.readFileSync(path.join(h.dir, rel), "utf8"));
	const golden = (rel: string) => fs.readFileSync(path.join(GOLDEN, rel), "utf8");

	// A receipt an earlier generation left without a terminal event.
	fs.mkdirSync(path.join(h.dir, "receipts"), { recursive: true });
	fs.copyFileSync(path.join(GOLDEN, "receipts", `${ORPHAN}.json`), path.join(h.dir, "receipts", `${ORPHAN}.json`));
	aged(h.dir, ORPHAN);

	// The start token is read without blocking when the extension loads.
	await new Promise((r) => setImmediate(r));
	await h.start();
	try {
		// The adapter's request bytes (asserted by the Go golden test),
		// addressed to this run's generation.
		const request = JSON.parse(golden(`requests/${REF}.json`));
		request.epoch_hint = h.generation();
		h.write(REF, request);
		await h.waitFor(() => h.hasReceipt(REF));
		assert.deepEqual(h.sent, [{ content: "summarize the diff", options: { deliverAs: "followUp" } }]);

		const receipt = JSON.parse(fs.readFileSync(path.join(h.dir, "receipts", `${REF}.json`), "utf8"));
		assert.equal(receipt.pid, process.pid);
		assert.ok(receipt.session_generation);
		assert.equal(receipt.session_generation, h.generation());

		await h.emit("message_start", userMessage("summarize the diff"));
		await h.emit("message_end", assistantMessage("two files changed"));
		await h.emit("agent_before_settle", { outcome: "completed" });
		await h.emit("agent_settled");

		for (const rel of [`receipts/${REF}.json`, "bridge.liveness", `events/${REF}.jsonl`, `events/${ORPHAN}.jsonl`]) {
			assert.equal(produced(rel), golden(rel), rel);
		}
	} finally {
		await h.done();
	}
});

test("observed TUI input is observed asynchronously without changing the event", async () => {
	const h = harness();
	const fixture: CaptureFixture = { calls: [], words: [], kills: 0, consent: true, fragmentReady: true };
	const prefix = new Promise<void>((resolve) => { fixture.readyPrefix = resolve; });
	captureFixtures.set("pi-session-1", fixture);
	await h.start();
	try {
		await h.emit("input", { text: "owner instruction", source: "interactive", images: [] });
		await h.emit("input", { text: "extension text", source: "extension", images: [] });
		await prefix;
		assert.deepEqual(fixture.words, [], "the readiness prefix releases no words");
		assert.equal(fixture.calls.length, 1);
		fixture.finishReady?.();
		await h.waitFor(() => fixture.words.length === 1);
		assert.deepEqual(fixture?.words, ["owner instruction"]);
		assert.equal(fixture?.calls.length, 1);
		assert.equal(fixture?.calls[0]?.args.includes("--probe"), false);
		assert.equal(fixture?.calls[0]?.args.includes("--send"), false);
		assert.equal(fixture?.calls[0]?.args[0], "pi");
		assert.equal(fixture?.calls[0]?.options.timeout, 5000);
		assert.equal(fixture?.calls[0]?.options.stdio?.[0], "pipe");
	} finally {
		captureFixtures.delete("pi-session-1");
		await h.done();
	}
});

test("post-submit capture failures report unknown inside the observer", async () => {
	const h = harness();
	await h.start();
	for (const testCase of [
		{ name: "send-child failure", result: "", error: new Error("child lost") },
		{ name: "empty send result", result: "" },
		{ name: "unknown send result", result: "unknown" },
		{ name: "throwing notification", result: "unknown", throwingNotice: true },
	]) {
		const fixture: CaptureFixture = { calls: [], words: [], kills: 0, consent: true, result: testCase.result, error: testCase.error };
		captureFixtures.set("pi-session-1", fixture);
		const notify = testCase.throwingNotice ? mock.method(h.ctx.ui, "notify", () => { throw new Error("UI closed"); }) : undefined;
		const result = await h.emit("input", { text: "private owner words", source: "interactive", images: [] });
		assert.equal(result, undefined, testCase.name);
		await h.waitFor(() => fixture.words.length === 1);
		assert.equal(fixture.calls.length, 1, testCase.name);
		await h.waitFor(() => h.notices.some((message) => message.includes("owner-input capture outcome unknown")) || testCase.throwingNotice);
		if (!testCase.throwingNotice) {
			assert.equal(h.notices.filter((message) => message.includes("owner-input capture outcome unknown")).length, 1, testCase.name);
			h.notices.length = 0;
		}
		assert.ok(!h.notices.some((message) => message.includes("private owner words")), testCase.name);
		notify?.mock.restore();
	}
	captureFixtures.delete("pi-session-1");
	await h.done();
});

test("teardown before delayed consent writes no words to the helper", async () => {
	const h = harness();
	const fixture: CaptureFixture = { calls: [], words: [], kills: 0, consent: true, delayReady: true };
	captureFixtures.set("pi-session-1", fixture);
	// Hold the readiness signal until after the exact bridge generation ends.
	await h.start();
	try {
		await h.emit("input", { text: "private words after shutdown", source: "interactive", images: [] });
		await h.waitFor(() => fixture.calls.length === 1);
		assert.equal(fixture.calls.length, 1);
		await h.done();
		let delivered!: () => void;
		const readyDelivered = new Promise<void>((resolve) => { delivered = resolve; });
		fixture.readyDelivered = delivered;
		fixture.ready?.();
		await readyDelivered;
		assert.deepEqual(fixture.words, []);
		assert.ok(fixture.kills >= 1);
	} finally {
		captureFixtures.delete("pi-session-1");
	}
});

test("refused capture consent never sends words to the helper", async () => {
	const h = harness();
	captureFixtures.set("pi-session-1", { calls: [], words: [], kills: 0, consent: false });
	await h.start();
	try {
		await h.emit("input", { text: "private owner words", source: "interactive", images: [] });
		const fixture = captureFixtures.get("pi-session-1");
		for (let i = 0; i < 20 && fixture?.calls.length === 0; i += 1) await new Promise((resolve) => setTimeout(resolve, 0));
		assert.equal(fixture?.calls.length, 1);
		assert.equal(fixture?.calls[0]?.args.includes("--probe"), false);
		assert.deepEqual(fixture?.words, []);
	} finally {
		captureFixtures.delete("pi-session-1");
		await h.done();
	}
});

for (const mode of ["saved", "refused"] as const) {
	test(`a real helper transcript reports ${mode} without an unknown notice`, async (t) => {
		// Node's real callback carries the complete transcript, including ready.
		const h = harness();
		const dir = path.join(h.dir, "capture-transcript");
		await h.start();
		fs.mkdirSync(dir, { mode: 0o700 });
		const helper = path.join(dir, "helper.cjs");
		fs.writeFileSync(helper, mode === "refused"
			? `process.stdout.write("ref");
setImmediate(() => process.stdout.write("used\\n"));`
			: `let input = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (chunk) => { input += chunk; });
process.stdout.write("re");
setImmediate(() => {
  process.stdout.write("ady\\n");
  process.stdin.on("end", () => {
    if (input !== "owner instruction") process.exitCode = 2;
    process.stdout.write("sa");
    setImmediate(() => process.stdout.write("ved\\n"));
  });
});`);
		let calls = 0;
		let finish: () => void = () => {};
		const completion = new Promise<void>((resolve) => { finish = resolve; });
		t.mock.method(childProcess, "execFile", (
			_command: string,
			_args: string[],
			options: childProcess.ExecFileOptionsWithBufferEncoding,
			callback: (error: Error | null, stdout: Buffer, stderr: Buffer) => void,
		) => {
			calls += 1;
			const child = realExecFile(process.execPath, [helper], options, (error, stdout, stderr) => {
				callback(error, stdout, stderr);
				finish();
			});
			return child;
		});
		try {
			await h.emit("input", { text: "owner instruction", source: "interactive", images: [] });
			await completion;
			assert.equal(calls, 1, "the expected real helper invocation arrived");
			assert.deepEqual(h.notices, []);
		} finally {
			await h.done();
			fs.rmSync(dir, { recursive: true, force: true });
		}
	});
}

test("a non-TUI input surface never invokes the capture helper", async () => {
	const h = harness();
	captureFixtures.set("pi-session-1", { calls: [], words: [], kills: 0, consent: true });
	await h.start();
	try {
		h.ctx.mode = "print";
		h.ctx.hasUI = false;
		await h.emit("input", { text: "not terminal evidence", source: "interactive", images: [] });
		assert.deepEqual(captureFixtures.get("pi-session-1")?.calls, []);
		assert.deepEqual(captureFixtures.get("pi-session-1")?.words, []);
	} finally {
		captureFixtures.delete("pi-session-1");
		await h.done();
	}
});

test("an owner-input observer error leaves input unchanged", async (t) => {
	const h = harness();
	await h.start();
	t.mock.method(childProcess, "execFile", () => { throw new Error("helper unavailable"); });
	try {
		const result = await h.emit("input", { text: "still delivered", source: "interactive", images: [] });
		assert.equal(result, undefined);
		assert.equal(h.sent.length, 0);
	} finally {
		await h.done();
	}
});

// Review of pi bridge ownership: a second pi on one mailbox masked the first request's real result.
test("a second bridge on a live, even stalled, owner's mailbox stays inactive and the request keeps its real outcome", async () => {
	const h1 = harness();
	await h1.start();
	const h2 = harness(undefined, h1.root);
	try {
		const gen = h1.generation();
		h1.publish(REF, "remote task", gen);
		await h1.waitFor(() => h1.hasReceipt(REF));
		await h1.emit("message_start", userMessage("remote task"));
		// A stalled owner (no heartbeat for 10 s) is still the owner.
		const past = new Date(Date.now() - 10_000);
		fs.utimesSync(path.join(h1.dir, "bridge.liveness"), past, past);
		await h2.start();
		assert.equal(h1.generation(), gen);
		assert.equal(h2.notices.length, 1);
		await h1.emit("message_end", assistantMessage("done"));
		await h1.emit("agent_before_settle", { outcome: "completed" });
		await h1.emit("agent_settled");
		assert.deepEqual(h1.events(REF).map((e) => e.event), ["started", "completed"]);
		await h2.done();
		const live = JSON.parse(fs.readFileSync(path.join(h1.dir, "bridge.liveness"), "utf8"));
		assert.deepEqual([live.live, live.session_generation], [true, gen]);
	} finally {
		await h1.done();
	}
});

// Review of pi bridge ownership: a bridge started over another generation's live liveness.
test("a bridge stays inactive while another generation's liveness is live, and takes over a beat after it sees it aged", async () => {
	const h = harness();
	const foreign = JSON.stringify({ protocol: "amq:pi-bridge:v1", live: true, at: new Date().toISOString(), pid: 4242, surface: "tui", session_generation: "other-generation", bridge_revision: 4 });
	fs.mkdirSync(h.dir, { recursive: true });
	fs.writeFileSync(path.join(h.dir, "bridge.liveness"), foreign);
	await h.start();
	try {
		assert.equal(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8"), foreign);
		assert.equal(h.notices.length, 1);
		assert.match(h.notices[0], /pid 4242/);
		// Review of the liveness ruling: a pi restarted within 60 s of a crash stayed inactive all session.
		const past = new Date(Date.now() - 120_000);
		fs.utimesSync(path.join(h.dir, "bridge.liveness"), past, past);
		// Review of sleep safety: a stale live record is not taken on the first beat that sees it.
		await new Promise((r) => setTimeout(r, 2300));
		assert.equal(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8"), foreign);
		for (let i = 0; i < 125 && h.notices.length < 2; i++) await new Promise((r) => setTimeout(r, 20));
		assert.equal(h.notices[1], "amq-bridge now serves Buzz requests.");
		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => h.hasReceipt(REF));
		assert.equal(h.sent.length, 1);
	} finally {
		await h.done();
	}
});

// Field review of a pi that replaced its own process image: the new image took
// its own earlier record for another live pi, so mail waited 60 s behind a false
// notice. Another process with the same pid, as in another container, is still
// a live owner. In a later review, pi blocked its event loop for seconds while
// it opened a long chat, and the finished start token was discarded. In the last
// review, a takeover of an idle pi reported no seat status, so the seat had none
// until its next run.
for (const [name, processStart, taken, blockMs] of [
	["a pi that replaced its own process image takes its mailbox at the next beat", "12345.000000000", true, 0],
	["a pi that opens a long chat after a restart in place takes its mailbox at the next beat", "12345.000000000", true, 1100],
	["a pi stays inactive while another process with its pid serves the mailbox", "99999.000000000", false, 0],
] as const) {
	test(name, async () => {
		// pi starts the session before the start token is read.
		let release = () => {};
		tokenGate = new Promise((r) => { release = r; });
		const previous = process.env.AMQ_SEAT_STATUS;
		process.env.AMQ_SEAT_STATUS = "1";
		const h = harness(undefined, undefined, await freshBridge());
		if (previous === undefined) delete process.env.AMQ_SEAT_STATUS;
		else process.env.AMQ_SEAT_STATUS = previous;
		tokenGate = null;
		const live = path.join(h.dir, "bridge.liveness");
		const earlier = JSON.stringify({ protocol: "amq:pi-bridge:v1", live: true, at: new Date(performance.timeOrigin - 1000).toISOString(), pid: process.pid, process_start: processStart, surface: "tui", session_generation: "earlier", bridge_revision: 13 });
		fs.mkdirSync(h.dir, { recursive: true });
		fs.writeFileSync(live, earlier);
		await h.start();
		// After a block, the event loop runs the timers that expired in it before
		// it sees the output of a finished command.
		setTimeout(release, blockMs);
		if (blockMs) Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, blockMs);
		try {
			for (let i = 0; i < 150 && h.generation() === "earlier" && h.notices.length === 0; i++) await new Promise((r) => setTimeout(r, 20));
			assert.equal(h.generation() !== "earlier", taken);
			assert.equal(h.notices.length, taken ? 0 : 1);
			if (!taken) assert.match(h.notices[0], /another live pi bridge/);
			await new Promise(setImmediate);
			const reported = h.execCalls.map(({ args }) => [args[args.indexOf("--serving-generation") + 1], args.at(-1)]);
			assert.deepEqual(reported, taken ? [[h.generation(), "idle"]] : []);
		} finally {
			await h.done();
		}
	});
}

// Review of the restart in place: a pi that quit before its takeover beat left
// the record of its earlier image live, so the next pi on the mailbox waited for
// a minute behind a false notice.
test("a pi that quits before it takes its mailbox after a restart in place marks it offline", async () => {
	const h = harness(undefined, undefined, await freshBridge());
	const live = path.join(h.dir, "bridge.liveness");
	fs.mkdirSync(h.dir, { recursive: true });
	fs.writeFileSync(live, JSON.stringify({ protocol: "amq:pi-bridge:v1", live: true, at: new Date(performance.timeOrigin - 1000).toISOString(), pid: process.pid, process_start: "12345.000000000", session_generation: "earlier" }));
	try {
		await h.start();
		await new Promise(setImmediate); // the start token is read
		assert.equal(h.generation(), "earlier");
		await h.emit("session_shutdown", { reason: "quit" });
		assert.equal(JSON.parse(fs.readFileSync(live, "utf8")).live, false);
	} finally {
		await h.done();
	}
});

// Review of the restart in place: a second restart before the takeover beat read
// the chat that the host had closed, threw, and left the takeover beat running.
test("a pi that restarts again before it takes its mailbox leaves the record and the closed chat alone", async () => {
	const h = harness(undefined, undefined, await freshBridge());
	const live = path.join(h.dir, "bridge.liveness");
	const earlier = JSON.stringify({ protocol: "amq:pi-bridge:v1", live: true, at: new Date(performance.timeOrigin - 1000).toISOString(), pid: process.pid, process_start: "12345.000000000", session_generation: "earlier" });
	fs.mkdirSync(h.dir, { recursive: true });
	fs.writeFileSync(live, earlier);
	let chat: ReturnType<typeof closeChat> | undefined;
	try {
		await h.start();
		await new Promise(setImmediate); // the start token is read
		chat = closeChat(h.ctx);
		await h.emit("session_shutdown", { reason: "restart" });
		chat.reopen();
		await new Promise((r) => setTimeout(r, 2300)); // more than one beat
		assert.equal(fs.readFileSync(live, "utf8"), earlier);
	} finally {
		chat?.reopen();
		await h.done();
	}
});

// Review of the restart in place: /new or /reload during the takeover's seat
// status command ended pi, because the failed report read the closed chat.
test("a seat status report that fails after its chat ended is dropped, and the next chat reports", async () => {
	const previous = process.env.AMQ_SEAT_STATUS;
	process.env.AMQ_SEAT_STATUS = "1";
	const h = harness(undefined, undefined, await freshBridge());
	fs.mkdirSync(h.dir, { recursive: true });
	fs.writeFileSync(path.join(h.dir, "bridge.liveness"), JSON.stringify({ protocol: "amq:pi-bridge:v1", live: true, at: new Date(performance.timeOrigin - 1000).toISOString(), pid: process.pid, process_start: "12345.000000000", session_generation: "earlier" }));
	let finish = (_: { code: number; stdout: string; stderr: string }) => {};
	h.state.exec = () => new Promise((r) => { finish = r; });
	let chat: ReturnType<typeof closeChat> | undefined;
	try {
		await h.start();
		for (let i = 0; i < 150 && h.execCalls.length === 0; i++) await new Promise((r) => setTimeout(r, 20));
		assert.equal(h.execCalls.length, 1); // the takeover reports idle
		await h.emit("session_shutdown", { reason: "new" });
		chat = closeChat(h.ctx);
		finish({ code: 5, stdout: "", stderr: "refused" });
		await new Promise(setImmediate);
		chat.reopen();
		assert.deepEqual(chat.reads, []);
		h.state.exec = async () => ({ code: 0, stdout: "", stderr: "" });
		await h.start();
		assert.equal(h.execCalls.length, 2);
	} finally {
		chat?.reopen();
		await h.done();
		if (previous === undefined) delete process.env.AMQ_SEAT_STATUS;
		else process.env.AMQ_SEAT_STATUS = previous;
	}
});

// Seen live in the review of the restart in place: /new twice while another
// extension's session_start handler was slow. pi then reported the start of the
// first chat after its end; the bridge waited for the mailbox with the closed
// chat, and pi ended when the mailbox was free.
test("a chat that ended before its start is reported does not wait for the mailbox", async () => {
	const h = harness();
	const live = path.join(h.dir, "bridge.liveness");
	const next = { protocol: "amq:pi-bridge:v1", live: true, at: new Date().toISOString(), pid: process.pid, session_generation: "next-chat" };
	fs.mkdirSync(h.dir, { recursive: true });
	fs.writeFileSync(live, JSON.stringify(next));
	await h.emit("session_shutdown", { reason: "new" });
	const chat = closeChat(h.ctx);
	try {
		await h.start();
		assert.deepEqual(chat.reads.filter((key) => key !== "mode"), []);
		fs.writeFileSync(live, JSON.stringify({ ...next, live: false }));
		await new Promise((r) => setTimeout(r, 2300)); // more than one beat
		assert.equal(h.generation(), "next-chat");
	} finally {
		chat.reopen();
		await h.done();
	}
});

// The same review: between the end of a chat and the moment pi closes it, the
// late start took the mailbox, and the heartbeat then read the closed chat.
test("a bridge whose chat closes without a session_shutdown gives the mailbox back", async () => {
	const h = harness();
	await h.emit("session_shutdown", { reason: "new" });
	await h.start();
	const chat = closeChat(h.ctx);
	const read = () => JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8")).live;
	try {
		assert.equal(read(), true);
		await h.waitFor(() => !read());
		assert.equal(read(), false);
	} finally {
		chat.reopen();
		await h.done();
	}
});

// Review of the late callbacks: the start token was read after a conditional
// shutdown had stopped the bridge, and the record said live again.
test("a start token read after a conditional shutdown leaves the mailbox offline", async () => {
	let release = () => {};
	tokenGate = new Promise((r) => { release = r; });
	const h = harness(undefined, undefined, await freshBridge());
	tokenGate = null;
	try {
		await h.start();
		h.write(REF, {
			protocol: "amq:pi-bridge:v1", ref: REF, kind: "shutdown", bridge_revision: 11,
			session_generation: h.generation(), created_at: new Date().toISOString(),
			not_after: new Date(Date.now() + 60_000).toISOString(),
		});
		await h.waitFor(() => h.state.shutdowns === 1);
		release();
		await new Promise(setImmediate); // the start token is read
		assert.equal(JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8")).live, false);
	} finally {
		release();
		await h.done();
	}
});

// Review of the restart in place: a prompt that started before the takeover beat
// left the bridge without a run, so it refused every doorbell and sent no urgent
// line until that run ended.
test("a pi that takes its mailbox during a run queues the doorbell and sends the urgent line", async () => {
	const previous = process.env.AMQ_SEAT_STATUS;
	process.env.AMQ_SEAT_STATUS = "1";
	let release = () => {};
	tokenGate = new Promise((r) => { release = r; });
	const h = harness(undefined, undefined, await freshBridge());
	tokenGate = null;
	fs.mkdirSync(h.dir, { recursive: true });
	fs.writeFileSync(path.join(h.dir, "bridge.liveness"), JSON.stringify({ protocol: "amq:pi-bridge:v1", live: true, at: new Date(performance.timeOrigin - 1000).toISOString(), pid: process.pid, process_start: "12345.000000000", session_generation: "earlier" }));
	try {
		await h.start();
		await startRun(h);
		release();
		for (let i = 0; i < 150 && h.generation() === "earlier"; i++) await new Promise((r) => setTimeout(r, 20));
		const generation = h.generation();
		assert.notEqual(generation, "earlier");
		doorbell(h, "doorbell-1", { bridge_revision: 9 });
		await h.waitFor(() => doorbellDecision(h, "doorbell-1") !== null);
		assert.equal(doorbellDecision(h, "doorbell-1")?.decision, "claimed");
		publishUrgentSteer(h, "a24a7f55f278dd49", generation);
		await endStep(h);
		assert.deepEqual(urgentLines(h), ["a24a7f55f278dd49"]);
		await h.emit("agent_before_settle", { outcome: "completed" });
		await settleRun(h);
		const run = `${generation.slice(0, 8)}-r1`;
		const rows = await h.activity((all) => all.some((row) => row.kind === "settled"));
		assert.deepEqual(rows.filter((row) => row.kind !== "turn_end").map((row) => [row.kind, row.run, row.status]), [["run_start", run, undefined], ["settled", run, "completed"]]);
		assert.deepEqual(h.execCalls.map((call) => call.args.at(-1)), ["running", "idle"]);
	} finally {
		release();
		await h.done();
		if (previous === undefined) delete process.env.AMQ_SEAT_STATUS;
		else process.env.AMQ_SEAT_STATUS = previous;
	}
});

// Field review of a host that restarts pi in place: a clean shutdown marked the
// mailbox offline, so the wake typed into the restarting terminal, and without
// a shutdown the bridge's timers read the closed chat and threw.
test("the shutdown reason restart leaves the mailbox live and the closed chat unread, quit marks it offline", async () => {
	const h = harness();
	const live = path.join(h.dir, "bridge.liveness");
	await h.start();
	try {
		const generation = h.generation();
		await h.emit("session_shutdown", { reason: "restart" });
		const left = fs.readFileSync(live, "utf8");
		assert.deepEqual([JSON.parse(left).live, JSON.parse(left).session_generation], [true, generation]);
		const chat = closeChat(h.ctx);
		await new Promise((r) => setTimeout(r, 2300)); // more than one beat
		chat.reopen();
		assert.deepEqual(chat.reads, []);
		assert.equal(fs.readFileSync(live, "utf8"), left);
	} finally {
		await h.done();
	}
	const quit = harness();
	await quit.start();
	try {
		await quit.emit("session_shutdown", { reason: "quit" });
		assert.equal(JSON.parse(fs.readFileSync(path.join(quit.dir, "bridge.liveness"), "utf8")).live, false);
	} finally {
		await quit.done();
	}
});

// Review of the liveness ownership: a displaced bridge stayed inactive after the bridge that displaced it left.
test("a displaced bridge waits and serves again once the other bridge leaves", async () => {
	const h = harness();
	await h.start();
	try {
		const live = path.join(h.dir, "bridge.liveness");
		const other = { protocol: "amq:pi-bridge:v1", live: true, at: new Date().toISOString(), pid: 4242, surface: "tui", session_generation: "other-generation", bridge_revision: 4 };
		fs.writeFileSync(live, JSON.stringify(other)); // a bridge that started at the same moment wrote last
		await h.waitFor(() => h.notices.length === 1);
		assert.match(h.notices[0], /no longer serves Buzz requests/);
		fs.writeFileSync(live, JSON.stringify({ ...other, live: false })); // it exits
		for (let i = 0; i < 150 && h.notices.length < 2; i++) await new Promise((r) => setTimeout(r, 20));
		assert.equal(h.notices[1], "amq-bridge now serves Buzz requests.");
		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => h.hasReceipt(REF));
		assert.equal(h.sent.length, 1);
	} finally {
		await h.done();
	}
});

// Review of the restart in place: a displaced bridge that came back during a run
// refused every doorbell until that run ended.
test("a displaced bridge that serves again during a run queues the doorbell and sends the urgent line", async () => {
	const h = harness();
	await h.start();
	try {
		await startRun(h);
		fs.writeFileSync(path.join(h.dir, "bridge.liveness"), JSON.stringify({ protocol: "amq:pi-bridge:v1", live: false, at: new Date().toISOString(), pid: 4242, session_generation: "other-generation" })); // the other bridge left at once
		await h.waitFor(() => h.generation() !== "other-generation");
		doorbell(h, "doorbell-1", { bridge_revision: 9 });
		await h.waitFor(() => doorbellDecision(h, "doorbell-1") !== null);
		assert.equal(doorbellDecision(h, "doorbell-1")?.decision, "claimed");
		publishUrgentSteer(h, "a24a7f55f278dd49", h.generation());
		await endStep(h);
		assert.deepEqual(urgentLines(h), ["a24a7f55f278dd49"]);
	} finally {
		await h.done();
	}
});

// Review of dialog ownership: a pi displaced while its prompt was open left its marker, holding the serving pi's doorbell.
test("a prompt opened while serving closes its marker after the pi is displaced", async () => {
	const h = harness();
	await h.start();
	try {
		const marker = path.join(h.dir, "..", "..", ".wake.dialog");
		await h.emit("ui_prompt_start", { reason: "ui_prompt", kind: "confirm", title: "Run it?" });
		assert.ok(fs.existsSync(marker));
		const other = { protocol: "amq:pi-bridge:v1", live: true, at: new Date().toISOString(), pid: 4242, surface: "tui", session_generation: "other-generation", bridge_revision: 4 };
		fs.writeFileSync(path.join(h.dir, "bridge.liveness"), JSON.stringify(other));
		await h.waitFor(() => h.notices.length === 1);
		assert.match(h.notices[0], /no longer serves Buzz requests/);
		const before = fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8");
		await h.emit("ui_prompt_start", { reason: "ui_prompt", kind: "confirm", title: "Another prompt" });
		assert.equal(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8"), before);
		await h.emit("ui_prompt_end", { reason: "ui_prompt", kind: "confirm", title: "Run it?" });
		await h.emit("ui_prompt_end", { reason: "ui_prompt", kind: "confirm", title: "Another prompt" });
		assert.equal(fs.existsSync(marker), false);
		assert.equal(JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8")).session_generation, "other-generation");
	} finally {
		await h.done();
	}
});

// Review of cl2z: a foreign generation before the next heartbeat must not be overwritten by prompt publication.
test("a prompt opened before displacement is observed preserves the other generation's liveness", async () => {
	const h = harness();
	await h.start();
	try {
		const live = path.join(h.dir, "bridge.liveness");
		const other = { protocol: "amq:pi-bridge:v1", live: true, at: new Date().toISOString(), pid: 4242, surface: "tui", session_generation: "other-generation", bridge_revision: 4 };
		fs.writeFileSync(live, JSON.stringify(other));
		const before = fs.readFileSync(live, "utf8");
		await h.emit("ui_prompt_start", { reason: "ui_prompt", kind: "confirm", title: "Run it?" });
		assert.equal(fs.readFileSync(live, "utf8"), before);
	} finally {
		await h.done();
	}
});

// Review of dialog ownership: a displaced pi's prompt end removed the serving pi's marker that had replaced its own.
test("a displaced pi's prompt end leaves the serving pi's marker that replaced its own", async () => {
	const h = harness();
	await h.start();
	try {
		const marker = path.join(h.dir, "..", "..", ".wake.dialog");
		await h.emit("ui_prompt_start", { reason: "ui_prompt", kind: "confirm", title: "Run it?" });
		const other = { protocol: "amq:pi-bridge:v1", live: true, at: new Date().toISOString(), pid: 4242, surface: "tui", session_generation: "other-generation", bridge_revision: 4 };
		fs.writeFileSync(path.join(h.dir, "bridge.liveness"), JSON.stringify(other));
		await h.waitFor(() => h.notices.length === 1);
		const owners = `${JSON.stringify({ schema: 1, event: "ui_prompt", harness: "pi", kind: "select", opened_at: "2000-01-01T00:00:00Z" })}\n`;
		fs.writeFileSync(marker, owners);
		await h.emit("ui_prompt_end", { reason: "ui_prompt", kind: "confirm", title: "Run it?" });
		assert.equal(fs.readFileSync(marker, "utf8"), owners);
	} finally {
		await h.done();
	}
});

// Review of dialog ownership: a pi that took over during its own open prompt served with no marker, so the doorbell could type into the prompt.
test("a pi that takes over during its own open prompt holds the doorbell for it", async () => {
	const h = harness();
	const live = path.join(h.dir, "bridge.liveness");
	const other = { protocol: "amq:pi-bridge:v1", live: true, at: new Date().toISOString(), pid: 4242, surface: "tui", session_generation: "other-generation", bridge_revision: 4 };
	fs.mkdirSync(h.dir, { recursive: true });
	fs.writeFileSync(live, JSON.stringify(other));
	await h.start();
	try {
		const marker = path.join(h.dir, "..", "..", ".wake.dialog");
		await h.emit("ui_prompt_start", { reason: "ui_prompt", kind: "confirm", title: "Run it?" });
		assert.equal(fs.existsSync(marker), false); // held off: not this pi's doorbell yet
		fs.writeFileSync(live, JSON.stringify({ ...other, live: false })); // the holder exits
		for (let i = 0; i < 150 && h.notices.length < 2; i++) await new Promise((r) => setTimeout(r, 20));
		assert.equal(h.notices[1], "amq-bridge now serves Buzz requests.");
		const restored = JSON.parse(fs.readFileSync(marker, "utf8"));
		assert.equal(restored.kind, "confirm");
		assert.equal(restored.session_generation, h.generation());
		assert.equal(JSON.parse(fs.readFileSync(live, "utf8")).open_prompts, 1);
	} finally {
		await h.done();
	}
});

// Review of pi admission evidence: a short receipt write was published and handed to pi.
test("a receipt cut short by a short write is never published; the retry publishes it whole", async () => {
	const h = harness();
	const realWrite = nodeFs.writeSync;
	let cut = false;
	nodeFs.writeSync = ((fd: number, data: string | Uint8Array, ...rest: unknown[]) => {
		const bytes = typeof data === "string" ? Buffer.from(data) : Buffer.from(data);
		if (!cut && bytes.includes("delivered_at")) {
			cut = true;
			return realWrite(fd, bytes.subarray(0, 8));
		}
		return (realWrite as (...a: unknown[]) => number)(fd, data, ...rest);
	}) as typeof nodeFs.writeSync;
	syncBuiltinESMExports();
	try {
		await h.start();
		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => h.hasReceipt(REF));
		assert.ok(cut);
		assert.equal(JSON.parse(fs.readFileSync(path.join(h.dir, "receipts", `${REF}.json`), "utf8")).ref, REF);
		assert.equal(h.sent.length, 1);
	} finally {
		nodeFs.writeSync = realWrite;
		syncBuiltinESMExports();
		await h.done();
	}
});

// Review of pi admission evidence: a new events file's directory entry was never synced.
test("a line written into an empty events file syncs the events directory", async () => {
	const h = harness();
	const synced = new Set<number>();
	const realFsync = nodeFs.fsyncSync;
	nodeFs.fsyncSync = (fd: number) => {
		const st = fs.fstatSync(fd);
		if (st.isDirectory()) synced.add(st.ino);
		realFsync(fd);
	};
	syncBuiltinESMExports();
	try {
		fs.mkdirSync(path.join(h.dir, "events"), { recursive: true });
		fs.writeFileSync(path.join(h.dir, "events", `${REF}.jsonl`), ""); // its entry may not be durable yet
		await h.start();
		h.state.idle = false;
		h.publish(REF, "remote task", h.generation()); // refused busy: the first line in the empty file
		await h.waitFor(() => h.events(REF).length === 1);
		assert.equal(h.events(REF)[0].reason, "busy");
		assert.ok(synced.has(fs.statSync(path.join(h.dir, "events")).ino));
	} finally {
		nodeFs.fsyncSync = realFsync;
		syncBuiltinESMExports();
		await h.done();
	}
});

// Pro review 2026-09-29 #1: output collected before the request's own
// message_start, and a settle while it had not started, completed the
// request with a local turn's answer.
test("a settle before the request starts does not complete it with local output", async () => {
	const h = harness();
	await h.start();
	try {
		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => h.sent.length === 1);

		await h.emit("message_start", userMessage("local task"));
		await h.emit("message_end", assistantMessage("LOCAL TASK RESULT"));
		await h.emit("agent_before_settle", { outcome: "completed" });
		await h.emit("agent_settled");
		assert.deepEqual(h.events(REF), []);

		await h.emit("message_start", userMessage("remote task"));
		await h.emit("message_end", assistantMessage("REMOTE RESULT"));
		await h.emit("agent_before_settle", { outcome: "completed" });
		await h.emit("agent_settled");
		const events = h.events(REF);
		assert.deepEqual(
			events.map((e) => e.event),
			["started", "completed"],
		);
		assert.equal(events[1].text, "REMOTE RESULT");
	} finally {
		await h.done();
	}
});

// agent-message-queue-yyuq: an idle poll reread every retained request.
// agent-message-queue-3hpg: it also read the liveness record and listed doorbell/.
test("an idle bridge reads and lists nothing, and sees each change at the next poll", async (t) => {
	t.mock.timers.enable({ apis: ["Date", "setInterval"], now: Date.now() });
	const h = harness();
	const past = new Date(Date.now() - 60_000);
	for (const sub of ["requests", "events", "cancels", "doorbell"]) fs.mkdirSync(path.join(h.dir, sub), { recursive: true });
	for (const ref of [OTHER, ORPHAN]) {
		h.write(ref, { ref });
		fs.writeFileSync(path.join(h.dir, "events", `${ref}.jsonl`), '{"event":"completed"}\n');
	}
	// A changed directory is listed again for 2 s; these changed long ago.
	for (const sub of ["requests", "cancels", "doorbell"]) fs.utimesSync(path.join(h.dir, sub), past, past);
	const calls: string[] = [];
	const real = { readFileSync: nodeFs.readFileSync, readdirSync: nodeFs.readdirSync };
	for (const op of ["readFileSync", "readdirSync"] as const) {
		nodeFs[op] = ((file: unknown, ...args: unknown[]) => {
			if (typeof file === "string" && file.startsWith(h.dir)) calls.push(`${op} ${path.relative(h.dir, file)}`);
			return (real[op] as (...args: unknown[]) => unknown)(file, ...args);
		}) as never;
	}
	syncBuiltinESMExports();
	try {
		await h.start();
		assert.ok(calls.includes("readdirSync doorbell"), "the first poll lists");
		calls.length = 0;
		t.mock.timers.tick(5000); // 25 polls and 2 beats
		assert.deepEqual(calls, []);

		doorbell(h, "attempt-idle");
		t.mock.timers.tick(200);
		assert.equal(doorbellDecision(h, "attempt-idle")?.decision, "claimed");
		h.publish(REF, "remote task", h.generation());
		t.mock.timers.tick(200);
		assert.ok(h.hasReceipt(REF));
		h.cancel(REF);
		await h.emit("message_start", userMessage("remote task"));
		t.mock.timers.tick(200);
		assert.equal(h.state.aborts, 1);

		const live = path.join(h.dir, "bridge.liveness");
		fs.writeFileSync(`${live}.tmp`, JSON.stringify({ protocol: "amq:pi-bridge:v1", live: true, pid: 4242, session_generation: "other-generation" }));
		fs.renameSync(`${live}.tmp`, live);
		t.mock.timers.tick(200);
		assert.match(h.notices.at(-1) ?? "", /another pi bridge \(pid 4242\) took over/);
	} finally {
		Object.assign(nodeFs, real);
		syncBuiltinESMExports();
		await h.done();
	}
});

// Pro review 2026-09-29 #2: a request with an empty epoch_hint was a
// wildcard, so a request retained from generation A ran in generation B
// after session_start.
test("a request addressed to an earlier generation, or to none, is refused", async () => {
	const h = harness();
	await h.start();
	try {
		h.publish(REF, "retained task", h.generation());
		h.publish(OTHER, "retained task", "");
		await h.emit("session_start", { reason: "new" }); // generation B scans at once
		assert.deepEqual(h.sent, []);
		for (const ref of [REF, OTHER]) {
			assert.equal(h.hasReceipt(ref), false, ref);
			assert.deepEqual(
				h.events(ref).map((e) => [e.event, e.reason]),
				[["refused", "generation"]],
				ref,
			);
		}
	} finally {
		await h.done();
	}
});

// Pro review 2026-09-29 #3: a failed terminal append was dropped and the
// request cleared, so the stream stayed at started forever; orphan recovery
// appended onto a partial trailing line and recorded failed for an unknown
// outcome.
test("a terminal append is retried until durable, and recovery repairs a partial tail", async () => {
	const h = harness();
	const fragment = `{"protocol":"amq:pi-bridge:v1","ref":"${ORPHAN}","event":"star`;
	fs.mkdirSync(path.join(h.dir, "receipts"), { recursive: true });
	fs.mkdirSync(path.join(h.dir, "events"), { recursive: true });
	fs.copyFileSync(path.join(GOLDEN, "receipts", `${ORPHAN}.json`), path.join(h.dir, "receipts", `${ORPHAN}.json`));
	aged(h.dir, ORPHAN);
	fs.writeFileSync(path.join(h.dir, "events", `${ORPHAN}.jsonl`), fragment);
	aged(h.dir, ORPHAN);

	await h.start();
	try {
		const lines = fs.readFileSync(path.join(h.dir, "events", `${ORPHAN}.jsonl`), "utf8").split("\n");
		assert.equal(lines[0], fragment);
		assert.equal(JSON.parse(lines[1]).event, "uncertain");

		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => h.sent.length === 1);
		const stream = path.join(h.dir, "events", `${REF}.jsonl`);
		fs.mkdirSync(stream); // every append now fails
		await h.emit("message_start", userMessage("remote task"));
		await h.emit("message_end", assistantMessage("DONE"));
		await h.emit("agent_before_settle", { outcome: "completed" });
		await h.emit("agent_settled");

		fs.rmdirSync(stream); // the filesystem recovers
		await h.waitFor(() => h.events(REF).length > 0);
		assert.deepEqual(
			h.events(REF).map((e) => [e.event, e.text]),
			[["completed", "DONE"]],
		);
	} finally {
		await h.done();
	}
});

// Pro review 2026-09-29 #4: with local work running, the bridge claimed a
// receipt and queued the request as a native follow-up instead of refusing
// busy.
test("a request that arrives while pi is busy is refused busy without a receipt", async () => {
	const h = harness();
	await h.start();
	try {
		h.state.idle = false;
		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => h.events(REF).length > 0);
		assert.deepEqual(h.sent, []);
		assert.equal(h.hasReceipt(REF), false);
		assert.deepEqual(
			h.events(REF).map((e) => [e.event, e.reason]),
			[["refused", "busy"]],
		);
	} finally {
		await h.done();
	}
});

// Pro review of #920, 2026-09-29, #3: after the remote request started, a
// local follow-up that started before the session settled supplied the
// completed answer.
test("a later user message ends the request's ownership of output", async () => {
	const h = harness();
	await h.start();
	try {
		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => h.sent.length === 1);

		await h.emit("message_start", userMessage("remote task"));
		await h.emit("message_end", assistantMessage("REMOTE ANSWER"));
		await h.emit("message_start", userMessage("local follow-up"));
		await h.emit("message_end", assistantMessage("LOCAL ANSWER"));
		await h.emit("agent_before_settle", { outcome: "completed" });
		await h.emit("agent_settled");
		assert.deepEqual(
			h.events(REF).map((e) => [e.event, e.text]),
			[
				["started", undefined],
				["completed", "REMOTE ANSWER"],
			],
		);
	} finally {
		await h.done();
	}
});

// Pro review of #920, 2026-09-29, #4: a busy refusal whose append failed
// went back to admission, so once pi was idle the next poll claimed a
// receipt and sent the request.
test("a busy refusal whose append failed is retried, never sent", async () => {
	const h = harness();
	await h.start();
	try {
		const stream = path.join(h.dir, "events", `${REF}.jsonl`);
		fs.mkdirSync(stream); // the refusal append fails
		h.state.idle = false;
		const checks = h.state.idleChecks;
		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => h.state.idleChecks > checks); // the busy refusal was decided
		h.state.idle = true;
		fs.rmdirSync(stream); // the filesystem recovers
		await h.waitFor(() => h.events(REF).length > 0 || h.sent.length > 0);
		assert.deepEqual(h.sent, []);
		assert.equal(h.hasReceipt(REF), false);
		assert.deepEqual(
			h.events(REF).map((e) => [e.event, e.reason]),
			[["refused", "busy"]],
		);
	} finally {
		await h.done();
	}
});

// Pro review of #920, 2026-09-29, #6: one failed receipt read during
// orphan recovery counted as done, so the orphan was never closed in that
// runtime.
test("an orphan receipt whose read failed is recovered on a later poll", async () => {
	const h = harness();
	const receipt = path.join(h.dir, "receipts", `${ORPHAN}.json`);
	fs.mkdirSync(receipt, { recursive: true }); // the first read fails
	await h.start();
	try {
		fs.rmdirSync(receipt);
		fs.copyFileSync(path.join(GOLDEN, "receipts", `${ORPHAN}.json`), receipt); // the filesystem recovers
		aged(h.dir, ORPHAN);
		await h.waitFor(() => h.events(ORPHAN).length > 0);
		assert.deepEqual(
			h.events(ORPHAN).map((e) => e.event),
			["uncertain"],
		);
	} finally {
		await h.done();
	}
});

// Pro review of #923, 2026-09-29, #1: a tool-use preamble followed by local
// steering completed the request with the preamble, and a later error could
// not correct it.
test("a user message during a tool run leaves the request uncertain", async () => {
	const h = harness();
	await h.start();
	try {
		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => h.sent.length === 1);

		await h.emit("message_start", userMessage("remote task"));
		await h.emit("message_end", toolUseMessage("I will inspect the files first"));
		await h.emit("message_start", userMessage("local steering"));
		await h.emit("message_end", { message: { role: "assistant", content: [], stopReason: "error", errorMessage: "boom" } });
		await h.emit("agent_before_settle", { outcome: "error" });
		await h.emit("agent_settled");
		assert.deepEqual(
			h.events(REF).map((e) => e.event),
			["started", "uncertain"],
		);
	} finally {
		await h.done();
	}
});

// Pro review of #923, 2026-09-29, #4: a complete line whose fsync failed
// read as a terminal, so neither the kept refusal nor the orphan closure
// was appended again until durable.
test("a refusal and an orphan closure whose fsync failed are appended again", async () => {
	const h = harness();
	fs.mkdirSync(path.join(h.dir, "receipts"), { recursive: true });
	fs.mkdirSync(path.join(h.dir, "events"), { recursive: true });
	fs.copyFileSync(path.join(GOLDEN, "receipts", `${ORPHAN}.json`), path.join(h.dir, "receipts", `${ORPHAN}.json`));
	aged(h.dir, ORPHAN);
	const failOnce = new Set([`${ORPHAN}.jsonl`, `${REF}.jsonl`].map((n) => path.join(h.dir, "events", n)));
	const realFsync = nodeFs.fsyncSync;
	nodeFs.fsyncSync = (fd: number) => {
		for (const p of failOnce) {
			let same = false;
			try {
				same = fs.statSync(p).ino === fs.fstatSync(fd).ino;
			} catch {
				// Not created yet.
			}
			if (same) {
				failOnce.delete(p);
				throw new Error("injected fsync failure");
			}
		}
		realFsync(fd);
	};
	syncBuiltinESMExports();
	try {
		await h.start(); // the orphan's closing line is written, its fsync fails
		h.state.idle = false;
		h.publish(REF, "remote task", h.generation()); // the busy refusal's fsync fails
		await h.waitFor(() => h.events(REF).length === 2 && h.events(ORPHAN).length === 2);
		assert.deepEqual(h.events(ORPHAN).map((e) => e.event), ["uncertain", "uncertain"]);
		assert.deepEqual(
			h.events(REF).map((e) => [e.event, e.reason]),
			[
				["refused", "busy"],
				["refused", "busy"],
			],
		);
		assert.deepEqual(h.sent, []);
		assert.equal(h.hasReceipt(REF), false);
	} finally {
		nodeFs.fsyncSync = realFsync;
		syncBuiltinESMExports();
		await h.done();
	}
});

// Pro review of #923, 2026-09-29, #2: the extension accepted a request from
// an adapter that predates the revision fence, so an old amq-remote could
// send work into a replacement session. Such a request is refused without a
// receipt or a delivery.
// Pro review of #923 r3, 2026-09-29, #2: an old amq-remote reports the
// revision refusal as uncertain and then native_error, with no upgrade text,
// so the extension itself tells the owner, once per runtime.
test("an old adapter's requests are refused with one upgrade notice in pi", async () => {
	const h = harness();
	await h.start();
	try {
		h.publish(REF, "first", h.generation(), {});
		h.publish(OTHER, "second", h.generation(), {});
		await h.waitFor(() => h.events(REF).length > 0 && h.events(OTHER).length > 0);
		for (const ref of [REF, OTHER]) {
			assert.deepEqual(
				h.events(ref).map((e) => [e.event, e.reason]),
				[["refused", "revision"]],
			);
		}
		assert.deepEqual(h.sent, []);
		assert.equal(h.hasReceipt(REF), false);
		assert.equal(h.hasReceipt(OTHER), false);
		assert.equal(h.notices.length, 1);
		assert.match(h.notices[0], /amq-remote on this machine is older than this pi extension.*restart it/);
	} finally {
		await h.done();
	}
});

// Pre-merge review: truncating the activity file at a run start dropped the
// run before it, whose end the session mirror had not read yet. Field
// profiles of large pi sessions: the synchronous activity append froze typing
// in pi, so handlers now only queue records, and the writer keeps seq order
// across the trim.
test("a run start past the size cap keeps the run before it, in seq order", async () => {
	const h = harness();
	await h.start();
	const file = path.join(h.dir, "activity", "pi-session-1.jsonl");
	const run = async (tools: number) => {
		await h.emit("agent_start");
		const big = "x".repeat(48000);
		for (let i = 0; i < tools; i++) {
			await h.emit("tool_execution_end", { toolCallId: `c${i}`, toolName: "read", result: { content: [{ type: "text", text: big }] }, isError: false });
		}
		await h.emit("message_end", assistantMessage("answer"));
		await h.emit("agent_before_settle", { outcome: "completed" });
		await h.emit("agent_settled", { aborted: false });
	};
	await run(1);
	await run(90);
	await h.emit("agent_start");
	await h.emit("message_end", userMessage("next"));
	assert.equal(fs.existsSync(file) ? fs.statSync(file).size : 0, 0, "a pi handler wrote activity on pi's thread");
	await h.emit("session_shutdown", { reason: "quit" });
	const lines = fs
		.readFileSync(file, "utf8")
		.trim()
		.split("\n")
		.map((l) => JSON.parse(l));
	const kinds = lines.map((l) => l.kind);
	assert.equal(kinds[0], "run_start");
	assert.deepEqual(kinds.slice(-4), ["assistant", "settled", "run_start", "user"]);
	assert.deepEqual(new Set(lines.map((l) => l.run)).size, 2);
	assert.match(lines[0].run, /-r2$/);
	assert.deepEqual(lines.map((l) => l.seq - lines[0].seq), lines.map((_, i) => i));
	await h.done();
});

// Review of the bridge main-thread change: a stalled activity write held pi's
// session_shutdown, and so pi's exit, without bound.
test("a stalled activity write holds session shutdown at most one second and then writes nothing", { timeout: 5000 }, async () => {
	const h = harness();
	await h.start();
	const file = path.join(h.dir, "activity", "pi-session-1.jsonl");
	const realOpen = nodeFs.promises.open;
	let release = () => {};
	const gate = new Promise<void>((resolve) => {
		release = resolve;
	});
	let handleClosed = false;
	const stalled = mock.method(nodeFs.promises, "open", async (...args: Parameters<typeof realOpen>) => {
		await gate;
		const fh = await realOpen(...args);
		const close = fh.close.bind(fh);
		fh.close = async () => {
			await close();
			handleClosed = true;
		};
		return fh;
	});
	try {
		await h.emit("agent_start");
		await h.emit("message_end", userMessage("hello"));
		const began = Date.now();
		await h.emit("session_shutdown", { reason: "quit" });
		const waited = Date.now() - began;
		assert.ok(waited >= 900, `session_shutdown returned after ${waited} ms, before its bound`);
		release();
		for (let i = 0; i < 100 && !handleClosed; i++) await new Promise((r) => setTimeout(r, 10));
		assert.ok(handleClosed, "the stalled append did not finish");
		assert.equal(fs.statSync(file).size, 0, "the closed writer appended after shutdown");
	} finally {
		stalled.mock.restore();
	}
	await h.done();
});

test("session activity is recorded to activity/<session_id>.jsonl", async () => {
	const h = harness();
	await h.start();
	await h.emit("agent_start");
	await h.emit("turn_start", { turnIndex: 0 });
	await h.emit("message_end", userMessage("hello"));
	await h.emit("tool_execution_start", { toolCallId: "c1", toolName: "read", args: {} });
	await h.emit("tool_execution_end", { toolCallId: "c1", toolName: "read", result: { content: [{ type: "text", text: "file body" }] }, isError: false });
	await h.emit("message_end", assistantMessage("done"));
	await h.emit("turn_end", { turnIndex: 0 });
	await h.emit("agent_before_settle", { outcome: "completed" });
	await h.emit("agent_settled", { aborted: false });
	const lines = await h.activity((rows) => rows.at(-1)?.kind === "settled");
	assert.deepEqual(
		lines.map((l) => [l.kind, l.text, l.tool, l.status]),
		[
			["run_start", undefined, undefined, undefined],
			["turn_start", undefined, undefined, undefined],
			["user", "hello", undefined, undefined],
			["tool_start", undefined, "read", undefined],
			["tool_end", "file body", "read", "completed"],
			["assistant", "done", undefined, undefined],
			["turn_end", undefined, undefined, undefined],
			["settled", undefined, undefined, "completed"],
		],
	);
	assert.equal(lines[2].turn, lines[1].turn);
	assert.match(lines[0].run, /^[0-9a-f]{8}-r1$/);
	assert.deepEqual(new Set(lines.map((l) => l.run)), new Set([lines[0].run]));
	await h.done();
});

test("a host application's identity and delivery run a request without AM_ROOT or AM_ME", async () => {
	const handed: { request: AmqRequest; report: (outcome: AmqOutcome) => void; receipt: boolean }[] = [];
	let busy = false;
	const h = harness((root) => ({
		identity: () => ({ root, handle: "pi-seat" }),
		deliver: {
			busy: () => busy,
			send(_ctx, request, report) {
				const receipt = fs.existsSync(path.join(root, "agents", "pi-seat", "extensions", "pi-bridge", "receipts", `${request.ref}.json`));
				handed.push({ request, report, receipt });
			},
		},
		upgrade: "update the host application",
	}));
	await h.start();
	try {
		const live = JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8"));
		assert.equal(live.upgrade, "update the host application");
		assert.equal(live.bridge_revision, 13);
		assert.equal("urgent_steer" in live, false);
		assert.equal("session_file" in live, false);

		h.publish(REF, "remote task", h.generation(), { bridge_revision: 3, origin: { carrier: "link", name: "example" } });
		await h.waitFor(() => handed.length === 1);
		assert.equal(handed.length, 1);
		const { request, report, receipt } = handed[0];
		assert.equal(receipt, true);
		assert.equal(request.ref, REF);
		assert.equal(request.text, "remote task");
		assert.deepEqual(request.origin, { carrier: "link", name: "example" });
		assert.deepEqual(h.sent, []);

		// The host reports its own admission and outcome; pi's events do not
		// decide the request.
		report({ event: "started" });
		await h.emit("message_start", userMessage("remote task"));
		await h.emit("message_end", userMessage("remote task"));
		await h.emit("message_end", assistantMessage("pi's own text"));
		await h.emit("agent_before_settle", { outcome: "completed" });
		await h.emit("agent_settled", { aborted: false });
		report({ event: "completed", text: "HOST RESULT" });
		assert.deepEqual(
			h.events(REF).map((e) => [e.event, e.text]),
			[
				["started", undefined],
				["completed", "HOST RESULT"],
			],
		);
		const activity = await h.activity((rows) => rows.at(-1)?.kind === "settled");
		assert.equal(activity.find((l) => l.kind === "user")?.id, REF);

		busy = true;
		h.publish(OTHER, "second task", h.generation());
		await h.waitFor(() => h.events(OTHER).length > 0);
		assert.deepEqual(
			h.events(OTHER).map((e) => [e.event, e.reason]),
			[["refused", "busy"]],
		);
		assert.equal(h.hasReceipt(OTHER), false);
		assert.equal(handed.length, 1);
	} finally {
		await h.done();
	}
});

// hostHarness embeds the bridge with a host identity at root and the given
// delivery.
const hostHarness = (deliver: AmqBridgeOptions["deliver"], options: AmqBridgeOptions = {}) => harness((root) => ({ identity: () => ({ root, handle: "pi-seat" }), deliver, ...options }));

// Review of the pi and images code, finding 2: the request's ref tags its own
// user message, matched by its text, not whichever user message ends after the
// report.
test("a host request's ref tags only its own user message", async () => {
	let report: ((outcome: AmqOutcome) => void) | undefined;
	const h = hostHarness({
		busy: () => false,
		send(_ctx, _request, r) {
			report = r;
		},
	});
	await h.start();
	try {
		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => report !== undefined);
		report?.({ event: "started" });
		for (const text of ["queued local note", "remote task"]) {
			await h.emit("message_start", userMessage(text));
			await h.emit("message_end", userMessage(text));
		}
		const users = (await h.activity((rows) => rows.filter((l) => l.kind === "user").length === 2))
			.filter((l) => l.kind === "user")
			.map((l) => [l.text, l.id ?? ""]);
		assert.deepEqual(users, [
			["queued local note", ""],
			["remote task", REF],
		]);
	} finally {
		await h.done();
	}
});

// Review of the pi and images code, finding 3: a report outside the AmqOutcome
// shapes, such as a busy refusal after the receipt, settles the request
// uncertain.
test("a host report outside the outcome shapes settles the request uncertain", async () => {
	const h = hostHarness({
		busy: () => false,
		send(_ctx, _request, report) {
			report({ event: "started" });
			report({ event: "refused", reason: "busy" } as never);
		},
	});
	await h.start();
	try {
		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => h.events(REF).length > 1);
		const events = h.events(REF);
		assert.deepEqual(
			events.map((e) => e.event),
			["started", "uncertain"],
		);
		assert.match(events[1].error, /"reason":"busy"/);
	} finally {
		await h.done();
	}
});

// Review of the pi and images code, finding 4: a host send that throws after it
// reported the start leaves the outcome unknown, never failed.
test("a host send that throws after the start settles the request uncertain", async () => {
	const h = hostHarness({
		busy: () => false,
		send(_ctx, _request, report) {
			report({ event: "started" });
			throw new Error("host broke");
		},
	});
	await h.start();
	try {
		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => h.events(REF).length > 1);
		assert.deepEqual(
			h.events(REF).map((e) => [e.event, e.error]),
			[
				["started", undefined],
				["uncertain", "deliver: Error: host broke"],
			],
		);
	} finally {
		await h.done();
	}
});

// Review of the pi and images code, finding 5: a host busy check that throws
// refuses the request busy instead of stopping every scan.
test("a host busy check that throws refuses the request busy", async () => {
	const h = hostHarness({
		busy: () => {
			throw new Error("busy check broke");
		},
		send() {
			assert.fail("a request was sent past a broken busy check");
		},
	});
	await h.start();
	try {
		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => h.events(REF).length > 0);
		assert.deepEqual(
			h.events(REF).map((e) => [e.event, e.reason, e.error]),
			[["refused", "busy", "deliver.busy: Error: busy check broke"]],
		);
		assert.equal(h.hasReceipt(REF), false);
	} finally {
		await h.done();
	}
});

// Review of the pi and images code, finding 6: a session the host keeps
// inactive shows no wake marker for the identity the host gives without a session.
test("a session the host keeps inactive holds no wake doorbell", async () => {
	let agentDir = "";
	const h = harness((root) => {
		agentDir = path.join(root, "agents", "pi-seat");
		fs.mkdirSync(agentDir, { recursive: true });
		return { identity: (ctx) => (ctx ? undefined : { root, handle: "pi-seat" }) };
	});
	await h.start();
	try {
		await h.emit("ui_prompt_start", { reason: "ui_prompt", kind: "confirm", title: "Run it?" });
		assert.equal(fs.existsSync(path.join(agentDir, ".wake.dialog")), false);
	} finally {
		await h.done();
	}
});

// Review of the pi and images code, finding 7: a relative root is no identity,
// so the bridge never writes under the working directory.
test("a host identity with a relative root keeps the bridge inactive", async () => {
	const rel = `amq-pi-relative-${process.pid}`;
	const h = harness(() => ({ identity: () => ({ root: rel, handle: "pi-seat" }) }));
	await h.start();
	try {
		assert.equal(fs.existsSync(path.resolve(rel)), false);
	} finally {
		fs.rmSync(path.resolve(rel), { recursive: true, force: true });
		await h.done();
	}
});

// Review round 1 of the pi and images code, finding 5: the plain
// extension's inactive notice names a relative AM_ROOT as the cause.
test("a relative AM_ROOT is named in the inactive notice", async () => {
	const h = harness();
	const rel = `amq-pi-relative-env-${process.pid}`;
	process.env.AM_ROOT = rel;
	await h.start();
	try {
		assert.equal(h.notices.length, 1);
		assert.match(h.notices[0], /AM_ROOT .* is not an absolute path/);
		assert.equal(fs.existsSync(path.resolve(rel)), false);
	} finally {
		fs.rmSync(path.resolve(rel), { recursive: true, force: true });
		await h.done();
	}
});

// --- The guard of granted tasks (bridge revision 6) ---------------------------

const GRANTED = { bridge_revision: 6, granted: true };
const DENIED = { block: true, reason: "The person at the terminal did not approve this call. It is a call of a task that a linked server sent under a session grant." };
const NO_TERMINAL = { block: true, reason: "This call needs the person's yes at the terminal, and this pi session has no terminal UI." };
const TOO_LONG = { block: true, reason: "This call is too long to show whole at the terminal for approval. A task that needs it must be sent with a signature." };
const EXTENSION_LINE = "This is a tool of an extension. AMQ cannot see what it does or starts; one yes covers the whole call.";
const typeYes = (tool: string) => `\n\nType yes to run ${tool}. Any other answer does not run it.`;
const askTitle = (tool: string, input: unknown, extension = false) =>
	`A task that a linked server sent wants to run \`${tool}\`:\n${JSON.stringify(input, null, 1)}${extension ? `\n${EXTENSION_LINE}` : ""}${typeYes(tool)}`;
const mayStillTitle = (tool: string, input: unknown) => `A task that a linked server sent may still run in this session. \`${tool}\` wants to run:\n${JSON.stringify(input, null, 1)}${typeYes(tool)}`;

type Harness = ReturnType<typeof harness>;

// typed is the person's next prompt typed at pi's terminal: pi emits input
// with source interactive before the run that it starts.
const typed = (h: Harness, fields: object = {}) => h.emit("input", { text: "my own prompt", source: "interactive", ...fields });

// guardOf reads the guard file of process pid in h's bridge directory.
function guardOf(h: Harness, pid = process.pid): { pid: number; arms: { arm: string; ref: string; armed_at: string }[] } | null {
	try {
		return JSON.parse(fs.readFileSync(path.join(h.dir, `granted-guard.${pid}.json`), "utf8"));
	} catch {
		return null;
	}
}

// granted starts a fresh module instance and hands it one granted request.
// tag starts the request's own user message, as pi does when it runs it.
async function granted(tag = true): Promise<Harness> {
	const h = harness(undefined, undefined, await freshBridge());
	await h.start();
	h.publish(REF, "remote task", h.generation(), GRANTED);
	await h.waitFor(() => h.sent.length === 1);
	assert.equal(h.sent.length, 1);
	if (tag) await h.emit("message_start", userMessage(h.sent[0].content as string));
	return h;
}

test("a granted task's tool calls ask the person at the terminal until the person types after its run settles", async () => {
	const h = harness(undefined, undefined, await freshBridge());
	await h.start();
	try {
		h.publish(REF, "remote task", h.generation(), GRANTED);
		await h.waitFor(() => h.sent.length === 1);
		assert.deepEqual(h.armedAtSend, [true]);
		const file = path.join(h.dir, `granted-guard.${process.pid}.json`);
		assert.equal(fs.statSync(file).mode & 0o777, 0o600);
		const guard = guardOf(h);
		assert.equal(guard?.pid, process.pid);
		assert.equal(guard?.arms.length, 1);
		const { arm, ref } = guard!.arms[0];
		assert.match(arm, /^[0-9a-f]{32}$/);
		assert.equal(ref, REF);
		assert.deepEqual(h.sent[0], { content: `remote task\n\n[AMQ granted task ${arm}]`, options: { deliverAs: "followUp" } });

		await h.emit("message_start", userMessage(h.sent[0].content as string));
		await h.emit("message_end", userMessage(h.sent[0].content as string));
		const activity = await h.activity((rows) => rows.some((row) => row.kind === "user"));
		assert.deepEqual(activity.filter((row) => row.kind === "user").map((row) => [row.id, row.text]), [[REF, "remote task"]]);
		h.answer = () => "yes";
		const input = { command: "ls -la" };
		assert.equal(await h.tool("bash", input), undefined);
		assert.deepEqual(h.dialogs, [{ title: askTitle("bash", input), placeholder: "" }]);

		await h.emit("message_end", assistantMessage("listed"));
		await h.emit("agent_before_settle", { outcome: "completed" });
		await h.emit("agent_settled", { aborted: false });
		await typed(h);
		assert.equal(fs.existsSync(file), false);
		const lookups = h.state.lookups;
		assert.equal(await h.tool("bash", input), undefined);
		assert.equal(h.dialogs.length, 1);
		assert.equal(h.state.lookups, lookups);
		assert.deepEqual(
			h.events(REF).map((e) => e.event),
			["started", "completed"],
		);
	} finally {
		await h.done();
	}
});

test("one-way gate denies when no owner channel or real Buzz endpoint exists", async () => {
	const h = harness();
	try {
		writeRootGateConfig(h.root, {});
		h.ctx.mode = "json";
		h.ctx.hasUI = false;
		h.gate.reply = { decision: "deny", reason: "one-way action requires an owner channel: pr_merge" };
		const input = { command: "gh pr merge 11", owner_approval: "yes" };
		const result = await h.tool("Bash", input, { toolCallId: "call-without-owner" });
		assert.equal(result?.block, true);
		assert.match(result?.reason ?? "", /owner channel/);
		assert.equal(h.confirmations.length, 0);
		assert.equal(h.gate.calls.length, 1);
		const call = h.gate.calls[0];
		assert.deepEqual(call.args, ["--no-update-check", "gate", "check", "--json", "--root", h.root]);
		assert.equal(call.options.cwd, h.root);
		assert.deepEqual(JSON.parse(call.body), {
			session_id: "pi-session-1", harness: "pi", cwd: h.root,
			tool_call_id: "call-without-owner", tool_name: "Bash", tool_input: input,
		});
		// An invalid helper result cannot silently become permission.
		h.gate.reply = "not a gate result";
		assert.equal((await h.tool("read", { path: "." }))?.block, true);
	} finally {
		await h.done();
	}
});

test("one-way gate uses only the current terminal dialog result", async () => {
	const h = harness();
	try {
		writeRootGateConfig(h.root, {});
		h.gate.reply = { decision: "ask", reason: "one-way action requires owner approval: pr_merge" };
		h.answer = () => "yes";
		assert.equal(await h.tool("Bash", { command: "gh pr merge 11" }, { toolCallId: "call-terminal" }), undefined);
		assert.deepEqual(h.gate.calls[0].args, ["--no-update-check", "gate", "check", "--json", "--root", h.root, "--owner-channel", "terminal"]);
		assert.match(h.confirmations[0].message, /call-terminal/);
		h.answer = () => "no";
		assert.deepEqual(await h.tool("Bash", { command: "gh pr merge 11" }), { block: true, reason: "The owner did not approve this one-way action." });
		assert.equal(h.confirmations.length, 2);
		assert.equal(h.gate.calls.length, 2);
	} finally {
		await h.done();
	}
});

test("one-way gate does not turn an RPC client into an owner terminal", async () => {
	const h = harness();
	try {
		h.ctx.mode = "rpc";
		assert.equal(h.ctx.hasUI, true);
		writeRootGateConfig(h.root, {});
		h.answer = () => "yes";
		h.gate.reply = { decision: "ask", reason: "one-way action requires owner approval" };
		const result = await h.tool("Bash", { command: "deploy" }, { toolCallId: "rpc-no-owner" });
		assert.deepEqual(result, { block: true, reason: "The owner did not approve this one-way action." });
		assert.equal(h.confirmations.length, 0);
		assert.deepEqual(h.gate.calls[0].args, ["--no-update-check", "gate", "check", "--json", "--root", h.root]);
	} finally {
		await h.done();
	}
});

test("one-way gate skips an unavailable helper when root and native policies are absent", async () => {
	const h = harness();
	const previous = { HOME: process.env.HOME, AM_ROOT: process.env.AM_ROOT, AM_ME: process.env.AM_ME };
	const home = fs.mkdtempSync(path.join(os.tmpdir(), "amq-pi-gate-empty-home-"));
	try {
		writeRootGateConfig(h.root);
		h.gate.error = new Error("this amq has no gate command");
		assert.equal(await h.tool("read", { path: "." }, { toolCallId: undefined }), undefined);
		assert.equal(h.gate.calls.length, 0);
		assert.equal(h.confirmations.length, 0);

		process.env.HOME = home;
		delete process.env.AM_ROOT;
		delete process.env.AM_ME;
		assert.equal(await h.tool("read", { path: "." }, { toolCallId: undefined }), undefined);
		assert.equal(h.gate.calls.length, 0);
		assert.equal(h.confirmations.length, 0);
	} finally {
		for (const [name, value] of Object.entries(previous)) {
			if (value === undefined) delete process.env[name];
			else process.env[name] = value;
		}
		fs.rmSync(home, { recursive: true, force: true });
		await h.done();
	}
});

// treeToken is the POSIX identity format documented by the Go tree reader.
function treeToken(root: string): string {
	if (process.platform === "win32") return "unsupported";
	const stat = fs.statSync(root, { bigint: true });
	return `v1:${process.platform}:${stat.dev.toString(16)}:${stat.ino.toString(16)}`;
}

function pinGateEnvironment(t: Parameters<Parameters<typeof test>[1]>[0], root: string): void {
	for (const [name, value] of Object.entries({ AM_ROOT: root, AM_BASE_ROOT: root, AM_SESSION: "", AM_ROOT_ID: treeToken(root), AM_BASE_ROOT_ID: treeToken(root) })) {
		const previous = process.env[name];
		process.env[name] = value;
		t.after(() => {
			if (previous === undefined) delete process.env[name];
			else process.env[name] = previous;
		});
	}
}

test("one-way gate skips the helper for a verified pinned session with absent policy", async (t) => {
	if (process.platform === "win32") return t.skip("POSIX tree identities only");
	const h = harness();
	try {
		writeRootGateConfig(h.root);
		pinGateEnvironment(t, h.root);
		h.gate.error = new Error("no helper should run");
		assert.equal(await h.tool("read", { path: "." }), undefined, JSON.stringify({ root: h.root, resolvedRoot: fs.realpathSync(h.root), token: treeToken(h.root), pins: Object.fromEntries(["AM_ROOT", "AM_BASE_ROOT", "AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID"].map((name) => [name, process.env[name]])) }));
		assert.equal(h.gate.calls.length, 0);
	} finally {
		await h.done();
	}
});

test("one-way gate sends incomplete, mismatched, or conflicting pins to the helper", async (t) => {
	for (const [name, change] of [
		["stripped base", () => { delete process.env.AM_BASE_ROOT; }],
		["wrong session", () => { process.env.AM_SESSION = "different"; }],
		["wrong root identity", () => { process.env.AM_ROOT_ID = "v1:invalid:0:0"; }],
		["host identity disagrees with AM_ROOT", () => { process.env.AM_ROOT = "/definitely/another/root"; }],
		["unpinned host identity disagrees with AM_ROOT", () => {
			for (const name of ["AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID", "AM_BASE_ROOT"]) delete process.env[name];
			process.env.AM_ROOT = "/definitely/another/root";
		}],
	] as const) {
		await t.test(name, async (t) => {
			const h = harness((root) => ({ identity: () => ({ root, handle: "pi-seat" }) }));
			try {
				writeRootGateConfig(h.root);
				if (process.platform !== "win32") pinGateEnvironment(t, h.root);
				else { process.env.AM_BASE_ROOT = h.root; process.env.AM_SESSION = ""; }
				change();
				h.gate.reply = { decision: "deny", reason: "pin refused by helper" };
				assert.deepEqual(await h.tool("read", { path: "." }), { block: true, reason: "pin refused by helper" });
				assert.equal(h.gate.calls.length, 1);
			} finally {
				await h.done();
			}
		});
	}
});

test("one-way gate sends symlinked and dangling meta directories to the helper", async (t) => {
	for (const dangling of [false, true]) {
		await t.test(dangling ? "dangling meta link" : "meta link", async () => {
			const h = harness();
			try {
				writeRootGateConfig(h.root);
				const meta = path.join(h.root, "meta");
				const target = path.join(fs.realpathSync(h.root), dangling ? "missing-meta" : "config-target");
				fs.rmSync(meta, {
					recursive: true, force: true,
				});
				if (!dangling) { fs.mkdirSync(target); writeRootGateConfig(target); }
				fs.symlinkSync(target, meta);
				h.gate.reply = { decision: "deny", reason: "linked meta refused by helper" };
				assert.deepEqual(await h.tool("read", { path: "." }), { block: true, reason: "linked meta refused by helper" });
				assert.equal(h.gate.calls.length, 1);
			} finally {
				await h.done();
			}
		});
	}
});

test("one-way gate sends an unreadable policy to the helper", async () => {
	const h = harness();
	try {
		writeRootGateConfig(h.root);
		fs.writeFileSync(path.join(h.root, "meta", "config.json"), "{bad json", { mode: 0o600 });
		h.gate.reply = { decision: "deny", reason: "unreadable policy state" };
		assert.deepEqual(await h.tool("read", { path: "." }), { block: true, reason: "unreadable policy state" });
		assert.equal(h.gate.calls.length, 1);
		assert.equal(h.confirmations.length, 0);
	} finally {
		await h.done();
	}
});

test("one-way gate requires a stable ID for asks, not for ordinary calls when policy is off", async () => {
	const h = harness();
	try {
		// A present disabled policy goes through the helper.
		writeRootGateConfig(h.root, { enabled: false });
		h.gate.reply = { decision: "allow" };
		assert.equal(await h.tool("read", { path: "." }, { toolCallId: undefined }), undefined);
		assert.equal(h.confirmations.length, 0);
		assert.equal(h.gate.calls.length, 1, "the policy, not the adapter, decides an unclassified call");
		assert.equal(JSON.parse(h.gate.calls[0].body).tool_call_id, "");
		h.answer = () => "yes";
		h.gate.reply = { decision: "ask" };
		const result = await h.tool("Bash", { command: "deploy" }, { toolCallId: undefined });
		assert.equal(result?.block, true);
		assert.match(result?.reason ?? "", /tool_call_id/);
		assert.equal(h.confirmations.length, 0, "an uncorrelated approval cannot release a call");
	} finally {
		await h.done();
	}
});

test("one-way gate denies helper failures before using an available dialog", async () => {
	const h = harness();
	try {
		writeRootGateConfig(h.root, {});
		h.gate.error = new Error("helper timed out");
		h.answer = () => "yes";
		const result = await h.tool("read", { path: "." });
		assert.equal(result?.block, true);
		assert.match(result?.reason ?? "", /denied/);
		assert.equal(h.gate.calls.length, 1);
		assert.equal(h.confirmations.length, 0);
	} finally {
		await h.done();
	}
});

test("one-way gate shows the whole approval input or denies the ask", async () => {
	const h = harness();
	try {
		writeRootGateConfig(h.root, {});
		h.answer = () => "yes";
		const command = `gh pr merge 11 ${"x".repeat(300)} --admin`;
		h.gate.reply = { decision: "ask", reason: `one-way action requires owner approval: ${command.slice(0, 240)}...`, display_input: command };
		assert.equal(await h.tool("Bash", { command }, { toolCallId: "whole-input" }), undefined);
		assert.match(h.confirmations[0].message, / --admin/);
		assert.ok(h.confirmations[0].message.includes(command));
		for (const command of ["x".repeat(2001), "界".repeat(1000)]) {
			h.gate.reply = { decision: "ask", display_input: command };
			const result = await h.tool("Bash", { command });
			assert.match(result?.reason ?? "", /too long to show whole/);
		}
		assert.equal(h.confirmations.length, 1, "an unseen input has no approval dialog");
	} finally {
		await h.done();
	}
});

test("one-way gate never falls back to raw approval input", async () => {
	const h = harness();
	try {
		writeRootGateConfig(h.root, {});
		h.answer = () => "yes";
		const command = "GH_TOKEN=fixture-raw-secret gh pr merge 11";
		h.gate.reply = {
			decision: "ask",
			display_input: JSON.stringify({ command: "GH_TOKEN=*** gh pr merge 11" }, null, 1),
		};
		assert.equal(await h.tool("Bash", { command }, { toolCallId: "redacted-display" }), undefined);
		assert.match(h.confirmations[0].message, /GH_TOKEN=\*\*\*/);
		assert.ok(!h.confirmations[0].message.includes("fixture-raw-secret"));
		assert.equal(JSON.parse(h.gate.calls[0].body).tool_input.command, command);

		h.gate.reply = { decision: "ask" };
		assert.equal(await h.tool("Bash", { command }, { toolCallId: "missing-display" }), undefined);
		assert.match(h.confirmations[1].message, /input hidden/);
		assert.ok(!h.confirmations[1].message.includes("fixture-raw-secret"));
	} finally {
		await h.done();
	}
});

test("one-way gate accepts only the owner-verified Buzz answer", async () => {
	const h = harness(hostIdentity);
	const store = remoteStore(h.root);
	try {
		writeRootGateConfig(h.root, {});
		// Pi reports UI availability in RPC, but it is not an owner terminal.
		h.ctx.mode = "rpc";
		assert.equal(h.ctx.hasUI, true);
		await h.start();
		h.gate.reply = { decision: "ask", reason: "one-way action requires owner approval: deploy" };
		const pending = h.tool("Bash", { command: "deploy" }, { toolCallId: "call-buzz" });
		const requests = path.join(store.dialogs, "requests");
		await h.waitFor(() => fs.existsSync(requests) && fs.readdirSync(requests).some((name) => name.endsWith(".json")));
		const [file] = fs.readdirSync(requests).filter((name) => name.endsWith(".json"));
		const request = JSON.parse(fs.readFileSync(path.join(requests, file), "utf8"));
		assert.equal(request.kind, "permission");
		assert.match(request.text, /call-buzz/);
		assert.match(request.prompt_id, /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/);
		assert.notEqual(request.id, request.prompt_id);
		// Non-terminal actionGate writes advisory-only evidence under gate-dialogs/
		// and never touches .wake.dialog (no wake hold).
		const wakeMarker = path.join(h.root, "agents", "pi-seat", ".wake.dialog");
		assert.equal(fs.existsSync(wakeMarker), false);
		const gateFile = path.join(h.dir, "gate-dialogs", `${request.prompt_id}.json`);
		const advisory = JSON.parse(fs.readFileSync(gateFile, "utf8"));
		assert.equal(advisory.prompt_id, request.prompt_id);
		assert.equal(advisory.dialog_id, request.id);
		assert.equal(advisory.pid, process.pid);
		assert.equal(advisory.session_generation, h.generation());
		assert.equal(advisory.root, h.root);
		assert.equal(advisory.handle, "pi-seat");
		// Overlap with a real ui_prompt preserves .wake.dialog and leaves the
		// still-open advisory gate file intact when ui_prompt ends.
		await h.emit("ui_prompt_start", { reason: "ui_prompt", kind: "select", title: "Theme" });
		const uiMarker = JSON.parse(fs.readFileSync(wakeMarker, "utf8"));
		assert.notEqual(uiMarker.prompt_id, request.prompt_id);
		await h.emit("ui_prompt_end", { reason: "ui_prompt", kind: "select", title: "Theme" });
		assert.equal(fs.existsSync(wakeMarker), false);
		assert.equal(fs.existsSync(gateFile), true);
		assert.deepEqual(h.gate.calls[0].args, ["--no-update-check", "gate", "check", "--json", "--root", h.root, "--owner-channel", "buzz"]);
		fs.writeFileSync(
			path.join(store.dialogs, "answers", file),
			JSON.stringify({ id: request.id, option: 2, by: "buzz", at: new Date().toISOString() }),
			{ flag: "wx" },
		);
		assert.deepEqual(await pending, { block: true, reason: "The owner did not approve this one-way action." });
		assert.equal(JSON.parse(fs.readFileSync(path.join(store.dialogs, "resolved", file), "utf8")).by, "buzz");
		assert.equal(fs.existsSync(gateFile), false);

		const approved = h.tool("Bash", { command: "deploy" }, { toolCallId: "call-buzz-approved" });
		await h.waitFor(() => fs.readdirSync(requests).filter((name) => name.endsWith(".json")).length === 2);
		const [approvalFile] = fs.readdirSync(requests).filter((name) => name.endsWith(".json") && name !== file);
		const approval = JSON.parse(fs.readFileSync(path.join(requests, approvalFile), "utf8"));
		assert.match(approval.prompt_id, /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/);
		assert.notEqual(approval.prompt_id, request.prompt_id);
		const approvalGateFile = path.join(h.dir, "gate-dialogs", `${approval.prompt_id}.json`);
		assert.equal(fs.existsSync(approvalGateFile), true);
		fs.writeFileSync(
			path.join(store.dialogs, "answers", approvalFile),
			JSON.stringify({ id: approval.id, option: 1, by: "buzz", at: new Date().toISOString() }),
			{ flag: "wx" },
		);
		assert.equal(await approved, undefined);
		assert.equal(fs.existsSync(approvalGateFile), false);
		assert.equal(h.confirmations.length, 0);

		// Abort cleans up its own advisory gate file without touching a real ui_prompt.
		const aborted = new AbortController();
		h.ctx.signal = aborted.signal;
		await h.emit("ui_prompt_start", { reason: "ui_prompt", kind: "select", title: "Keep me" });
		const beforeMarker = fs.readFileSync(wakeMarker, "utf8");
		const abortPending = h.tool("Bash", { command: "deploy" }, { toolCallId: "call-buzz-abort" });
		const findAbortFile = () =>
			fs.readdirSync(requests).find((name) => {
				if (!name.endsWith(".json") || name === file || name === approvalFile) return false;
				const rec = JSON.parse(fs.readFileSync(path.join(requests, name), "utf8"));
				return typeof rec.text === "string" && rec.text.includes("call-buzz-abort");
			});
		await h.waitFor(() => Boolean(findAbortFile()));
		const abortFile = findAbortFile()!;
		const abortReq = JSON.parse(fs.readFileSync(path.join(requests, abortFile), "utf8"));
		assert.match(abortReq.prompt_id, /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/);
		const abortGateFile = path.join(h.dir, "gate-dialogs", `${abortReq.prompt_id}.json`);
		assert.equal(fs.existsSync(abortGateFile), true);
		assert.equal(fs.readFileSync(wakeMarker, "utf8"), beforeMarker);
		aborted.abort();
		assert.deepEqual(await abortPending, { block: true, reason: "The owner did not approve this one-way action." });
		assert.equal(fs.existsSync(abortGateFile), false);
		assert.equal(fs.readFileSync(wakeMarker, "utf8"), beforeMarker);
		await h.emit("ui_prompt_end", { reason: "ui_prompt", kind: "select", title: "Keep me" });
		h.ctx.signal = undefined;
	} finally {
		store.done();
		await h.done();
	}
});

// Lead review of the asynchronous start-token read: doctor skips a
// gate-dialog record without process_start once liveness carries one, so a
// record written before the read finished hid the open dialog.
test("a gate dialog opened before the start token is read records the token", async () => {
	let release = () => {};
	tokenGate = new Promise((r) => { release = r; });
	const h = harness(hostIdentity, undefined, await freshBridge());
	tokenGate = null;
	const store = remoteStore(h.root);
	try {
		writeRootGateConfig(h.root, {});
		h.ctx.mode = "rpc";
		await h.start();
		h.gate.reply = { decision: "ask", reason: "one-way action requires owner approval: deploy" };
		const pending = h.tool("Bash", { command: "deploy" }, { toolCallId: "call-token" });
		const requests = path.join(store.dialogs, "requests");
		await h.waitFor(() => fs.existsSync(requests) && fs.readdirSync(requests).some((name) => name.endsWith(".json")));
		const [file] = fs.readdirSync(requests).filter((name) => name.endsWith(".json"));
		const request = JSON.parse(fs.readFileSync(path.join(requests, file), "utf8"));
		const gateFile = path.join(h.dir, "gate-dialogs", `${request.prompt_id}.json`);
		release();
		await h.waitFor(() => fs.existsSync(gateFile));
		assert.equal(JSON.parse(fs.readFileSync(gateFile, "utf8")).process_start, "12345.000000000");
		// Review of the restart in place: the liveness record got the token only
		// at the next beat, so a restart right after a reload waited 60 s.
		assert.equal(JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8")).process_start, "12345.000000000");
		fs.writeFileSync(
			path.join(store.dialogs, "answers", file),
			JSON.stringify({ id: request.id, option: 2, by: "buzz", at: new Date().toISOString() }),
			{ flag: "wx" },
		);
		await pending;
	} finally {
		release();
		await h.done();
		store.done();
	}
});

// PR #2356 review (codex-lead): session_start during a delayed actionGate ask
// must fail closed without opening a request or advisory in the replacement
// mailbox, while keeping the no-bridge public openDialog path intact.
test("one-way gate fails closed when session_start replaces the bridge during a delayed ask", async () => {
	let activeHandle = "pi-seat";
	const h = harness((root) => ({ identity: () => ({ root, handle: activeHandle }) }));
	const store = remoteStore(h.root);
	const storeDir = path.dirname(path.dirname(store.dialogs));
	const replacementDialogs = path.join(storeDir, "dialogs", "replacement-seat");
	const replacementBridgeDir = path.join(h.root, "agents", "replacement-seat", "extensions", "pi-bridge");
	try {
		fs.writeFileSync(
			path.join(storeDir, "bindings", "replacement-seat.json"),
			JSON.stringify({ carrier: "mailbox", root: h.root, handle: "replacement-seat", bound_at: "2026-11-02T00:00:00Z" }),
		);
		// Public openDialog before session_start (no bridge yet) must keep working.
		const publicPending = h.bridge!.openDialog({
			title: "Pre-session?",
			options: [{ label: "Allow" }, { label: "Deny", deny: true }],
		});
		const preSessionReqs = path.join(store.dialogs, "requests");
		const [preFile] = fs.readdirSync(preSessionReqs).filter((name) => name.endsWith(".json"));
		const preReq = JSON.parse(fs.readFileSync(path.join(preSessionReqs, preFile), "utf8"));
		fs.writeFileSync(
			path.join(store.dialogs, "answers", preFile),
			JSON.stringify({ id: preReq.id, option: 1, by: "buzz", at: new Date().toISOString() }),
			{ flag: "wx" },
		);
		assert.deepEqual(await publicPending, { by: "buzz", index: 0 });
		assert.equal(fs.existsSync(path.join(h.dir, "gate-dialogs")), false);

		writeRootGateConfig(h.root, {});
		h.ctx.mode = "rpc";
		h.ctx.hasUI = false;
		await h.start();

		let release!: () => void;
		h.gate.defer = new Promise<void>((resolve) => { release = resolve; });
		h.gate.reply = { decision: "ask", reason: "one-way action requires owner approval" };
		const pending = h.tool("Bash", { command: "deploy" }, { toolCallId: "call-delayed-ask" });
		await h.waitFor(() => h.gate.calls.length === 1);

		// Displace the invoking session and bridge before the gate helper replies.
		activeHandle = "replacement-seat";
		await h.emit("session_start", {});
		release();

		assert.deepEqual(await pending, { block: true, reason: "The owner did not approve this one-way action." });
		assert.deepEqual(fs.readdirSync(preSessionReqs).filter((name) => name.endsWith(".json")), [preFile]);
		assert.equal(fs.existsSync(replacementDialogs), false);
		assert.equal(fs.existsSync(path.join(h.dir, "gate-dialogs")), false);
		assert.equal(fs.existsSync(path.join(replacementBridgeDir, "gate-dialogs")), false);
	} finally {
		store.done();
		await h.done();
	}
});

test("one-way gate does not treat a binding without a dialog endpoint as approval", async () => {
	const h = harness(hostIdentity);
	const store = remoteStore(h.root);
	try {
		writeRootGateConfig(h.root, {});
		// The Buzz binding exists, but another live bridge holds this mailbox.
		// This pi cannot offer a dialog for an action of its own here.
		h.ctx.mode = "print";
		h.ctx.hasUI = false;
		fs.mkdirSync(h.dir, { recursive: true });
		fs.writeFileSync(path.join(h.dir, "bridge.liveness"), JSON.stringify({
			protocol: "amq:pi-bridge:v1", live: true, pid: process.pid + 1, session_generation: "other-bridge-generation",
		}));
		await h.start();
		h.gate.reply = { decision: "ask", reason: "one-way action requires owner approval" };
		const result = await h.tool("Bash", { command: "deploy" });
		assert.deepEqual(result, { block: true, reason: "The owner did not approve this one-way action." });
		assert.equal(h.confirmations.length, 0);
		assert.equal(fs.existsSync(store.dialogs), false);
		assert.equal(fs.existsSync(path.join(h.dir, "gate-dialogs")), false);
		assert.equal(h.gate.calls.length, 1);
		assert.ok(h.gate.calls[0].args.includes("--owner-channel"));
	} finally {
		store.done();
		await h.done();
	}
});

test("one-way gate composes with the unchanged linked-task arm gate", async () => {
	const h = await granted();
	try {
		writeRootGateConfig(h.root, {});
		h.answer = () => "yes";
		h.gate.reply = { decision: "deny", reason: "one-way policy denied the merge" };
		assert.deepEqual(await h.tool("bash", { command: "gh pr merge 11" }), {
			block: true, reason: "one-way policy denied the merge",
		});
		assert.equal(h.dialogs.length, 1, "the arm gate still asked in the TUI");
		const calls = h.gate.calls.length;
		h.ctx.mode = "rpc";
		h.answer = () => "no";
		assert.deepEqual(await h.tool("bash", { command: "make" }), NO_TERMINAL);
		assert.equal(h.gate.calls.length, calls, "an arm denial retains its verdict and does not call the new gate");
	} finally {
		await h.done();
	}
});

test("liveness publishes gate only for the TUI with the bridge's own hand-off", async () => {
	const gateOf = (h: Harness) => JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8")).gate;
	const tui = harness();
	await tui.start();
	assert.equal(gateOf(tui), true);
	await tui.done();
	for (const mode of ["rpc", "print"]) {
		const h = harness();
		h.ctx.mode = mode;
		await h.start();
		assert.equal(gateOf(h), undefined, mode);
		await h.done();
	}
	const host = hostHarness({ busy: () => false, send() {} });
	await host.start();
	assert.equal(gateOf(host), undefined, "host deliver seam");
	await host.done();
});

// Guard table, row "read-only built-ins": pi's own read, grep, find and ls
// run with no dialog.
test("guard: pi's own read-only built-ins pass with no dialog", async () => {
	const h = await granted();
	try {
		for (const name of ["read", "grep", "find", "ls"]) assert.equal(await h.tool(name, { path: "." }), undefined, name);
		assert.equal(h.dialogs.length, 0);
	} finally {
		await h.done();
	}
});

// Guard table, row "read replaced": an extension can register a tool under a
// built-in's name; provenance, not the name, exempts a call.
test("guard: read replaced by an extension asks, as an extension's tool", async () => {
	const h = await granted();
	try {
		h.tools[0] = { name: "read", sourceInfo: { source: "local", path: "/ext/read.ts" } };
		h.answer = () => "no";
		assert.deepEqual(await h.tool("read", { path: "." }), DENIED);
		assert.equal(h.dialogs[0].title, askTitle("read", { path: "." }, true));
	} finally {
		await h.done();
	}
});

// Guard table, the typed answer: only yes, after trimming spaces and
// lowering case, runs a call. A short or foreign yes, text typed ahead into
// the dialog, Enter alone, Escape, a throwing dialog and an aborted run
// block it.
test("guard: only a typed yes runs the call", async () => {
	const h = await granted();
	try {
		for (const yes of ["yes", " Yes "]) {
			h.answer = () => yes;
			assert.equal(await h.tool("bash", { command: "rm -rf build" }), undefined, JSON.stringify(yes));
		}
		const answers: [string, () => string | undefined][] = [
			["y", () => "y"],
			["j", () => "j"],
			["Enter alone", () => ""],
			["typed ahead", () => "please adjust the build"],
			["Escape", () => undefined],
			[
				"throw",
				() => {
					throw new Error("dialog broke");
				},
			],
		];
		for (const [name, fn] of answers) {
			h.answer = fn;
			assert.deepEqual(await h.tool("bash", { command: "rm -rf build" }), DENIED, name);
		}
		h.answer = () => "yes";
		h.ctx.signal = AbortSignal.abort();
		assert.deepEqual(await h.tool("bash", { command: "rm -rf build" }), DENIED, "aborted");
		assert.equal(h.dialogs.length, 9);
	} finally {
		await h.done();
	}
});

// A pi host without the optional title measurer can still serve ordinary requests.
test("guard: an unavailable TUI package refuses only the call that needs measurement", async (t) => {
	const hooks = registerHooks({
		resolve(specifier, context, nextResolve) {
			if (specifier === "@earendil-works/pi-tui") throw new Error("pi-tui unavailable in this host");
			return nextResolve(specifier, context);
		},
	});
	t.after(() => hooks.deregister());
	const h = harness(undefined, undefined, await freshBridge());
	try {
		await h.start();
		h.publish(REF, "ordinary request", h.generation());
		await h.waitFor(() => h.sent.length === 1);
		assert.equal(h.sent[0].content, "ordinary request");
		await h.emit("message_start", userMessage("ordinary request"));
		await h.emit("message_end", assistantMessage("done"));
		await h.emit("agent_before_settle", { outcome: "completed" });
		await h.emit("agent_settled", { aborted: false });
		assert.equal(h.events(REF).at(-1)?.event, "completed");
		h.publish(OTHER, "guarded request", h.generation(), GRANTED);
		await h.waitFor(() => h.sent.length === 2);
		assert.deepEqual(await h.tool("bash", { command: "pwd" }), {
			block: true, reason: "This pi cannot measure the approval dialog; a task that needs this call must be sent with a signature.",
		});
		assert.equal(h.dialogs.length, 0);
	} finally {
		await h.done();
	}
});

// Guard table, rows "rpc" and "print": with no terminal there is nobody to
// ask, so the call is blocked and no dialog opens.
test("guard: a session that is not tui blocks the call with no dialog", async () => {
	const h = await granted();
	try {
		for (const mode of ["rpc", "print"]) {
			h.ctx.mode = mode;
			assert.deepEqual(await h.tool("bash", { command: "make" }), NO_TERMINAL, mode);
		}
		assert.equal(h.dialogs.length, 0);
	} finally {
		await h.done();
	}
});

// Guard table, rows "nested call", "an extension's tool", "the dialog text":
// every call is shown as the JSON of its whole input, and a tool that is not
// pi's own carries the extension line, a built-in extension's tool too.
test("guard: nested calls and extension tools ask, showing the whole input", async () => {
	const h = await granted();
	try {
		h.tools.push({ name: "deploy", sourceInfo: { source: "local", path: "/ext/deploy.ts" } }, { name: "mcp_query", sourceInfo: { source: "builtin", path: "builtin:mcp" } });
		h.answer = () => "yes";
		const calls: [string, unknown, boolean, object][] = [
			["bash", { command: 'echo "a"\nrm x', timeout: 5 }, false, {}],
			["edit", { path: "a.go", edits: [{ oldText: "x", newText: "y" }] }, false, {}],
			["write", { path: "b.go", content: "package b\n" }, false, { parentToolCallId: "call-0" }],
			["deploy", { target: "prod", args: ["--force"] }, true, {}],
			["mcp_query", { sql: "drop table t" }, true, {}],
		];
		for (const [name, input, extension, extra] of calls) {
			assert.equal(await h.tool(name, input, extra), undefined, name);
			assert.equal(h.dialogs.at(-1)?.title, askTitle(name, input, extension), name);
		}
		assert.equal(h.dialogs.length, calls.length);
	} finally {
		await h.done();
	}
});

// Guard table, row "over the limit": a call the person cannot see whole is
// never offered for approval.
test("guard: a call text over 2000 characters blocks with no dialog", async () => {
	const h = await granted();
	try {
		h.answer = () => "yes";
		assert.deepEqual(await h.tool("write", { path: "big.txt", content: "x".repeat(2000) }), TOO_LONG);
		assert.equal(h.dialogs.length, 0);
	} finally {
		await h.done();
	}
});

// Guard table, row "over one screen": a call under 2000 characters that
// takes more than 20 rows at 80 columns is never offered for approval; a
// long one-line command that fits 20 rows is.
test("guard: a call text over 20 rows at 80 columns blocks with no dialog", async () => {
	const h = await granted();
	try {
		h.answer = () => "yes";
		const edits = { path: "a.go", edits: Array.from({ length: 12 }, (_, i) => ({ oldText: `a${i}`, newText: `b${i}` })) };
		assert.ok(JSON.stringify(edits, null, 1).length < 2000);
		assert.deepEqual(await h.tool("edit", edits), TOO_LONG);
		assert.equal(h.dialogs.length, 0);
		// A long ASCII argument still fits the padded title.
		const command = { command: "x".repeat(1250) };
		assert.equal(await h.tool("bash", command), undefined);
		assert.equal(h.dialogs.length, 1);
	} finally {
		await h.done();
	}
});

// Round-two review: Pi wraps wide glyphs and uses the terminal's current size.
test("guard: the call must fit the displayed cells and available terminal rows", async (t) => {
	const h = await granted();
	try {
		h.answer = () => "no";
		for (const [name, columns, rows, value, fits] of [
			["wide glyphs", 80, 40, "界".repeat(80 * 9), false],
			["wide terminal", 80, 40, "a".repeat(800), true],
			["narrow terminal", 40, 40, "a".repeat(800), false],
			["short terminal", 80, 12, "a".repeat(800), false],
			// The short bash title occupies six rows at this width.
			["exactly fits the dock", 80, 18, "pwd", true],
			["one row beyond the dock", 80, 17, "pwd", false],
			["wrapped key hints", 39, 40, "pwd", false],
		] as const) {
			await t.test(name, async () => {
				const previousColumns = process.stdout.columns;
				const previousRows = process.stdout.rows;
				const dialogs = h.dialogs.length;
				try {
					process.stdout.columns = columns;
					process.stdout.rows = rows;
					assert.deepEqual(await h.tool("bash", { command: value }), fits ? DENIED : TOO_LONG);
					assert.equal(h.dialogs.length - dialogs, fits ? 1 : 0);
				} finally {
					process.stdout.columns = previousColumns;
					process.stdout.rows = previousRows;
				}
			});
		}
	} finally {
		await h.done();
	}
});

// Guard table, row "hidden characters": a bidi override, a zero-width
// space, a C1 control and a line separator in the input or the tool name
// are shown as their escapes, never as they are.
test("guard: characters that hide or reorder text are shown escaped", async () => {
	const h = await granted();
	try {
		h.tools.push({ name: "de\u202eploy\n\u001b\t", sourceInfo: { source: "local", path: "/ext/deploy.ts" } });
		h.answer = () => "no";
		await h.tool("bash", { command: "echo a\u202eb\u200bc\u009bd\u2028e" });
		await h.tool("de\u202eploy\n\u001b\t", {});
		const titles = h.dialogs.map((d) => d.title);
		assert.ok(titles[0].includes(String.raw`echo a\u202eb\u200bc\u009bd\u2028e`), titles[0]);
		assert.ok(titles[1].includes("`de\\u202eploy\\u000a\\u001b\\u0009`"), titles[1]);
		for (const title of titles) assert.doesNotMatch(title, /[\u007f-\u009f\u2028\u2029]|\p{Cf}/u);
	} finally {
		await h.done();
	}
});

// Guard table, row "text changed by an input handler": the arm does not
// depend on a text match, so a granted message whose arm line an input
// extension removed keeps the guard for the life of the process.
test("guard: a granted message whose text an input handler changed stays guarded after it settles", async () => {
	const h = await granted(false);
	try {
		await h.emit("message_start", userMessage("remote task, rewritten by an input extension"));
		h.answer = () => "no";
		assert.deepEqual(await h.tool("bash", { command: "make" }), DENIED);
		await h.emit("agent_settled", { aborted: false });
		await typed(h);
		assert.deepEqual(await h.tool("bash", { command: "make" }), DENIED);
		assert.equal(h.dialogs[1].title, mayStillTitle("bash", { command: "make" }));
		assert.equal(guardOf(h)?.arms.length, 1);
	} finally {
		await h.done();
	}
});

// Guard table, row "the person's prompt with the request's text": text
// equality alone cannot tell it from the granted message; the arm line can.
test("guard: the person's prompt with the request's text and no arm line tags and ends nothing", async () => {
	const h = await granted(false);
	try {
		await h.emit("message_start", userMessage("remote task"));
		await h.emit("agent_settled", { aborted: false });
		await typed(h);
		assert.equal(guardOf(h)?.arms.length, 1);
		await h.emit("message_start", userMessage(h.sent[0].content as string));
		await h.emit("agent_settled", { aborted: false });
		await typed(h);
		assert.equal(guardOf(h), null);
	} finally {
		await h.done();
	}
});

// Guard table, row "a second user message": a message the person types into
// the granted run does not lift the guard.
test("guard: a second user message in the run does not end the guard", async () => {
	const h = await granted();
	try {
		await h.emit("message_start", userMessage("also fix the tests"));
		h.answer = () => "no";
		assert.deepEqual(await h.tool("bash", { command: "make test" }), DENIED);
		assert.equal(guardOf(h)?.arms.length, 1);
	} finally {
		await h.done();
	}
});

// Guard table, rows "pending message" and "settle before the start".
test("guard: a settle with a pending message, or before the granted message started, does not end it", async () => {
	const early = await granted(false);
	try {
		await early.emit("agent_settled", { aborted: false });
		await typed(early);
		assert.equal(guardOf(early)?.arms.length, 1);
	} finally {
		await early.done();
	}
	const h = await granted();
	try {
		h.state.pending = true;
		await h.emit("agent_settled", { aborted: false });
		await typed(h);
		assert.equal(guardOf(h)?.arms.length, 1);
		h.state.pending = false;
		await h.emit("agent_settled", { aborted: false });
		await typed(h);
		assert.equal(guardOf(h), null);
	} finally {
		await h.done();
	}
});

// Guard table, rows "after the settle": a settled granted run keeps the
// guard for a run that no person typed, such as one an extension starts or
// steering typed during the run; the person's next typed prompt ends it.
test("guard: the guard ends at the person's next typed prompt after the granted run settled", async () => {
	const h = await granted();
	try {
		h.answer = () => "no";
		await typed(h, { streamingBehavior: "steer" });
		await h.emit("agent_settled", { aborted: false });
		assert.deepEqual(await h.tool("bash", { command: "make" }), DENIED, "after the settle, nothing typed");
		await h.emit("input", { text: "next step", source: "extension" });
		assert.deepEqual(await h.tool("bash", { command: "make" }), DENIED, "an extension's input");
		await h.emit("agent_start");
		for (const streamingBehavior of ["steer", "followUp"]) {
			await typed(h, { streamingBehavior });
			assert.deepEqual(await h.tool("bash", { command: "pwd" }), DENIED, streamingBehavior);
		}
		assert.equal(guardOf(h)?.arms.length, 1);
		await h.emit("agent_settled", { aborted: false });
		await typed(h);
		assert.equal(await h.tool("bash", { command: "make" }), undefined, "the person's typed prompt");
		assert.equal(guardOf(h), null);
	} finally {
		await h.done();
	}
});

// Guard table, row "another session's settle": an arm advances and ends
// only by events of the session that ran its granted message, not by a
// settle and a typed prompt of another registration of the same module.
test("guard: another session of the same module does not end the arm", async () => {
	const mod = await freshBridge();
	const parent = harness(undefined, undefined, mod);
	await parent.start();
	const child = harness(undefined, parent.root, mod);
	try {
		await child.start();
		parent.publish(REF, "remote task", parent.generation(), GRANTED);
		await parent.waitFor(() => parent.sent.length === 1);
		await parent.emit("message_start", userMessage(parent.sent[0].content as string));
		await child.emit("agent_settled", { aborted: false });
		await typed(parent, { streamingBehavior: "steer" });
		parent.answer = () => "no";
		assert.deepEqual(await parent.tool("bash", { command: "pwd" }), DENIED, "child settled, parent steered");
		await parent.emit("agent_settled", { aborted: false });
		await typed(child);
		assert.deepEqual(await parent.tool("bash", { command: "pwd" }), DENIED, "parent settled, child typed");
		assert.equal(guardOf(parent)?.arms.length, 1);
	} finally {
		await child.emit("session_shutdown", { reason: "quit" });
		await parent.done();
	}
});

// Guard table, row "send throws": a hand-off that fails synchronously proves
// that nothing was delivered.
test("guard: a sendUserMessage that throws ends its arm", async () => {
	const h = harness(undefined, undefined, await freshBridge());
	await h.start();
	try {
		h.state.throwSend = true;
		h.publish(REF, "remote task", h.generation(), GRANTED);
		await h.waitFor(() => h.events(REF).length > 0);
		assert.deepEqual(h.armedAtSend, [true]);
		assert.deepEqual(h.guards(), []);
		assert.deepEqual(
			h.events(REF).map((e) => e.event),
			["failed"],
		);
		assert.equal(await h.tool("bash", { command: "make" }), undefined);
		assert.equal(h.dialogs.length, 0);
	} finally {
		await h.done();
	}
});

// Guard table, row "guard write fails": a granted request whose guard file
// cannot be written is never handed to pi.
test("guard: a guard file that cannot be written sends nothing and settles the request failed", async () => {
	const h = harness(undefined, undefined, await freshBridge());
	await h.start();
	try {
		fs.mkdirSync(path.join(h.dir, `granted-guard.${process.pid}.json`, "block"), { recursive: true });
		h.publish(REF, "remote task", h.generation(), GRANTED);
		await h.waitFor(() => h.events(REF).length > 0);
		assert.deepEqual(h.sent, []);
		assert.deepEqual(
			h.events(REF).map((e) => e.event),
			["failed"],
		);
		assert.equal(await h.tool("bash", { command: "make" }), undefined);
	} finally {
		await h.done();
	}
});

// Guard table, row "granted not a boolean": only true grants; any other
// present value that is not a boolean is refused before the receipt.
test("guard: a granted value that is not a boolean is refused invalid with nothing sent", async () => {
	for (const value of [1, "true", null]) {
		const h = harness(undefined, undefined, await freshBridge());
		await h.start();
		try {
			h.publish(REF, "remote task", h.generation(), { bridge_revision: 6, granted: value });
			await h.waitFor(() => h.events(REF).length > 0 || h.sent.length > 0);
			assert.equal(h.hasReceipt(REF), false, JSON.stringify(value));
			assert.deepEqual(
				h.events(REF).map((e) => [e.event, e.reason]),
				[["refused", "invalid"]],
				JSON.stringify(value),
			);
			assert.deepEqual(h.sent, [], JSON.stringify(value));
		} finally {
			await h.done();
		}
	}
});

// Guard table, row "reload": pi loads a new module instance on reload; it
// finds the guard file of its own process and stays guarded, untagged.
test("guard: a reload in the same process restores the guard, which a settled run then keeps", async (t) => {
	const before = await granted();
	await before.emit("session_shutdown", { reason: "reload" });
	// A wall-clock correction between loads leaves this process running.
	const wallNow = Date.now.bind(Date);
	t.mock.method(Date, "now", () => wallNow() + 5000);
	const after = harness(undefined, before.root, await freshBridge());
	try {
		await after.emit("session_start", { reason: "reload" });
		after.answer = () => "no";
		assert.deepEqual(await after.tool("bash", { command: "make" }), DENIED);
		assert.equal(after.dialogs[0].title, mayStillTitle("bash", { command: "make" }));
		await after.emit("agent_settled", { aborted: false });
		await typed(after);
		assert.deepEqual(await after.tool("bash", { command: "make" }), DENIED);
		assert.equal(guardOf(after)?.arms.length, 1);
	} finally {
		await after.done();
		await before.done();
	}
});

// Guard table, row "a reused pid": a guard file named for this pid whose
// process start is not this process's was left by an earlier process with
// the same pid. It is removed and arms nothing; with this process's start
// it restores.
test("guard: a guard file of an earlier process with this pid is removed and arms nothing", async () => {
	const started = Math.round(performance.timeOrigin) / 1000;
	for (const [name, at, armed] of [
		["earlier process", started - 3600, false],
		["this process", started, true],
		["missing origin", undefined, true],
		["unreadable origin", "unknown", true],
	] as const) {
		const root = fs.mkdtempSync(path.join(os.tmpdir(), "amq-pi-bridge-"));
		const dir = path.join(root, "agents", "pi-seat", "extensions", "pi-bridge");
		fs.mkdirSync(dir, { recursive: true });
		const file = path.join(dir, `granted-guard.${process.pid}.json`);
		fs.writeFileSync(file, JSON.stringify({ pid: process.pid, started: at, arms: [{ arm: "b".repeat(32), ref: REF, armed_at: "2000-01-01T00:00:00.000Z" }] }), { mode: 0o600 });
		const h = harness(undefined, root, await freshBridge());
		await h.start();
		try {
			h.answer = () => "no";
			assert.deepEqual(await h.tool("bash", { command: "ls" }), armed ? DENIED : undefined, name);
			assert.equal(fs.existsSync(file), armed, name);
		} finally {
			await h.done();
			fs.rmSync(root, { recursive: true, force: true });
		}
	}
});

// Guard table, row "another pid's file": it belongs to another pi process.
test("guard: another process's guard file is not read, changed or obeyed", async () => {
	const other = process.pid + 1;
	const root = fs.mkdtempSync(path.join(os.tmpdir(), "amq-pi-bridge-"));
	const dir = path.join(root, "agents", "pi-seat", "extensions", "pi-bridge");
	fs.mkdirSync(dir, { recursive: true });
	const file = path.join(dir, `granted-guard.${other}.json`);
	const body = JSON.stringify({ pid: other, arms: [{ arm: "a".repeat(32), ref: REF, armed_at: "2000-01-01T00:00:00.000Z" }] });
	fs.writeFileSync(file, body, { mode: 0o600 });
	const mtime = fs.statSync(file).mtimeMs;
	const h = harness(undefined, root, await freshBridge());
	await h.start();
	try {
		assert.equal(await h.tool("bash", { command: "make" }), undefined);
		assert.equal(h.dialogs.length, 0);
		await h.emit("session_shutdown", { reason: "quit" });
		assert.equal(fs.readFileSync(file, "utf8"), body);
		assert.equal(fs.statSync(file).mtimeMs, mtime);
	} finally {
		fs.rmSync(root, { recursive: true, force: true });
	}
});

// Guard table, row "two pids on one mailbox": the guard is the executing
// process's, not the mailbox's.
test("guard: two pi processes on one mailbox each keep their own guard", async () => {
	const other = process.pid + 1;
	const served = await granted();
	const held = harness(undefined, served.root, await freshBridge(other));
	try {
		await held.start();
		assert.equal(held.notices.length, 1); // held off: the first pi serves the mailbox
		assert.equal(await held.tool("bash", { command: "make" }), undefined);
		assert.equal(held.dialogs.length, 0);
		served.answer = () => "no";
		assert.deepEqual(await served.tool("bash", { command: "make" }), DENIED);
		await held.emit("session_shutdown", { reason: "quit" });
		assert.deepEqual(served.guards(), [`granted-guard.${process.pid}.json`]);
	} finally {
		await served.done();
	}
});

// Guard table, rows "two arms" and "a second send that throws": each
// granted task ends only its own arm.
test("guard: a second granted task ends only its own arm", async () => {
	for (const throws of [false, true]) {
		const h = await granted(false); // the first task's arm line was removed: no tag
		try {
			const first = guardOf(h)?.arms[0].arm;
			await h.emit("session_start", { reason: "new" });
			h.state.throwSend = throws;
			h.publish(OTHER, "second task", h.generation(), GRANTED);
			await h.waitFor(() => h.sent.length === 2 || h.events(OTHER).length > 0);
			if (!throws) {
				assert.equal(guardOf(h)?.arms.length, 2);
				await h.emit("message_start", userMessage(h.sent[1].content as string));
				await h.emit("agent_settled", { aborted: false });
				await typed(h);
			}
			assert.deepEqual(
				guardOf(h)?.arms.map((a) => a.arm),
				[first],
				throws ? "send throws" : "settled",
			);
			h.answer = () => "no";
			assert.deepEqual(await h.tool("bash", { command: "make" }), DENIED);
		} finally {
			await h.done();
		}
	}
});

// Guard table, row "displacement": a bridge that loses its mailbox keeps the
// guard of the run it handed off.
test("guard: displacement of the mailbox during the run keeps the guard", async () => {
	const h = await granted();
	try {
		const other = { protocol: "amq:pi-bridge:v1", live: true, at: new Date().toISOString(), pid: 4242, surface: "tui", session_generation: "other-generation", bridge_revision: 6 };
		fs.writeFileSync(path.join(h.dir, "bridge.liveness"), JSON.stringify(other));
		await h.waitFor(() => h.notices.length === 1);
		assert.match(h.notices[0], /no longer serves Buzz requests/);
		h.answer = () => "no";
		assert.deepEqual(await h.tool("bash", { command: "make" }), DENIED);
	} finally {
		await h.done();
	}
});

// Guard table, row "no granted": a request without the field changes nothing.
test("guard: a request with an absent or false granted field arms nothing", async () => {
	for (const fields of [{}, { granted: false }]) {
		const h = harness(undefined, undefined, await freshBridge());
		await h.start();
		try {
			h.publish(REF, "remote task", h.generation(), { bridge_revision: 6, ...fields });
			await h.waitFor(() => h.sent.length === 1);
			assert.equal(h.sent[0].content, "remote task");
			assert.deepEqual(h.guards(), []);
			assert.equal(await h.tool("bash", { command: "make" }), undefined);
			assert.equal(h.state.lookups, 0);
		} finally {
			await h.done();
		}
	}
});

// Guard table, rows "rpc", "revision 5", "host deliver seam": a bridge that
// cannot guard the run refuses the granted request before its receipt.
test("guard: a granted request that the bridge cannot guard is refused with nothing sent", async () => {
	const cases: [string, () => Harness, Record<string, unknown>, string][] = [
		[
			"rpc",
			() => {
				const h = harness();
				h.ctx.mode = "rpc";
				return h;
			},
			GRANTED,
			"unsupported",
		],
		["revision 5", () => harness(), { bridge_revision: 5, granted: true }, "revision"],
		["host deliver seam", () => hostHarness({ busy: () => false, send: () => assert.fail("a granted request reached the host") }), GRANTED, "unsupported"],
	];
	for (const [name, make, fields, reason] of cases) {
		const h = make();
		await h.start();
		try {
			h.publish(REF, "remote task", h.generation(), fields);
			await h.waitFor(() => h.events(REF).length > 0);
			assert.deepEqual(
				h.events(REF).map((e) => [e.event, e.reason]),
				[["refused", reason]],
				name,
			);
			assert.deepEqual(h.sent, [], name);
			assert.equal(h.hasReceipt(REF), false, name);
			assert.deepEqual(h.guards(), [], name);
		} finally {
			await h.done();
		}
	}
});

// The wake doorbell exchange (revision 7): the wake writes one request file
// under doorbell/ and races the bridge for the attempt's single decision
// file. A claim shows the fixed line as a visible custom message that
// starts one turn; a matching message_start is the acceptance result.

// doorbell publishes one wake doorbell request for the attempt.
function doorbell(h: ReturnType<typeof harness>, attempt: string, fields: Record<string, unknown> = {}) {
	const file = path.join(h.dir, "doorbell", `${attempt}.json`);
	const request = {
		protocol: "amq:pi-bridge:v1",
		op: "doorbell",
		attempt,
		generation: h.generation(),
	// The pid the wake names is the pi process this request is for; the
// extension serves only its own.
	pid: process.pid,
		deadline: new Date(Date.now() + 30_000).toISOString(),
		...fields,
	};
	fs.mkdirSync(path.dirname(file), { recursive: true });
	const tmp = `${file}.tmp-test`;
	fs.writeFileSync(tmp, JSON.stringify(request));
	fs.renameSync(tmp, file);
}

// doorbellDecision reads the attempt's decision file, null when absent.
function doorbellDecision(h: ReturnType<typeof harness>, attempt: string): Record<string, unknown> | null {
	try {
		return JSON.parse(fs.readFileSync(path.join(h.dir, "doorbell", `${attempt}.decision.json`), "utf8"));
	} catch {
		return null;
	}
}

// doorbellMessageStart is the message_start event pi emits for the custom
// doorbell entry: a machine role carries customType, content, display and
// details at the top level of the message, the shape real pi builds for a
// custom entry (pi core agent-session.ts, sendCustomMessage).
function doorbellMessageStart(attempt: string, generation: string, content = DOORBELL_LINE, role = "custom") {
	return {
		message: { role, customType: "amq-doorbell", content, display: true, details: { attempt, generation } },
	};
}

// Field regression: a wake claimed its first doorbell before pi had selected
// a model, and recorded presentation although no turn could start.
test("the first doorbell stays closed until pi has a model", async () => {
	const h = harness();
	h.ctx.model = undefined;
	await h.start();
	try {
		assert.equal(JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8")).doorbell, false);
		doorbell(h, "attempt-startup");
		await new Promise((resolve) => setTimeout(resolve, 250));
		assert.equal(doorbellDecision(h, "attempt-startup"), null);
		assert.deepEqual(h.customSent, []);
		assert.deepEqual(h.sent, []);

		h.ctx.model = { provider: "test", id: "model" };
		await h.emit("model_select", { model: h.ctx.model, previousModel: undefined, source: "set" });
		assert.equal(JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8")).doorbell, true);
		await h.waitFor(() => doorbellDecision(h, "attempt-startup") !== null);
		assert.equal(doorbellDecision(h, "attempt-startup")?.decision, "claimed");
		assert.equal(h.customSent.length, 1);
		await h.emit("message_start", doorbellMessageStart("attempt-startup", h.generation()));
		const result = JSON.parse(fs.readFileSync(path.join(h.dir, "doorbell", "attempt-startup.result.json"), "utf8"));
		assert.equal(result.accepted, true);
	} finally {
		await h.done();
	}
});

// Regression from review of the readiness gate: a displaced pi must not
// overwrite the replacement owner's liveness when its model changes.
test("a displaced pi model change cannot overwrite the new owner", async () => {
	const h = harness();
	await h.start();
	try {
		const replacement = {
			protocol: "amq:pi-bridge:v1",
			live: true,
			at: new Date().toISOString(),
			pid: 4242,
			surface: "tui",
			session_generation: "replacement-generation",
			bridge_revision: 9,
			doorbell: true,
		};
		const file = path.join(h.dir, "bridge.liveness");
		fs.writeFileSync(file, JSON.stringify(replacement));
		h.ctx.model = { provider: "test", id: "changed-model" };
		await h.emit("model_select", { model: h.ctx.model, previousModel: undefined, source: "set" });
		const current = JSON.parse(fs.readFileSync(file, "utf8"));
		assert.equal(current.session_generation, "replacement-generation");
		assert.match(h.notices.join("\n"), /no longer serves Buzz requests/);
	} finally {
		await h.done();
	}
});

test("the doorbell is claimed, shown once as the visible custom message, and accepted by its message_start", async () => {
	const h = harness();
	await h.start();
	try {
		// Review of the doorbell scan: a file with the body null threw and
		// stopped every doorbell whose name sorts after it.
		fs.mkdirSync(path.join(h.dir, "doorbell"), { recursive: true });
		fs.writeFileSync(path.join(h.dir, "doorbell", "attempt-0.json"), "null");
		doorbell(h, "attempt-1");
		await h.waitFor(() => doorbellDecision(h, "attempt-1") !== null);
		assert.deepEqual(doorbellDecision(h, "attempt-1")?.decision, "claimed");
		assert.deepEqual(h.sent, [], "a claim never types into pi");
		assert.equal(h.customSent.length, 1);
		assert.deepEqual(h.customSent[0].content, {
			customType: "amq-doorbell",
			content: DOORBELL_LINE,
			display: true,
			details: { attempt: "attempt-1", generation: h.generation() },
		});
		assert.deepEqual(h.customSent[0].options, { triggerTurn: true, deliverAs: "followUp" });
		// Idle submissions route through pi's start path, not its busy followUp queue.
		assert.equal(JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8")).queued_doorbell, undefined);
		// The acceptance result exists only after the matching message_start.
		assert.equal(fs.existsSync(path.join(h.dir, "doorbell", "attempt-1.result.json")), false);
		await h.emit("message_start", doorbellMessageStart("attempt-1", h.generation()));
		const result = JSON.parse(fs.readFileSync(path.join(h.dir, "doorbell", "attempt-1.result.json"), "utf8"));
		assert.equal(result.accepted, true);
		assert.equal(result.attempt, "attempt-1");
		// One start: a second message_start publishes nothing new.
		await h.emit("message_start", doorbellMessageStart("attempt-1", h.generation()));
	} finally {
		await h.done();
	}
});

test("an accepted doorbell attests its turn running until the turn ends", async (t) => {
	t.mock.timers.enable({ apis: ["Date", "setInterval"], now: Date.now() });
	const h = harness();
	await h.start();
	try {
		doorbell(h, "attempt-turn");
		t.mock.timers.tick(250);
		assert.equal(doorbellDecision(h, "attempt-turn")?.decision, "claimed");
		await h.emit("message_start", doorbellMessageStart("attempt-turn", h.generation()));
		const turnFile = path.join(h.dir, "doorbell", "attempt-turn.turn.json");
		const running = JSON.parse(fs.readFileSync(turnFile, "utf8"));
		assert.equal(running.phase, "running");
		assert.equal(running.attempt, "attempt-turn");
		assert.equal(running.generation, h.generation());
		assert.ok(running.updatedAt.length > 0);
		// 03wb: one tool call can outlast the turn stamp without an iteration ending.
		t.mock.timers.tick(2000);
		const heartbeat = JSON.parse(fs.readFileSync(turnFile, "utf8"));
		assert.equal(heartbeat.phase, "running");
		assert.ok(Date.parse(heartbeat.updatedAt) > Date.parse(running.updatedAt), "heartbeat must renew the running turn");
		await h.emit("turn_end", {});
		// pi emits turn_end per model/tool iteration: a tool call inside the
		// doorbell's work refreshes the attestation and never ends it. The
		// run's settle is the real end.
		await h.emit("turn_end", {});
		const stillRunning = JSON.parse(fs.readFileSync(turnFile, "utf8"));
		assert.equal(stillRunning.phase, "running");
		assert.ok(Date.parse(stillRunning.updatedAt) >= Date.parse(running.updatedAt));
		await h.emit("agent_end", { messages: [] });
		t.mock.timers.tick(4000);
		assert.deepEqual(JSON.parse(fs.readFileSync(turnFile, "utf8")), stillRunning, "heartbeat after agent_end must let the turn stamp expire");
		await h.emit("agent_settled", { aborted: false });
		const ended = JSON.parse(fs.readFileSync(turnFile, "utf8"));
		assert.equal(ended.phase, "ended");
		// A later user turn runs with no attestation of its own.
		await h.emit("turn_end", {});
		assert.equal(JSON.parse(fs.readFileSync(turnFile, "utf8")).phase, "ended");
	} finally {
		await h.done();
	}
});

test("a busy seat refuses an older wake's doorbell (no revision 9) before dispatch and sends nothing", async () => {
	const h = harness();
	await h.start();
	try {
		h.state.idle = false;
		doorbell(h, "attempt-2");
		await h.waitFor(() => doorbellDecision(h, "attempt-2") !== null);
		assert.equal(doorbellDecision(h, "attempt-2")?.decision, "refused");
		assert.ok(String(doorbellDecision(h, "attempt-2")?.reason).length > 0);
		assert.deepEqual(h.customSent, []);
		assert.deepEqual(h.sent, []);
	} finally {
		await h.done();
	}
});

test("a busy host refuses a doorbell with bounded visible detail and sends nothing", async () => {
	const h = hostHarness({ busy: () => `paused by the operator\nnext line\u0007 ${"x".repeat(220)}`, send: () => assert.fail("a busy doorbell reached the host") });
	await h.start();
	try {
		h.state.idle = false;
		doorbell(h, "attempt-2", { bridge_revision: 9 });
		await h.waitFor(() => doorbellDecision(h, "attempt-2") !== null);
		const decision = doorbellDecision(h, "attempt-2");
		assert.equal(decision?.decision, "refused");
		assert.equal(decision?.reason, "pi is busy with other work");
		assert.match(String(decision?.detail), /^paused by the operator next line\\u0007 /);
		assert.equal(Buffer.byteLength(String(decision?.detail), "utf8"), 200);
		assert.equal(String(decision?.detail).includes("\n"), false);
		assert.deepEqual(h.customSent, []);
		assert.deepEqual(h.sent, []);
	} finally {
		await h.done();
	}
});


test("a boolean host busy refusal has no duplicate detail", async () => {
	const h = hostHarness({ busy: () => true, send: () => assert.fail("a busy doorbell reached the host") });
	await h.start();
	try {
		doorbell(h, "attempt-boolean-busy");
		await h.waitFor(() => doorbellDecision(h, "attempt-boolean-busy") !== null);
		const decision = doorbellDecision(h, "attempt-boolean-busy");
		assert.equal(decision?.reason, "pi is busy with other work");
		assert.equal(decision?.detail, undefined);
	} finally {
		await h.done();
	}
});

test("a thrown host busy error is bounded visible one-line detail", async () => {
	const h = hostHarness({ busy: () => { throw new Error(`paused\nnext\u0007 ${"x".repeat(220)}`); }, send: () => assert.fail("a busy doorbell reached the host") });
	await h.start();
	try {
		doorbell(h, "attempt-thrown-busy");
		await h.waitFor(() => doorbellDecision(h, "attempt-thrown-busy") !== null);
		const decision = doorbellDecision(h, "attempt-thrown-busy");
		assert.equal(decision?.reason, "pi is busy with other work");
		assert.match(decision?.detail ?? "", /^deliver\.busy: Error: paused next/);
		assert.ok(!String(decision?.detail).includes("\n"));
		assert.ok(Buffer.byteLength(decision?.detail ?? "", "utf8") <= 200);
	} finally {
		await h.done();
	}
});

test("a remote request in flight keeps the stable busy reason and names its cause", async () => {
	let report: ((outcome: AmqOutcome) => void) | undefined;
	const h = hostHarness({ busy: () => false, send: (_ctx, _request, r) => { report = r; } });
	await h.start();
	try {
		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => report !== undefined);
		doorbell(h, "attempt-inflight");
		await h.waitFor(() => doorbellDecision(h, "attempt-inflight") !== null);
		const decision = doorbellDecision(h, "attempt-inflight");
		assert.equal(decision?.reason, "pi is busy with other work");
		assert.equal(decision?.detail, "another remote request is in flight");
		report?.({ event: "refused", reason: "test complete" });
	} finally {
		await h.done();
	}
});

function publishUrgentSteer(h: ReturnType<typeof harness>, cohort: string, generation: string, attempt = "doorbell-1", ids = ["urgent-1"]): string {
	const dir = path.join(h.dir, "urgent-steer", generation);
	fs.mkdirSync(dir, { recursive: true });
	const file = path.join(dir, `${cohort}.json`);
	fs.writeFileSync(file, JSON.stringify({ protocol: "amq:pi-bridge:v1", op: "urgent_steer", generation, doorbell_attempt: attempt, message_ids: ids, bridge_revision: 10, held_reason: "manual amq drain remains available" }), { flag: "wx" });
	return dir;
}

// urgentMessageStart is the message_start pi emits for the urgent line, in the
// same flat custom shape as the doorbell's.
const urgentMessageStart = (cohort: string, generation: string) => ({
	message: { role: "custom", customType: "amq-urgent-steer", content: URGENT_STEER_LINE, display: true, details: { cohort, generation } },
});

// startRun and settleRun are one agent run in pi 1.11.0's order (core
// agent-session.ts _startRun and _emitAgentSettled): pi is busy before
// agent_start, and idle again before agent_settled.
async function startRun(h: ReturnType<typeof harness>): Promise<void> {
	h.state.idle = false;
	await h.emit("agent_start");
}

async function settleRun(h: ReturnType<typeof harness>, aborted = false): Promise<void> {
	h.state.idle = true;
	await h.emit("agent_settled", { aborted });
}

// endStep is the end of one model step and its tools, where the bridge hands the
// urgent line to pi.
const endStep = (h: ReturnType<typeof harness>) => h.emit("turn_end", toolUseMessage("a tool"));

// urgentLines are the cohorts of the urgent lines handed to pi, in order.
const urgentLines = (h: ReturnType<typeof harness>) =>
	h.customSent.map((m) => m.content as { customType: string; details: { cohort?: string } }).filter((m) => m.customType === "amq-urgent-steer").map((m) => m.details.cohort);

// drainMail leaves the receipts that a drain of this seat writes.
function drainMail(h: ReturnType<typeof harness>, ...ids: string[]): void {
	const dir = path.join(h.root, "agents", "pi-seat", "receipts");
	fs.mkdirSync(dir, { recursive: true });
	for (const id of ids) fs.writeFileSync(path.join(dir, `${id}__pi-seat__drained.json`), "{}");
}

async function publishUrgentSteerAfterDoorbell(h: ReturnType<typeof harness>, attempt = "doorbell-1"): Promise<string> {
	const generation = h.generation();
	doorbell(h, attempt, { bridge_revision: 9, generation });
	await h.waitFor(() => doorbellDecision(h, attempt)?.decision === "claimed");
	publishUrgentSteer(h, "a24a7f55f278dd49", generation, attempt);
	await endStep(h);
}

test("jxiy: an unclaimed urgent record does not steer", async () => {
	const h = harness();
	await h.start();
	try {
		await startRun(h);
		const dir = publishUrgentSteer(h, "a24a7f55f278dd49", h.generation());
		await endStep(h);
		assert.deepEqual(h.sent, []);
		assert.deepEqual(h.customSent, []);
		assert.equal(fs.existsSync(path.join(dir, "a24a7f55f278dd49.result.json")), false);
	} finally {
		await h.done();
	}
});

test("jxiy: urgent steering is one-shot and matches its own message_start", async () => {
	const h = harness();
	await h.start();
	try {
		await startRun(h);
		const generation = h.generation();
		doorbell(h, "doorbell-1", { bridge_revision: 9, generation });
		await h.waitFor(() => h.customSent.length === 1);
		const dir = publishUrgentSteer(h, "a24a7f55f278dd49", h.generation());
		await endStep(h);
		assert.deepEqual(h.customSent[1], {
			content: { customType: "amq-urgent-steer", content: URGENT_STEER_LINE, display: true, details: { cohort: "a24a7f55f278dd49", generation } },
			options: { deliverAs: "steer" },
		});
		assert.deepEqual(h.sent, []);
		assert.equal(h.state.aborts, 0);
		assert.equal(JSON.parse(fs.readFileSync(path.join(dir, "a24a7f55f278dd49.result.json"), "utf8")).submitted_at.length > 0, true);
		await h.emit("message_start", userMessage(URGENT_STEER_LINE));
		await h.emit("message_start", urgentMessageStart("0000000000000000", generation));
		await h.emit("message_start", urgentMessageStart("a24a7f55f278dd49", "another-generation"));
		assert.equal(fs.existsSync(path.join(dir, "a24a7f55f278dd49.observed.json")), false);
		await h.emit("message_start", urgentMessageStart("a24a7f55f278dd49", generation));
		assert.equal(fs.existsSync(path.join(dir, "a24a7f55f278dd49.observed.json")), true);
		await h.emit("agent_start");
		await endStep(h);
		assert.equal(h.customSent.length, 2);
	} finally {
		await h.done();
	}
});

test("jxiy: a session change cannot redeliver an uncertain urgent steer", async () => {
	const h = harness();
	await h.start();
	try {
		await startRun(h);
		await publishUrgentSteerAfterDoorbell(h);
		const steers = () => h.customSent.filter((m) => (m.content as { customType?: string }).customType === "amq-urgent-steer").length;
		assert.equal(steers(), 1);
		await h.emit("session_start", { reason: "new" });
		await startRun(h);
		await publishUrgentSteerAfterDoorbell(h, "doorbell-2");
		assert.equal(steers(), 2);
		assert.equal(h.state.aborts, 0);
		h.publish(REF, "remote task", h.generation());
		await h.waitFor(() => h.events(REF).length > 0);
		assert.deepEqual(h.events(REF).map((e) => [e.event, e.reason]), [["refused", "busy"]]);
	} finally {
		await h.done();
	}
});

test("a host with busyDoorbell gets the queued doorbell and one urgent line while its request runs", async () => {
	let report: ((outcome: AmqOutcome) => void) | undefined;
	let paused = true;
	const h = hostHarness({ busy: () => paused, send: (_ctx, _request, r) => { report = r; } }, { busyDoorbell: true });
	await h.start();
	try {
		const generation = h.generation();
		const live = () => JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8"));
		assert.equal(live().urgent_steer, 10);
		// A doorbell in an idle pi starts a turn; the host still decides that.
		doorbell(h, "attempt-paused", { bridge_revision: 9 });
		await h.waitFor(() => doorbellDecision(h, "attempt-paused") !== null);
		assert.equal(doorbellDecision(h, "attempt-paused")?.decision, "refused");
		paused = false;

		h.publish(REF, "remote task", generation);
		await h.waitFor(() => report !== undefined);
		report?.({ event: "started" });
		await startRun(h);
		await h.emit("message_start", userMessage("remote task"));
		doorbell(h, "doorbell-1", { bridge_revision: 9 });
		await h.waitFor(() => h.customSent.length === 1);
		const dir = publishUrgentSteer(h, "a24a7f55f278dd49", generation);
		await endStep(h);
		assert.deepEqual(h.customSent.map((m) => (m.content as { customType: string }).customType), ["amq-doorbell", "amq-urgent-steer"]);
		assert.equal(live().queued_doorbell?.attempt, "doorbell-1");

		await h.emit("message_start", urgentMessageStart("a24a7f55f278dd49", generation));
		assert.equal(fs.existsSync(path.join(dir, "a24a7f55f278dd49.observed.json")), true);
		await h.emit("message_end", assistantMessage("pi's own text"));
		await h.emit("message_start", doorbellMessageStart("doorbell-1", generation));
		assert.equal(live().queued_doorbell, undefined);
		await h.emit("agent_settled", { aborted: true });
		assert.equal(h.customSent.length, 2);
		assert.deepEqual(h.sent, []);
		assert.deepEqual(h.events(REF).map((e) => e.event), ["started"]);
		report?.({ event: "completed", text: "HOST RESULT" });
		assert.deepEqual(h.events(REF).map((e) => [e.event, e.text]), [["started", undefined], ["completed", "HOST RESULT"]]);
	} finally {
		await h.done();
	}
});

// Review of the urgent line's custom form: pi runs a queued doorbell in the
// same run as the request before it, so the request took the mail turn's text
// or its abort as its own outcome.
const modelError = { message: { role: "assistant", content: [], stopReason: "error", errorMessage: "model unavailable" } };
for (const [name, line, last, want] of [
	["doorbell after the answer", "doorbell", assistantMessage("the answer"), ["completed", "the answer", undefined]],
	["urgent line after the answer", "urgent", assistantMessage("the answer"), ["completed", "the answer", undefined]],
	// pi starts a queued doorbell after agent_end, before agent_before_settle.
	["doorbell after a failed run", "doorbell", modelError, ["failed", undefined, "model unavailable"]],
	["doorbell after a run that a tool ended", "doorbell", toolUseMessage("handed off"), ["completed", "handed off", undefined]],
	// pi starts the urgent line in an automatic retry; the request goes on.
	["urgent line in a retry", "urgent", modelError, ["completed", "answer after the retry", undefined]],
] as const) {
	test(`a remote request keeps its own outcome: ${name}`, async () => {
		const h = harness();
		await h.start();
		try {
			const generation = h.generation();
			h.publish(REF, "remote task", generation);
			await h.waitFor(() => h.sent.length === 1);
			await startRun(h);
			await h.emit("message_start", userMessage("remote task"));
			await h.emit("message_end", toolUseMessage("looking"));
			doorbell(h, "doorbell-1", { bridge_revision: 9 });
			await h.waitFor(() => h.customSent.length === 1);
			publishUrgentSteer(h, "a24a7f55f278dd49", generation);
			await endStep(h);
			assert.equal(h.customSent.length, 2);
			const urgent = urgentMessageStart("a24a7f55f278dd49", generation);
			if (line === "doorbell") {
				// In the middle of the run the urgent line decides nothing.
				await h.emit("message_start", urgent);
				assert.deepEqual(h.events(REF).map((e) => e.event), ["started"]);
			}
			await h.emit("message_end", last);
			if (last === modelError) await h.emit("agent_end", { messages: [modelError.message] });
			await h.emit("message_start", line === "doorbell" ? doorbellMessageStart("doorbell-1", generation) : urgent);
			if (line === "urgent" && last === modelError) {
				await h.emit("message_end", assistantMessage("answer after the retry"));
				await h.emit("message_start", doorbellMessageStart("doorbell-1", generation));
			}
			await h.emit("message_end", assistantMessage("mail turn text"));
			await h.emit("agent_settled", { aborted: true });
			assert.deepEqual(h.events(REF).slice(1).map((e) => [e.event, e.text, e.error]), [want]);
		} finally {
			await h.done();
		}
	});
}

// Review of the busy host, finding 1: pi clears its queues on Esc, and the
// dropped urgent line then blocked every later one. The order is pi 1.11.0's
// for Esc (clearQueue, abort, agent_settled) and for /compact, which aborts
// but keeps the queues, so the old line starts in the next run.
test("an urgent line that never started does not block the next one", async () => {
	const h = harness();
	await h.start();
	try {
		const generation = h.generation();
		const [first, second] = ["a24a7f55f278dd49", "b35b8a66a389ee50"];
		const steers = () => urgentLines(h);
		await startRun(h);
		doorbell(h, "doorbell-1", { bridge_revision: 9 });
		await h.waitFor(() => h.customSent.length === 1);
		const dir = publishUrgentSteer(h, first, generation);
		await endStep(h);
		assert.deepEqual(steers(), [first]);
		await settleRun(h, true);

		await startRun(h);
		doorbell(h, "doorbell-2", { bridge_revision: 9 });
		await h.waitFor(() => h.customSent.length === 3);
		publishUrgentSteer(h, second, generation, "doorbell-2", ["urgent-1", "urgent-2"]);
		await endStep(h);
		assert.deepEqual(steers(), [first, second]);
		for (const cohort of [first, second]) {
			assert.equal(fs.existsSync(path.join(dir, `${cohort}.observed.json`)), false);
			await h.emit("message_start", urgentMessageStart(cohort, generation));
			assert.equal(fs.existsSync(path.join(dir, `${cohort}.observed.json`)), true);
		}
	} finally {
		await h.done();
	}
});

// Review of the second urgent line: the line went to pi while a tool still ran,
// and pi cannot take it back, so mail that this tool drained got a line for an
// empty inbox. The groups of one long tool also overlap: one line reads all.
test("urgent mail gets its line where the step ends, and none when it is drained", async () => {
	const h = harness();
	await h.start();
	try {
		const generation = h.generation();
		const steers = () => urgentLines(h);
		const ask = (cohort: string, ...ids: string[]) => publishUrgentSteer(h, cohort, generation, "doorbell-1", ids);
		const drain = (...ids: string[]) => drainMail(h, ...ids);
		await startRun(h);
		doorbell(h, "doorbell-1", { bridge_revision: 9 });
		await h.waitFor(() => h.customSent.length === 1);

		// Review of the urgent request scan: a file with the body null threw and
		// stopped every urgent line of the generation.
		fs.mkdirSync(path.join(h.dir, "urgent-steer", generation), { recursive: true });
		fs.writeFileSync(path.join(h.dir, "urgent-steer", generation, "0000000000000000.json"), "null");
		ask("1111111111111111", "u-1");
		await new Promise((resolve) => setTimeout(resolve, 300));
		assert.deepEqual(steers(), [], "the tool still runs and can drain the mail");
		drain("u-1");
		await endStep(h);
		assert.deepEqual(steers(), []);

		const both = "2323232323232323";
		ask("2222222222222222", "u-2");
		ask(both, "u-2", "u-3");
		await endStep(h);
		assert.deepEqual(steers(), [both], "one line for the mail of one tool");
		// A person's steering message goes first, so the line still waits.
		await endStep(h);
		assert.deepEqual(steers(), [both]);

		// The model left the mail of this line unread, then read part of it.
		await h.emit("message_start", urgentMessageStart(both, generation));
		drain("u-2");
		ask("3333333333333333", "u-3");
		await endStep(h);
		assert.deepEqual(steers(), [both]);

		// Later urgent mail gets its own line, but not from an aborted step.
		const later = "4444444444444444";
		ask(later, "u-3", "u-4");
		h.ctx.signal = AbortSignal.abort();
		await endStep(h);
		assert.deepEqual(steers(), [both]);
		h.ctx.signal = undefined;
		await endStep(h);
		assert.deepEqual(steers(), [both, later]);
	} finally {
		await h.done();
	}
});

// Review of the urgent request scan: every tool step read the finished requests
// of a long session again.
test("a finished urgent request is not read again at the next step", async () => {
	const h = harness();
	await h.start();
	const realRead = nodeFs.readFileSync;
	let reads = 0;
	try {
		await startRun(h);
		doorbell(h, "doorbell-1", { bridge_revision: 9 });
		await h.waitFor(() => h.customSent.length === 1);
		const dir = publishUrgentSteer(h, "1111111111111111", h.generation(), "doorbell-1", ["u-1"]);
		drainMail(h, "u-1");
		nodeFs.readFileSync = ((file: fs.PathOrFileDescriptor, ...args: unknown[]) => {
			if (file === path.join(dir, "1111111111111111.json")) reads++;
			return (realRead as (...args: unknown[]) => unknown)(file, ...args);
		}) as typeof nodeFs.readFileSync;
		syncBuiltinESMExports();
		await endStep(h);
		await endStep(h);
		assert.equal(reads, 1);
		assert.deepEqual(urgentLines(h), []);
	} finally {
		nodeFs.readFileSync = realRead;
		syncBuiltinESMExports();
		await h.done();
	}
});

// Review of the second urgent line: Esc or /compact ended the run while the
// request of the second mail waited for the end of a tool, and the next prompt
// followed at once. The request names the doorbell of the ended run and the wake
// cannot write another one for the same mail, so the mail got no line.
test("urgent mail that waits when a run is aborted gets its line in the next run", async () => {
	const h = harness();
	await h.start();
	try {
		const generation = h.generation();
		const [first, second] = ["1111111111111111", "2222222222222222"];
		await startRun(h);
		doorbell(h, "doorbell-1", { bridge_revision: 9 });
		await h.waitFor(() => h.customSent.length === 1);
		publishUrgentSteer(h, first, generation, "doorbell-1", ["u-1"]);
		await endStep(h);
		await h.emit("message_start", urgentMessageStart(first, generation));
		drainMail(h, "u-1");
		publishUrgentSteer(h, second, generation, "doorbell-1", ["u-2"]);
		await settleRun(h, true);

		await startRun(h);
		doorbell(h, "doorbell-2", { bridge_revision: 9 });
		await h.waitFor(() => h.customSent.length === 3);
		await endStep(h);
		assert.deepEqual(urgentLines(h), [first, second]);
	} finally {
		await h.done();
	}
});

// Review of the second urgent line: pi drops a queued line on Esc. The mail of
// that line stayed unread and never got another one.
test("the mail of an urgent line that pi dropped gets a line in the next run", async () => {
	const h = harness();
	await h.start();
	try {
		const generation = h.generation();
		const cohort = "1111111111111111";
		await startRun(h);
		doorbell(h, "doorbell-1", { bridge_revision: 9 });
		await h.waitFor(() => h.customSent.length === 1);
		publishUrgentSteer(h, cohort, generation, "doorbell-1", ["u-1"]);
		await endStep(h);
		// /compact keeps the line, here behind a person's queued message.
		h.state.pending = true;
		await settleRun(h, true);
		await startRun(h);
		await endStep(h);
		assert.deepEqual(urgentLines(h), [cohort], "pi still holds the line");

		h.state.pending = false;
		await settleRun(h, true);
		await startRun(h);
		doorbell(h, "doorbell-2", { bridge_revision: 9 });
		await h.waitFor(() => h.customSent.length === 3);
		await endStep(h);
		assert.deepEqual(urgentLines(h), [cohort, cohort]);
		await h.emit("message_start", urgentMessageStart(cohort, generation));
		await endStep(h);
		assert.deepEqual(urgentLines(h), [cohort, cohort], "the line that started announced the mail");
	} finally {
		await h.done();
	}
});

// Review of the second urgent line: one request named two mails, a tool read
// only the first one, and the second one got no line.
test("urgent mail gets its line when a tool read only a part of its group", async () => {
	const h = harness();
	await h.start();
	try {
		const generation = h.generation();
		const [both, rest] = ["1212121212121212", "2222222222222222"];
		await startRun(h);
		doorbell(h, "doorbell-1", { bridge_revision: 9 });
		await h.waitFor(() => h.customSent.length === 1);
		publishUrgentSteer(h, both, generation, "doorbell-1", ["u-1", "u-2"]);
		drainMail(h, "u-1");
		await endStep(h);
		assert.deepEqual(urgentLines(h), [both]);
		// The wake asks for the rest too; the line that started named it.
		await h.emit("message_start", urgentMessageStart(both, generation));
		publishUrgentSteer(h, rest, generation, "doorbell-1", ["u-2"]);
		await endStep(h);
		assert.deepEqual(urgentLines(h), [both]);
	} finally {
		await h.done();
	}
});

// Review of the busy host: pi is busy before it reports agent_start, so a host
// whose deliver.busy returns false got a doorbell that the bridge took for the
// start of a turn. The run ahead of it then never got an urgent line.
test("a doorbell claimed while pi starts a run still opens the urgent line", async () => {
	const h = hostHarness({ busy: () => false, send: () => {} }, { busyDoorbell: true });
	await h.start();
	try {
		const generation = h.generation();
		const queued = () => JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8")).queued_doorbell?.attempt;
		h.state.idle = false;
		doorbell(h, "doorbell-1", { bridge_revision: 9 });
		await h.waitFor(() => h.customSent.length === 1);
		await h.emit("agent_start");
		assert.equal(queued(), undefined, "the doorbell itself can still start this run");
		await h.emit("message_start", toolUseMessage("looking"));
		assert.equal(queued(), "doorbell-1");
		publishUrgentSteer(h, "a24a7f55f278dd49", generation);
		await endStep(h);
		assert.equal((h.customSent[1]?.content as { customType: string } | undefined)?.customType, "amq-urgent-steer");
	} finally {
		await h.done();
	}
});

// Review of the busy host, finding 2: during a manual /compact pi 1.11.0 is not
// idle but runs no agent (core agent-session.ts compact: no agent_start), so a
// doorbell started a turn inside the compaction and pi stored an urgent line
// without a model call.
for (const kind of ["plain pi", "a host with busyDoorbell"]) {
	const start = () => (kind === "plain pi" ? harness() : hostHarness({ busy: (ctx) => !ctx.isIdle(), send: () => {} }, { busyDoorbell: true }));
	test(`${kind} starts no doorbell turn during a manual compaction`, async () => {
		const h = start();
		await h.start();
		try {
			h.state.idle = false;
			doorbell(h, "doorbell-1", { bridge_revision: 9 });
			await h.waitFor(() => doorbellDecision(h, "doorbell-1") !== null);
			assert.equal(doorbellDecision(h, "doorbell-1")?.decision, "refused");
			assert.deepEqual(h.customSent, []);
		} finally {
			await h.done();
		}
	});

	test(`${kind} gets no urgent line during a manual compaction`, async () => {
		const h = start();
		await h.start();
		try {
			await startRun(h);
			doorbell(h, "doorbell-1", { bridge_revision: 9 });
			await h.waitFor(() => h.customSent.length === 1);
			// /compact aborts the run; a person's queued message keeps the
			// doorbell queued.
			h.state.pending = true;
			await settleRun(h, true);
			h.state.idle = false;
			const dir = publishUrgentSteer(h, "a24a7f55f278dd49", h.generation());
			await new Promise((resolve) => setTimeout(resolve, 300));
			assert.equal(h.customSent.length, 1);
			assert.equal(fs.existsSync(path.join(dir, "a24a7f55f278dd49.result.json")), false);
		} finally {
			await h.done();
		}
	});
}

// Review of the busy host, finding 3: /compact aborts the run, pi 1.11.0 keeps
// the queued doorbell, and it starts where the next remote request's run would
// stop. That request then took the mail turn's text as its answer.
test("a doorbell kept over a compaction does not change the next request's answer", async () => {
	const h = harness();
	await h.start();
	try {
		const generation = h.generation();
		await startRun(h);
		doorbell(h, "doorbell-1", { bridge_revision: 9 });
		await h.waitFor(() => h.customSent.length === 1);
		await settleRun(h, true);

		h.publish(REF, "remote task", generation);
		await h.waitFor(() => h.sent.length === 1);
		await startRun(h);
		await h.emit("message_start", userMessage("remote task"));
		await h.emit("message_end", assistantMessage("the answer"));
		await h.emit("message_start", doorbellMessageStart("doorbell-1", generation));
		await h.emit("message_end", assistantMessage("mail turn text"));
		await settleRun(h);
		assert.deepEqual(h.events(REF).map((e) => [e.event, e.text]), [["started", undefined], ["completed", "the answer"]]);
	} finally {
		await h.done();
	}
});

// hgwz (R1, revision 9): a busy pi claims a revision-9 doorbell and queues it
// with pi's own followUp API without typing; at most one queued doorbell per
// generation until its message_start fires or the queued turn aborts/drops.
test("hgwz: a busy seat claims and queues a revision-9 doorbell once per generation", async () => {
	const h = harness();
	await h.start();
	try {
		await startRun(h);
		doorbell(h, "attempt-busy-1", { bridge_revision: 9 });
		await h.waitFor(() => doorbellDecision(h, "attempt-busy-1") !== null);
		assert.equal(doorbellDecision(h, "attempt-busy-1")?.decision, "claimed");
		assert.equal(h.customSent.length, 1);
		assert.deepEqual(h.customSent[0].content, {
			customType: "amq-doorbell",
			content: DOORBELL_LINE,
			display: true,
			details: { attempt: "attempt-busy-1", generation: h.generation() },
		});
		assert.deepEqual(h.customSent[0].options, { triggerTurn: true, deliverAs: "followUp" });
		assert.deepEqual(h.sent, []);
		const liveAfterQueue = JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8"));
		assert.equal(liveAfterQueue.queued_doorbell?.attempt, "attempt-busy-1");
		assert.ok(Number.isFinite(Date.parse(String(liveAfterQueue.queued_doorbell?.enqueued_at))));

		// A second cohort while the first doorbell is still queued and not
		// started adds nothing: refused as already queued, zero second sendMessage.
		doorbell(h, "attempt-busy-2", { bridge_revision: 9 });
		await h.waitFor(() => doorbellDecision(h, "attempt-busy-2") !== null);
		assert.equal(doorbellDecision(h, "attempt-busy-2")?.decision, "refused");
		assert.match(String(doorbellDecision(h, "attempt-busy-2")?.reason), /queued/i);
		assert.equal(h.customSent.length, 1);
		const liveAfterRefusal = JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8"));
		assert.deepEqual(liveAfterRefusal.queued_doorbell, liveAfterQueue.queued_doorbell);

		// Acceptance arrives when pi starts the queued custom message; turn
		// attestation begins running and the queued slot clears.
		await h.emit("message_start", doorbellMessageStart("attempt-busy-1", h.generation()));
		const res1 = JSON.parse(fs.readFileSync(path.join(h.dir, "doorbell", "attempt-busy-1.result.json"), "utf8"));
		assert.equal(res1.accepted, true);
		const turn1 = JSON.parse(fs.readFileSync(path.join(h.dir, "doorbell", "attempt-busy-1.turn.json"), "utf8"));
		assert.equal(turn1.phase, "running");
		const liveAfterStart = JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8"));
		assert.equal(liveAfterStart.queued_doorbell, undefined);

		// Now that attempt-busy-1 has started (still busy in its turn), a new
		// cohort can queue one follow-up doorbell; when its message_start fires
		// before agent_end, the earlier doorbell turn closes "ended".
		doorbell(h, "attempt-busy-3", { bridge_revision: 9 });
		await h.waitFor(() => doorbellDecision(h, "attempt-busy-3") !== null);
		assert.equal(doorbellDecision(h, "attempt-busy-3")?.decision, "claimed");
		assert.equal(h.customSent.length, 2);
		await h.emit("message_start", doorbellMessageStart("attempt-busy-3", h.generation()));
		assert.equal(JSON.parse(fs.readFileSync(path.join(h.dir, "doorbell", "attempt-busy-1.turn.json"), "utf8")).phase, "ended");
		assert.equal(JSON.parse(fs.readFileSync(path.join(h.dir, "doorbell", "attempt-busy-3.turn.json"), "utf8")).phase, "running");
	} finally {
		await h.done();
	}
});

// hgwz (R1, revision 9): if a queued doorbell's run aborts with nothing
// pending before message_start, the queued slot clears and publishes a failed
// result so the generation is not wedged.
test("hgwz: an aborted run clears a queued doorbell that never started", async () => {
	const h = harness();
	await h.start();
	try {
		await startRun(h);
		doorbell(h, "attempt-abort-1", { bridge_revision: 9 });
		await h.waitFor(() => doorbellDecision(h, "attempt-abort-1") !== null);
		assert.equal(doorbellDecision(h, "attempt-abort-1")?.decision, "claimed");
		assert.equal(h.customSent.length, 1);
		assert.equal(JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8")).queued_doorbell?.attempt, "attempt-abort-1");

		h.state.pending = false;
		await settleRun(h, true);
		const res = JSON.parse(fs.readFileSync(path.join(h.dir, "doorbell", "attempt-abort-1.result.json"), "utf8"));
		assert.equal(res.accepted, false);
		assert.equal(JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8")).queued_doorbell, undefined);

		// A fresh ask can now be claimed and queued.
		await startRun(h);
		doorbell(h, "attempt-abort-2", { bridge_revision: 9 });
		await h.waitFor(() => doorbellDecision(h, "attempt-abort-2") !== null);
		assert.equal(doorbellDecision(h, "attempt-abort-2")?.decision, "claimed");
		assert.equal(h.customSent.length, 2);
	} finally {
		await h.done();
	}
});

test("the wake's withdrawn decision ends the attempt; the bridge does nothing", async () => {
	const h = harness();
	await h.start();
	try {
		fs.mkdirSync(path.join(h.dir, "doorbell"), { recursive: true });
		fs.writeFileSync(path.join(h.dir, "doorbell", "attempt-3.decision.json"), JSON.stringify({ protocol: "amq:pi-bridge:v1", attempt: "attempt-3", decision: "withdrawn", generation: "other", pid: 1, at: new Date().toISOString() }));
		doorbell(h, "attempt-3");
		await new Promise((r) => setTimeout(r, 400));
		assert.deepEqual(h.customSent, []);
		assert.equal(fs.existsSync(path.join(h.dir, "doorbell", "attempt-3.result.json")), false);
	} finally {
		await h.done();
	}
});

test("a doorbell addressed to an earlier generation is never served", async () => {
	const h = harness();
	await h.start();
	try {
		doorbell(h, "attempt-4", { generation: "00000000-0000-4000-8000-000000000000" });
		await new Promise((r) => setTimeout(r, 400));
		assert.equal(doorbellDecision(h, "attempt-4"), null);
		assert.deepEqual(h.customSent, []);
	} finally {
		await h.done();
	}
});

test("a doorbell addressed to another pi process is never served", async () => {
	const h = harness();
	await h.start();
	try {
		doorbell(h, "attempt-6", { pid: process.pid + 1 });
		await new Promise((r) => setTimeout(r, 400));
		assert.equal(doorbellDecision(h, "attempt-6"), null);
		assert.deepEqual(h.customSent, []);
	} finally {
		await h.done();
	}
});

test("a send that throws after the claim keeps the claim and publishes a failed result", async () => {
	const h = harness();
	await h.start();
	try {
		h.state.throwSend = true;
		doorbell(h, "attempt-7");
		await h.waitFor(() => fs.existsSync(path.join(h.dir, "doorbell", "attempt-7.result.json")));
		// D4: a decision is never deleted or rewritten; the claim stays.
		assert.equal(doorbellDecision(h, "attempt-7")?.decision, "claimed");
		const result = JSON.parse(fs.readFileSync(path.join(h.dir, "doorbell", "attempt-7.result.json"), "utf8"));
		assert.equal(result.accepted, false);
		assert.ok(String(result.reason).includes("sendMessage"));
		assert.deepEqual(h.customSent, []);
	} finally {
		await h.done();
	}
});

test("a mismatched doorbell message_start is not acceptance", async () => {
	const h = harness();
	await h.start();
	try {
		doorbell(h, "attempt-5");
		await h.waitFor(() => h.customSent.length === 1);
		await h.emit("message_start", doorbellMessageStart("attempt-5", h.generation(), DOORBELL_LINE, "user"));
		await h.emit("message_start", doorbellMessageStart("attempt-5", h.generation(), "some other line"));
		await h.emit("message_start", doorbellMessageStart("attempt-9", h.generation()));
		assert.equal(fs.existsSync(path.join(h.dir, "doorbell", "attempt-5.result.json")), false);
		// The exact match still accepts afterwards.
		await h.emit("message_start", doorbellMessageStart("attempt-5", h.generation()));
		const result = JSON.parse(fs.readFileSync(path.join(h.dir, "doorbell", "attempt-5.result.json"), "utf8"));
		assert.equal(result.accepted, true);
	} finally {
		await h.done();
	}
});

test("liveness publishes session_file when getSessionFile returns an absolute path and omits it otherwise", async () => {
	const h = harness();
	let sessionFile: string | undefined = "/tmp/pi-sessions/2026-11-28T00-00-00Z_pi-session-1.jsonl";
	(h.ctx.sessionManager as unknown as { getSessionFile: () => string | undefined }).getSessionFile = () => sessionFile;
	await h.start();
	try {
		const live = JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8"));
		assert.equal(live.bridge_revision, 13);
		assert.equal(live.session_file, sessionFile);

		sessionFile = "relative/path.jsonl";
		await h.emit("session_start");
		const rel = JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8"));
		assert.equal("session_file" in rel, false);

		sessionFile = undefined;
		await h.emit("session_start");
		const undef = JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8"));
		assert.equal("session_file" in undef, false);
	} finally {
		await h.done();
	}
});

test("an embedded RPC session requests no seat status and shows no status warning", async () => {
	const h = harness((root) => ({ identity: () => ({ root, handle: "embedded-seat" }), seatStatus: true }));
	h.ctx.mode = "rpc";
	try {
		await h.start();
		await h.emit("agent_start");
		await h.emit("agent_settled");
		assert.deepEqual(h.execCalls, []);
		assert.deepEqual(h.notices, []);
	} finally {
		await h.done();
	}
});

test("seat status is opt-in and reports only running and idle", async () => {
	const previous = process.env.AMQ_SEAT_STATUS;
	delete process.env.AMQ_SEAT_STATUS;
	const off = harness();
	await off.start();
	await off.emit("agent_start");
	await off.emit("agent_settled");
	await off.done();
	assert.equal(off.execCalls.length, 0);

	process.env.AMQ_SEAT_STATUS = "1";
	const h = harness();
	delete process.env.AMQ_SEAT_STATUS;
	try {
		await h.start();
		await h.emit("agent_start");
		await h.emit("ui_prompt_start", { kind: "confirm" });
		await h.emit("ui_prompt_end");
		await h.emit("agent_settled");
		assert.deepEqual(h.execCalls.map((c) => c.args.at(-1)), ["idle", "running", "idle"]);
		for (const call of h.execCalls) {
			assert.ok(call.args.includes("--serving-generation"));
			assert.equal(call.args[call.args.indexOf("--serving-generation") + 1], h.generation());
		}
		for (const call of h.execCalls) {
			assert.equal(call.command, "amq");
			assert.equal(call.args.includes("--from-hook"), true);
			assert.deepEqual(call.options, { timeout: 3000 });
		}
	} finally {
		await h.done();
		if (previous === undefined) delete process.env.AMQ_SEAT_STATUS;
		else process.env.AMQ_SEAT_STATUS = previous;
	}
});

// Review of generation-bound seat activity: a queued write must name the
// generation it captured, even if another bridge has already displaced it.
test("a displaced generation binds its queued seat status to the old authority", async () => {
	const previous = process.env.AMQ_SEAT_STATUS;
	process.env.AMQ_SEAT_STATUS = "1";
	const h = harness();
	try {
		await h.start();
		const captured = h.generation();
		const queued = h.emit("agent_start");
		fs.writeFileSync(path.join(h.dir, "bridge.liveness"), JSON.stringify({ protocol: "amq:pi-bridge:v1", live: true, at: new Date().toISOString(), pid: 4242, surface: "tui", session_generation: "replacement", bridge_revision: 9 }));
		await queued;
		const call = h.execCalls.at(-1)!;
		assert.equal(call.args[call.args.indexOf("--serving-generation") + 1], captured);
	} finally {
		await h.done();
		if (previous === undefined) delete process.env.AMQ_SEAT_STATUS;
		else process.env.AMQ_SEAT_STATUS = previous;
	}
});

test("a waiting pi does not report seat activity", async () => {
	const previous = process.env.AMQ_SEAT_STATUS;
	process.env.AMQ_SEAT_STATUS = "1";
	const owner = harness();
	const waiting = harness(undefined, owner.root);
	try {
		await owner.start();
		await owner.emit("agent_start");
		await waiting.start();
		await waiting.emit("agent_start");
		await waiting.emit("agent_settled");
		assert.deepEqual(waiting.execCalls, []);
		assert.deepEqual(owner.execCalls.map((c) => c.args.at(-1)), ["idle", "running"]);
	} finally {
		await waiting.done();
		await owner.done();
		if (previous === undefined) delete process.env.AMQ_SEAT_STATUS;
		else process.env.AMQ_SEAT_STATUS = previous;
	}
});

test("conditional shutdown writes terminal evidence before stopping an idle clean TUI", async () => {
	const h = harness();
	try {
		await h.start();
		h.write(REF, {
			protocol: "amq:pi-bridge:v1", ref: REF, kind: "shutdown", bridge_revision: 11,
			session_generation: h.generation(), created_at: new Date().toISOString(),
			not_after: new Date(Date.now() + 60_000).toISOString(),
		});
		await h.waitFor(() => h.state.shutdowns === 1);
		assert.equal(h.state.shutdowns, 1);
		assert.equal(h.hasReceipt(REF), false);
		const events = h.events(REF);
		assert.equal(events.at(-1)?.event, "completed");
		assert.equal(events.at(-1)?.kind, "shutdown");
		assert.equal(events.at(-1)?.session_generation, h.generation());
		assert.equal(JSON.parse(fs.readFileSync(path.join(h.dir, "bridge.liveness"), "utf8")).live, false);
	} finally { await h.done(); }
});

test("conditional shutdown refuses an expired request without stopping pi", async () => {
	const h = harness();
	try {
		await h.start();
		h.write(REF, {
			protocol: "amq:pi-bridge:v1", ref: REF, kind: "shutdown", bridge_revision: 11,
			session_generation: h.generation(), created_at: new Date(Date.now() - 2_000).toISOString(),
			not_after: new Date(Date.now() - 1_000).toISOString(),
		});
		await h.waitFor(() => h.events(REF).some((e) => e.event === "refused"));
		// Ordinary discovery must not reinterpret a shutdown refusal as an
		// invalid prompt and overwrite the shutdown exchange (PR #2253 review).
		await h.emit("agent_end");
		await new Promise((resolve) => setTimeout(resolve, 300));
		assert.equal(h.state.shutdowns, 0);
		assert.equal(h.events(REF).length, 1);
		assert.equal(h.events(REF).at(-1)?.reason, "expired");
		assert.equal(h.hasReceipt(REF), false);
	} finally { await h.done(); }
});
