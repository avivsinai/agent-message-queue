import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { test } from "node:test";
import { registerAmqBridge } from "./amq-bridge.ts";

function reportCleanupFailure(directory: string): void {
	const walk = (parent: string): void => {
		for (const entry of fs.readdirSync(parent, { withFileTypes: true })) {
			const file = path.join(parent, entry.name);
			const relative = path.relative(directory, file);
			try {
				const stat = fs.lstatSync(file);
				const type = entry.isDirectory() ? "directory" : entry.isSymbolicLink() ? "symlink" : entry.isSocket() ? "socket" : entry.isFIFO() ? "fifo" : entry.isFile() ? "file" : "other";
				console.error("Pi gate cleanup leftover", { path: relative, type, size: stat.size, mtime: stat.mtime.toISOString() });
				if (entry.isDirectory()) walk(file);
			} catch (statError) {
				console.error("Pi gate cleanup leftover stat failed", { path: relative, error: statError });
			}
		}
	};
	try { walk(directory); } catch (walkError) { console.error("Pi gate cleanup listing failed", walkError); }
	if (process.platform !== "win32") {
		const result = spawnSync("lsof", ["-nP", "+D", directory], { encoding: "utf8", timeout: 5000 });
		console.error("Pi gate cleanup processes", { status: result.status, error: result.error, stdout: result.stdout, stderr: result.stderr });
	}
}

// This crosses the extension's real child-process boundary. The unit tests
// stub the helper; here the committed Go helper reads a real native policy.
// The older-helper fixture fails if called and records that call on disk.
test("Pi applies the real helper denial before a selected tool can run", async (t) => {
	const repository = path.resolve(import.meta.dirname, "../..");
	const directory = fs.mkdtempSync(path.join(os.tmpdir(), "amq-pi-gate-e2e-"));
	t.after(() => {
		try { fs.rmSync(directory, { recursive: true, force: true }); }
		catch (error) { reportCleanupFailure(directory); throw error; }
	});
	const binary = path.join(directory, "amq");
	execFileSync("go", ["build", "-o", binary, "./cmd/amq"], { cwd: repository, stdio: "pipe", timeout: 30_000 });
	const home = path.join(directory, "home");
	fs.mkdirSync(path.join(home, ".amq"), { mode: 0o700, recursive: true });
	fs.writeFileSync(path.join(home, ".amq", "one-way-actions.json"), "{\"enabled\":true}", { mode: 0o600 });
	const previous = Object.fromEntries(["HOME", "PATH", "AM_ROOT", "AM_ME", "AM_SESSION", "AM_BASE_ROOT", "AM_ROOT_ID", "AM_BASE_ROOT_ID"].map((name) => [name, process.env[name]]));
	t.after(() => {
		for (const [name, value] of Object.entries(previous)) {
			if (value === undefined) delete process.env[name];
			else process.env[name] = value;
		}
	});
	process.env.HOME = home;
	process.env.PATH = `${directory}:${process.env.PATH}`;
	for (const name of ["AM_ROOT", "AM_ME", "AM_SESSION", "AM_BASE_ROOT", "AM_ROOT_ID", "AM_BASE_ROOT_ID"]) delete process.env[name];

	let handler: ((event: object, ctx: object) => Promise<{ block?: boolean; reason?: string } | undefined>) | undefined;
	const pi = { on(name: string, callback: typeof handler) { if (name === "tool_call") handler = callback; } };
	registerAmqBridge(pi as never);
	assert.ok(handler);
	let dialogs = 0;
	const ctx = {
		cwd: repository,
		mode: "rpc",
		hasUI: true,
		signal: undefined,
		sessionManager: { getSessionId: () => "pi-gate-e2e" },
		ui: {
			notify() {},
			async confirm() { dialogs++; return false; },
		},
	};
	const call = (toolName: string, input: object, toolCallId: unknown = "e2e-call") => handler({
		type: "tool_call", toolCallId, toolName, input,
	}, ctx);
	const denial = await call("Bash", { command: "gh pr merge 11 --repo github.com/example/project --match-head-commit 0123456789abcdef0123456789abcdef01234567" });
	assert.equal(denial?.block, true);
	assert.match(denial?.reason ?? "", /requires an owner channel/);
	assert.equal(dialogs, 0, "a channel is not manufactured after a helper denial");
	assert.equal(await call("Bash", { command: "make test" }), undefined);
	fs.writeFileSync(path.join(home, ".amq", "one-way-actions.json"), "{\"enabled\":false}", { mode: 0o600 });
	assert.equal(await call("read", { path: "." }, undefined), undefined);
	assert.equal(dialogs, 0, "a disabled policy leaves a call without a tool id untouched");

	// An older helper is never needed for a confirmed absent policy.
	const olderDirectory = path.join(directory, "older-bin");
	fs.mkdirSync(olderDirectory);
	const marker = path.join(directory, "older-helper-called");
	fs.writeFileSync(path.join(olderDirectory, "amq"), "#!/bin/sh\nprintf called > \"$AMQ_TEST_OLDER_HELPER_MARKER\"\nexit 1\n", { mode: 0o700 });
	process.env.AMQ_TEST_OLDER_HELPER_MARKER = marker;
	t.after(() => delete process.env.AMQ_TEST_OLDER_HELPER_MARKER);
	process.env.PATH = `${olderDirectory}:${process.env.PATH}`;
	fs.rmSync(path.join(home, ".amq", "one-way-actions.json"));
	assert.equal(await call("read", { path: "." }, undefined), undefined);

	const queueRoot = path.join(directory, "queue");
	fs.mkdirSync(path.join(queueRoot, "meta"), { recursive: true });
	fs.writeFileSync(path.join(queueRoot, "meta", "config.json"), "{\"schema_version\":1}", { mode: 0o600 });
	let queueHandler: typeof handler;
	const queuePi = { on(name: string, callback: typeof handler) { if (name === "tool_call") queueHandler = callback; } };
	registerAmqBridge(queuePi as never, { identity: () => ({ root: queueRoot, handle: "pi-seat" }) });
	assert.ok(queueHandler);
	assert.equal(await queueHandler({ type: "tool_call", toolCallId: "root-absent", toolName: "read", input: { path: "." } }, ctx), undefined);
	assert.equal(fs.existsSync(marker), false, "both absent-policy cases skip the older helper");

	// A path whose policy cannot be identified is not proof of absence.
	for (const name of ["HOME", "AM_ROOT"]) {
		process.env[name] = `relative-${name.toLowerCase()}`;
		const refusal = await call("read", { path: "." }, undefined);
		assert.equal(refusal?.block, true, name);
	}
	assert.equal(fs.existsSync(marker), true, "uncertain native paths use the helper and deny");
});
