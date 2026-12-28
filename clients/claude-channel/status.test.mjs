import test from "node:test";
import assert from "node:assert/strict";
import { createStatusKeeper, trimStatusNote } from "./status.mjs";

test("createStatusKeeper refreshes working automatically without model tokens and clears on free/disconnect", () => {
  const frames = [];
  let tick = null;
  let cleared = 0;

  const keeper = createStatusKeeper({
    sendFrame: (f) => {
      frames.push(f);
      return true;
    },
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

  // Working with room-scoped note sends immediately and schedules 60s refresh.
  const res = keeper.setStatus({ state: "working", note: "rendering\nshot 4", channel: "r-1" });
  assert.equal(res.ok, true);
  assert.deepEqual(frames[0], { type: "status", state: "working", note: "rendering shot 4", channel: "r-1" });
  assert.ok(tick, "expected refresh interval to be scheduled");

  // Client-side refresh re-sends the same frame without waking any model.
  tick();
  assert.equal(frames.length, 2);
  assert.deepEqual(frames[1], frames[0]);

  // Setting free stops the refresh timer immediately.
  const freeRes = keeper.setStatus({ state: "free" });
  assert.equal(freeRes.ok, true);
  assert.equal(cleared, 1);
  assert.equal(tick, null);
  assert.deepEqual(frames[2], { type: "status", state: "free" });

  // Disconnect clears any active working timer.
  keeper.setStatus({ state: "working" });
  assert.ok(tick);
  keeper.onDisconnect();
  assert.equal(tick, null);
  assert.equal(keeper.current(), null);

  // Long notes are capped at 60 Unicode characters.
  assert.equal([...trimStatusNote("a".repeat(80))].length, 60);
});
