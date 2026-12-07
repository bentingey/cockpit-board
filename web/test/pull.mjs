// Pull to refresh on a phone (src/Pull.svelte), driven by real touch events at 390 px against the
// built board in web/dist: the pill follows the finger and snaps, a release reads the board again and
// says Updated (the changed row lit) or Up to date, no pull when scrolled down or in a box, a failed
// read says why and leaves the board, reduced motion keeps the pill still, and a desktop window has
// no pull at all. A small server in front of a running cockpit API changes one row's state on demand.
//
// Usage: node web/test/pull.mjs <chrome> <upstream cockpit url> [shots dir]
//   e.g. node web/test/pull.mjs google-chrome http://127.0.0.1:7070 build/ptr-shots
import { spawn } from "node:child_process";
import { createServer } from "node:http";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, extname, join } from "node:path";
import { fileURLToPath } from "node:url";

const [chrome, upstream, shots] = process.argv.slice(2);
const dist = join(dirname(fileURLToPath(import.meta.url)), "..", "dist");
const TIME = Number(process.env.PULL_TEST_TIME) || 3; // scales every wait limit; a limit is only reached when something is broken
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const fail = (m) => { throw new Error(m); };
const until = async (what, fn, ms = 8000) => {
	const end = Date.now() + ms * TIME;
	for (;;) {
		const v = await fn();
		if (v) return v;
		if (Date.now() > end) fail(`timed out waiting for ${what}`);
		await sleep(50);
	}
};
if (shots) mkdirSync(shots, { recursive: true });

// The board as the page sees it: the cockpit's own, except that with `flip` set the first row of the first group is FAULT.
let flip = false;
const TYPES = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".woff2": "font/woff2", ".json": "application/json", ".png": "image/png" };
const server = createServer(async (req, res) => {
	const path = new URL(req.url, "http://x").pathname;
	if (path.startsWith("/api/")) {
		const r = await fetch(upstream + req.url, { headers: { "X-Cockpit": "1" } }).catch(() => null);
		if (!r) { res.writeHead(502).end(); return; }
		let body = Buffer.from(await r.arrayBuffer());
		if (path === "/api/board" && flip) {
			const b = JSON.parse(body);
			b.groups[0].rows[0].state = "FAULT";
			body = Buffer.from(JSON.stringify(b));
		}
		res.writeHead(r.status, { "content-type": r.headers.get("content-type") || "application/json" }).end(body);
		return;
	}
	try {
		const file = join(dist, path === "/" ? "index.html" : path);
		if (!file.startsWith(dist)) throw new Error("outside");
		const data = readFileSync(file);
		res.writeHead(200, { "content-type": TYPES[extname(file)] || "application/octet-stream" }).end(data);
	} catch { res.writeHead(404).end(); }
});
await new Promise((r) => server.listen(0, "127.0.0.1", r));
const base = `http://127.0.0.1:${server.address().port}`;

const dir = mkdtempSync(join(tmpdir(), "cockpit-pull-"));
const proc = spawn(chrome, ["--headless=new", "--disable-gpu", "--no-sandbox", "--remote-debugging-port=0",
	`--user-data-dir=${dir}`, "--window-size=390,844", "about:blank"], { stdio: "ignore" });

// However this ends (a throw, a signal, a stuck Chrome), Chrome dies and its profile folder goes.
const cleanup = () => {
	try { proc.kill("SIGKILL"); } catch {}
	try { rmSync(dir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 }); } catch {}
};
process.on("exit", cleanup);
for (const sig of ["SIGINT", "SIGTERM", "SIGHUP"]) process.on(sig, () => process.exit(130));

const finish = async (code) => {
	if (proc.exitCode === null) { const gone = new Promise((r) => proc.once("exit", r)); proc.kill(); await Promise.race([gone, sleep(5000)]); }
	try { rmSync(dir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 }); } catch {}
	server.close();
	process.exit(code);
};

try {
	const port = await until("chrome", () => { try { return readFileSync(join(dir, "DevToolsActivePort"), "utf8").split("\n")[0]; } catch { return null; } });
	const target = (await (await fetch(`http://127.0.0.1:${port}/json/list`)).json()).find((t) => t.type === "page");
	const ws = new WebSocket(target.webSocketDebuggerUrl);
	await new Promise((r, j) => { ws.onopen = r; ws.onerror = j; });
	let id = 0;
	const waiting = new Map();
	const errors = [];
	let reads = 0; // the board's GETs, as the page asks them
	let mode = "pass"; // what happens to them: pass, fail, or hold (kept in `held`)
	const held = [];
	const send = (method, params = {}) => new Promise((r) => { const n = ++id; waiting.set(n, r); ws.send(JSON.stringify({ id: n, method, params })); });
	const answer = (requestId) => send("Fetch.continueRequest", { requestId });
	ws.onmessage = (m) => {
		const d = JSON.parse(m.data);
		waiting.get(d.id)?.(d);
		if (d.method === "Runtime.exceptionThrown") errors.push(d.params.exceptionDetails.exception?.description || d.params.exceptionDetails.text);
		if (d.method !== "Fetch.requestPaused") return;
		const { requestId } = d.params;
		reads++;
		if (mode === "fail") send("Fetch.failRequest", { requestId, errorReason: "ConnectionFailed" });
		else if (mode === "hold") held.push(requestId);
		else answer(requestId);
	};
	const js = async (expr) => {
		const r = await send("Runtime.evaluate", { expression: `(async () => (${expr}))()`, awaitPromise: true, returnByValue: true });
		if (r.result.exceptionDetails) fail(JSON.stringify(r.result.exceptionDetails.exception?.description || r.result.exceptionDetails));
		return r.result.result.value;
	};
	await send("Page.enable");
	await send("Runtime.enable");
	const phone = async () => {
		await send("Emulation.setDeviceMetricsOverride", { width: 390, height: 844, deviceScaleFactor: 2, mobile: true });
		await send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
	};
	await phone();
	// The board's own 4 s poll never runs, so only a pull brings new data and every read is counted.
	await send("Page.addScriptToEvaluateOnNewDocument", { source: `{ const every = window.setInterval; window.setInterval = (f, ms, ...a) => (ms === 4000 ? 0 : every(f, ms, ...a)); }` });
	await send("Fetch.enable", { patterns: [{ urlPattern: "*api/board*" }] });

	const shot = async (name) => {
		if (!shots) return;
		const r = await send("Page.captureScreenshot", { format: "png" });
		writeFileSync(join(shots, `${name}.png`), Buffer.from(r.result.data, "base64"));
	};
	const touch = (type, y, x = 200) => send("Input.dispatchTouchEvent", { type, touchPoints: type === "touchEnd" ? [] : [{ x, y }] });
	const FROM = 300;
	/* A finger down at `from` and drawn `dy` px down in steps; it stays there. */
	const drag = async (dy, from = FROM) => {
		await touch("touchStart", from);
		for (let i = 1; i <= 8; i++) await touch("touchMove", from + (dy * i) / 8);
	};
	const lift = () => touch("touchEnd");
	const pill = () => js(`(() => { const el = document.querySelector(".ptr:not(.out)"); if (!el) return null;
		const r = el.getBoundingClientRect(), mast = document.querySelector(".mast").getBoundingClientRect();
		return { state: el.dataset.state, words: el.innerText.trim(), top: r.top - mast.bottom, left: r.left, right: r.right, role: el.getAttribute("role") }; })()`);
	const gone = (what) => until(what, () => js(`!document.querySelector(".ptr")`));
	const state = (want) => until(`the ${want} state`, async () => { const p = await pill(); return p?.state === want && p; }).catch(async (e) => { throw new Error(`${e.message}; the pill is ${JSON.stringify(await pill())}`); });
	const quiet = () => until("the board to settle", () => js(`document.fonts.status === "loaded" && document.querySelectorAll("a.row").length > 0 && !document.querySelector(".ptr")`));
	/* Every change of the pill's state, and its removal, with the page's clock. */
	const watch = () => js(`(() => { window.__ptr = []; let last = "";
		window.__watch?.disconnect();
		window.__watch = new MutationObserver(() => { const s = document.querySelector(".ptr")?.dataset.state || "none";
			if (s !== last) window.__ptr.push([last = s, performance.now()]); });
		window.__watch.observe(document.body, { subtree: true, childList: true, attributes: true, attributeFilter: ["data-state"] }); return true; })()`);
	const top = () => js(`(scrollTo(0, 0), true)`);
	const rowState = () => js(`document.querySelector("a.row").className.split(/\\s+/).find((c) => ["GO", "HOLD", "FAULT", "UNKNOWN"].includes(c))`);

	await send("Page.navigate", { url: `${base}/#/` });
	await quiet();
	if (!(await js(`matchMedia("(pointer: coarse)").matches`))) fail("the test's screen is not a touch screen");
	if ((await js(`getComputedStyle(document.documentElement).overscrollBehaviorY`)) !== "none") fail("the browser's own pull is not off on the board");
	if ((await js(`document.documentElement.scrollHeight - innerHeight`)) < 300) fail("the board is too short to scroll");
	const before = await rowState();
	if (before === "FAULT") fail("the first row is FAULT before the test changes it");
		reads = 0;

	// following the finger, the snap, a short pull that asks nothing
	await drag(70);
	const mid = await state("pull");
	if (mid.words !== "Pull to refresh" || mid.role !== "status") fail(`mid-pull says ${JSON.stringify(mid)}`);
	await sleep(200);
	await shot("pull-mid-390");
	await touch("touchMove", FROM + 100);
	await until("the pill to follow the finger", async () => (await pill()).top > mid.top + 5);
	await touch("touchMove", FROM + 170);
	const armed = await state("armed");
	if (armed.words !== "Release to refresh") fail(`armed says ${armed.words}`);
	await sleep(250);
	await shot("pull-threshold-390");
	await touch("touchMove", FROM + 155); // a finger settling back a little
	await sleep(100);
	if ((await pill())?.state !== "armed") fail("easing back a few px lost the pull");
	await touch("touchMove", FROM + 60); // sliding well back up scrolls the page and calls the pull off
	await gone("a pull slid back up to go");
	await lift();
	await top();
	await drag(70); // a pull that stops short of the snap, then lets go
	await state("pull");
	await lift();
	await gone("the short pull to go");
	if (reads) fail(`a short pull read the board ${reads} times`);
	await drag(10); // under the slop it is a tap, not a pull
	await lift();
	if (await pill()) fail("a 10 px drag showed the pill");

	// release: a fresh read, Refreshing while it is out, then Updated with the changed row lit
	flip = true;
	if ((await rowState()) !== before) fail("the row changed before any pull");
	mode = "hold";
	await watch();
	reads = 0;
	await drag(170);
	await state("armed");
	if (reads) fail(`the page read before the release: ${reads}`);
	await lift();
	const loading = await state("load");
	if (loading.words !== "Refreshing…") fail(`loading says ${loading.words}`);
	await until("the read", () => held.length >= 1);
	if (reads !== 1) fail(`after the release the page read ${reads} times`);
	await drag(170); // a second pull during the read does nothing
	await lift();
	if (reads !== 1) fail("a second pull read again during the first");
	mode = "pass";
	held.splice(0).forEach(answer);
	await gone("the done state to go");
	const log = await js(`window.__ptr`);
	const done = log.find(([s]) => s === "done"), end = log.at(-1);
	if (!done || end[0] !== "none") fail(`the states were ${log.map(([s]) => s)}`);
	if (end[1] - done[1] > 600 * TIME || end[1] - done[1] < 350) fail(`the done state lasted ${Math.round(end[1] - done[1])} ms`);
	if ((await rowState()) !== "FAULT") fail("the pull did not draw the new state");

	// the done state's words and the lit row, held still for a look
	const HOLD = `(() => { window.__timer ||= window.setTimeout; window.setTimeout = (f, ms, ...a) => window.__timer(f, ms === 400 || ms === 600 ? 60000 : ms, ...a); return true; })()`;
	const release = `(window.setTimeout = window.__timer, dispatchEvent(new HashChangeEvent("hashchange")), document.querySelectorAll(".ptrnew").forEach((el) => el.classList.remove("ptrnew")), true)`;
	const pulled = async () => {
		await js(HOLD);
		await drag(170);
		mode = "pass";
		await lift();
		const p = await state("done");
		mode = "pass";
		return p;
	};
	flip = false; // back to the cockpit's own state: the row changes again
	const updated = await pulled();
	const lit = await js(`document.querySelectorAll(".ptrnew").length`);
	if (updated.words !== "Updated" || lit !== 1) fail(`done says ${updated.words}, ${lit} rows lit`);
	if ((await js(`getComputedStyle(document.querySelector(".ptrnew")).animationName`)) !== "ptr-new") fail("the changed row has no highlight");
	await sleep(220);
	await js(`(document.getAnimations().filter((a) => a.animationName === "ptr-new").forEach((a) => { a.pause(); a.currentTime = 120; }), true)`);
	await shot("pull-done-390");
	await js(release);
	const same = await pulled();
	if (same.words !== "Up to date" || (await js(`document.querySelectorAll(".ptrnew").length`))) fail(`with nothing new it says ${same.words}`);
	await js(release);

	// no pull from further down the page, with a box focused, or on the wrong screen
	reads = 0;
	await js(`(scrollTo(0, 400), true)`);
	await until("the scroll", () => js(`scrollY > 300`));
	await drag(170);
	if (await pill()) fail("pulling from a scrolled page showed the pill");
	await lift();
	await top();
	await js(`(document.body.insertAdjacentHTML("beforeend", '<input id="probe">'), document.getElementById("probe").focus(), true)`);
	await drag(170);
	if (await pill()) fail("pulling with a box focused showed the pill");
	await lift();
	await js(`(document.getElementById("probe").remove(), true)`);
	await drag(170, 800); // from the tab bar
	if (await pill()) fail("pulling from the tab bar showed the pill");
	await lift();
	await js(`(location.hash = "#/row/" + encodeURIComponent(document.querySelector("a.row").getAttribute("href").slice(6)), true)`);
	await until("a row's page", () => js(`!document.querySelector(".mast")`));
	await drag(170);
	if (await pill()) fail("pulling on a row's page showed the pill");
	await lift();
	if (await js(`document.documentElement.classList.contains("ptr-on")`)) fail("the browser's pull is off on a row's page");
	await js(`(location.hash = "#/", true)`);
	await quiet();
	if (reads) fail(`pulls that should do nothing read the board ${reads} times`);

	// the pull on BACKUPS, and a failed read says why and leaves the board
	await js(`(location.hash = "#/backups", true)`);
	await until("backups", () => js(`!!document.querySelector(".mast nav a.on") && document.querySelector(".mast nav a.on").textContent.trim() === "Backups"`));
	await top();
	await drag(170);
	await state("armed");
	mode = "fail";
	await lift();
	const failed = await state("err");
	if (!/^Could not refresh: the server did not answer\.$/.test(failed.words)) fail(`a failed read says ${failed.words}`);
	await sleep(250);
	await shot("pull-error-390");
	if ((await js(`document.querySelectorAll(".block").length`)) < 1) fail("a failed read took the screen off");
	await gone("the error to go");
	mode = "pass";
	await js(`(location.hash = "#/", true)`);
	await quiet();

	// reduced motion: the pill stays put and only changes state
	await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-reduced-motion", value: "reduce" }] });
	await drag(170);
	await state("armed");
	const still = await js(`(() => { const s = getComputedStyle(document.querySelector(".ptr")); return [s.transitionDuration, s.animationName]; })()`);
	if (still[0] !== "0s" || still[1] !== "none") fail(`with reduced motion the pill has ${still}`);
	mode = "pass";
	await lift();
	await state("done");
	mode = "pass";
	await js(`(dispatchEvent(new HashChangeEvent("hashchange")), true)`);
	await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-reduced-motion", value: "no-preference" }] });
	await gone("the pill to go");

	// a desktop window has no pull
	await send("Emulation.setTouchEmulationEnabled", { enabled: false });
	await send("Emulation.setDeviceMetricsOverride", { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false });
	await until("the wide board", () => js(`!document.querySelector("main.phone")`));
	if (await js(`document.documentElement.classList.contains("ptr-on")`)) fail("the browser's pull is off on a desktop window");
	if ((await js(`getComputedStyle(document.documentElement).overscrollBehaviorY`)) === "none") fail("a desktop window lost its overscroll");
	await shot("board-1440");
	await phone();

	if (errors.length) fail(`the page threw: ${errors.join(" | ")}`);
	console.log("pull test: ok");
	await finish(0);
} catch (e) {
	console.error(`pull test: FAILED: ${e.message}`);
	await finish(1);
}
