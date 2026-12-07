// The page's own logic in src/lib.js. Run: npm test (from web/).
import test from "node:test";
import assert from "node:assert/strict";
import { dur, ago, cycleAge, label, setZone, since, shown, why } from "../src/lib.js";

test("dur keeps the two largest units", () => {
	assert.equal(dur(9000), "9s");
	assert.equal(dur(41 * 60000), "41m");
	assert.equal(dur((11 * 60 + 5) * 60000), "11h05m");
	assert.equal(dur(11 * 3600000), "11h");
	assert.equal(dur(((3 * 24) + 4) * 3600000), "3d04h");
	assert.equal(dur(3 * 86400000), "3d");
	assert.equal(dur(-5000), "0s");
});

test("ago says just now, minutes, hours, days, then the date", () => {
	setZone("UTC");
	const now = Date.UTC(2026, 11, 6, 12, 0, 0);
	assert.equal(ago(59000, now), "just now");
	assert.equal(ago(37 * 60000, now), "37m ago");
	assert.equal(ago(5 * 3600000, now), "5h ago");
	assert.equal(ago(3 * 86400000, now), "3d ago");
	assert.equal(ago(8 * 86400000, now), "Nov 28");
});

test("cycleAge is how old the last cycle was when the board answered", () => {
	const board = { generated_at: "2026-12-06T12:00:10Z", cycled_at: "2026-12-06T12:00:04Z" };
	assert.equal(cycleAge(board), 6000);
	assert.equal(cycleAge(board, Date.parse("2026-12-06T12:00:30Z")), 26000);
	assert.equal(cycleAge({ generated_at: "2026-12-06T12:00:10Z" }), 0, "before the first cycle");
	assert.equal(cycleAge({ generated_at: "2026-12-06T12:00:00Z", cycled_at: "2026-12-06T12:00:09Z" }), 0, "never negative");
});

test("label says a capitalised name as a word, with the exceptions", () => {
	assert.equal(label("DISK"), "Disk");
	assert.equal(label("BACKUP AGE"), "Backup age");
	assert.equal(label("NAS"), "NAS");
	assert.equal(label("TLS"), "TLS");
});

test("a row's value and since slots", () => {
	const now = Date.parse("2026-12-06T12:00:00Z");
	const row = (o) => ({ kind: "tcp", target: "x:1", state: "GO", since: "2026-12-06T11:00:00Z", detail: "", value: "", ...o });
	assert.equal(since(row({ state: "FAULT" }), now), "Down 1h");
	assert.equal(since(row({ state: "HOLD" }), now), "Hold 1h");
	assert.equal(since(row({ state: "UNKNOWN", detail: "stale 5m" }), now), "Stale 1h");
	assert.equal(since(row({ state: "UNKNOWN" }), now), "No data");
	assert.equal(since(row({ off: true }), now), "Off");
	assert.equal(shown(row({ value: "91%" })), "91%");
	assert.equal(shown(row({ value: "0" })), "");
	assert.equal(shown(row({ value: "91%", quiet: true })), "");
	assert.equal(shown(row({ asleep: true })), "Asleep");
});

test("why a fetch failed", () => {
	assert.equal(why("503"), "the server answered 503");
	assert.equal(why("TypeError: Failed to fetch"), "the server did not answer");
});
