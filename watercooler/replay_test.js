"use strict";
const test = require("node:test");
const assert = require("node:assert");
const { replaySteps, replayDelay } = require("./web/replay.js");

const msg = (id, more) => ({ id, kind: "message", room: "help", text: "hi", ...more });
const react = (id, target) => ({ id, kind: "reaction", room: "help", target });

test("one room, in posting order, with reactions in their place", () => {
  const all = [msg("3"), react("2", "1"), msg("1"), msg("4", { room: "shipped" })];
  assert.deepStrictEqual(replaySteps(all, "help"), ["1", "2", "3"]);
});

test("a slow clock never puts a reply or reaction before its message", () => {
  const all = [react("1", "3"), msg("2", { reply_to: "3" }), msg("3"), react("0", "2")];
  assert.deepStrictEqual(replaySteps(all, "help"), ["3", "1", "2", "0"]);
});

test("deleted messages: their reactions are dropped, their replies kept", () => {
  const all = [react("2", "1"), msg("3", { reply_to: "1" })];
  assert.deepStrictEqual(replaySteps(all, "help"), ["3"]);
});

test("long messages stay longer, up to a limit, and speed shortens the wait", () => {
  const long = msg("1", { text: "x".repeat(8000) });
  assert.ok(replayDelay(msg("1"), 1) < replayDelay(long, 1));
  assert.strictEqual(replayDelay(long, 1), 6000);
  assert.strictEqual(replayDelay(long, 2), 3000);
});
