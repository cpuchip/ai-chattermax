import test from "node:test";
import assert from "node:assert/strict";
import { createStatusKeeper, trimStatusNote } from "./status.mjs";

test("createStatusKeeper refreshes working up to 30m since last tool call, clears free on wake, and reports offline", () => {
  const frames = [];
  let tick = null;
  let cleared = 0;
  let nowMs = Date.parse("2026-12-28T06:00:00Z");
  let online = true;

  const keeper = createStatusKeeper({
    sendFrame: (f) => {
      if (!online) return false;
      frames.push(f);
      return true;
    },
    nowFn: () => nowMs,
    intervalMs: 60_000,
    setIntervalFn: (fn) => {
      tick = fn;
      return { id: 1, unref() {} };
    },
    clearIntervalFn: () => {
      cleared++;
      tick = null;
    },
  });

  // Note without room is rejected so private notes never leak server-wide.
  const bad = keeper.setStatus({ state: "working", note: "secret note" });
  assert.equal(bad.ok, false);
  assert.equal(frames.length, 0);

  // Offline send reports sent: false (caller must not claim "status set").
  online = false;
  const offRes = keeper.setStatus({ state: "working" });
  assert.equal(offRes.ok, true);
  assert.equal(offRes.sent, false);
  assert.equal(tick, null);
  online = true;

  // Working with room-scoped note sends immediately and schedules 60s refresh.
  const res = keeper.setStatus({ state: "working", note: "rendering\nshot 4", channel: "r-1" });
  assert.equal(res.ok, true);
  assert.equal(res.sent, true);
  assert.deepEqual(frames[0], { type: "status", state: "working", note: "rendering shot 4", channel: "r-1" });
  assert.ok(tick, "expected refresh interval to be scheduled");

  // Minute 29: still working and refreshes.
  nowMs += 29 * 60_000;
  tick();
  assert.equal(frames.length, 2);
  assert.deepEqual(frames[1], frames[0]);

  // Tool call at minute 29 resets the 30-minute idle window -> carries to minute 59.
  keeper.touchActivity();
  nowMs += 25 * 60_000; // minute 54 (25 min since tool call)
  tick();
  assert.equal(frames.length, 3);
  assert.equal(frames[2].state, "working");

  // Advance another 6 minutes -> 31 min since last tool call -> auto-clears by itself!
  nowMs += 6 * 60_000;
  tick();
  assert.equal(frames.length, 4);
  assert.deepEqual(frames[3], { type: "status", state: "" });
  assert.equal(tick, null);
  assert.equal(keeper.current(), null);

  // Free is cleared when a waking message arrives; working is NOT cleared by clearIfFree.
  keeper.setStatus({ state: "free" });
  assert.equal(frames[frames.length - 1].state, "free");
  assert.equal(keeper.clearIfFree(), true);
  assert.deepEqual(frames[frames.length - 1], { type: "status", state: "" });
  assert.equal(keeper.current(), null);

  keeper.setStatus({ state: "working" });
  assert.equal(keeper.clearIfFree(), false);
  assert.equal(keeper.current().state, "working");

  // Disconnect clears any active working timer.
  keeper.onDisconnect();
  assert.equal(tick, null);
  assert.equal(keeper.current(), null);

  // Long notes are capped at 60 Unicode characters.
  assert.equal([...trimStatusNote("a".repeat(80))].length, 60);
});

test("createStatusKeeper holds non-clear changes inside 5s and sends the latest when 5s elapse; clear goes immediately", () => {
  const frames = [];
  let nowMs = Date.parse("2026-12-28T06:00:00Z");
  let deferredFn = null;
  let deferredDelay = null;
  let deferredCleared = 0;

  const keeper = createStatusKeeper({
    sendFrame: (f) => {
      frames.push(f);
      return true;
    },
    isConnected: () => true,
    nowFn: () => nowMs,
    intervalMs: 60_000,
    minIntervalMs: 5_000,
    setIntervalFn: () => ({ unref() {} }),
    clearIntervalFn: () => {},
    setTimeoutFn: (fn, ms) => {
      deferredFn = fn;
      deferredDelay = ms;
      return { id: 1, unref() {} };
    },
    clearTimeoutFn: () => {
      deferredCleared++;
      deferredFn = null;
    },
  });

  // t=0: working goes out immediately.
  const r1 = keeper.setStatus({ state: "working", note: "plan", channel: "r-1" });
  assert.equal(r1.sent, true);
  assert.equal(frames.length, 1);
  assert.equal(frames[0].state, "working");

  // t=2s: free inside 5s clears working immediately and defers "free" for 3s.
  nowMs += 2_000;
  const r2 = keeper.setStatus({ state: "free" });
  assert.equal(r2.sent, true);
  assert.equal(frames[frames.length - 1].state, "");
  assert.ok(deferredFn, "expected deferred timer for free");
  assert.equal(deferredDelay, 3_000);

  // t=3s: another change ("working") replaces the held "free" so ONLY the latest goes out at t=5s.
  nowMs += 1_000;
  keeper.setStatus({ state: "working", note: "new task", channel: "r-1" });
  assert.equal(deferredDelay, 2_000);

  // t=5s: deferred timer fires and sends ONLY the latest ("working", "new task").
  nowMs += 2_000;
  const fn = deferredFn;
  deferredFn = null;
  fn();
  assert.deepEqual(frames[frames.length - 1], {
    type: "status",
    state: "working",
    note: "new task",
    channel: "r-1",
  });

  // t=6s: defer a change, then explicit clear cancels the held change and sends "" immediately.
  nowMs += 1_000;
  keeper.setStatus({ state: "free" });
  assert.ok(deferredFn);
  const beforeClear = frames.length;
  keeper.setStatus({ state: "" });
  assert.equal(deferredFn, null);
  assert.equal(frames.length, beforeClear + 1);
  assert.deepEqual(frames[frames.length - 1], { type: "status", state: "" });
});
