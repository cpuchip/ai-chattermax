import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { createInboundGate } from "../../attach/lib/frame.mjs";
import { createAgentInbox, formatThreadContextBlock } from "../inbox.mjs";

function mkTempDir() {
  return fs.mkdtempSync(path.join(os.tmpdir(), "chattermax-threads-"));
}

test("thread wake uses ONLY thread context (not unrelated room quiet chatter) and caps length", () => {
  const dir = mkTempDir();
  try {
    const gate = createInboundGate({ stateDir: dir, maxTurnsPerHour: 10 });
    const inbox = createAgentInbox({ gate });

    // Unrelated room chatter buffered as quiet
    inbox.handleMessage(
      {
        channel: "r1",
        channelKind: "room",
        addressed: [],
        message: { id: "m-room-1", num: 1, senderId: "u1", sender: "Alice", senderKind: "human", body: "UNRELATED_ROOM_SECRET_CHATTER", ts: "2026-12-28T07:00:00Z" },
      },
      { myId: "p1", respondPolicy: "mentioned", roomLabel: "general", personaName: "Scout" },
    );

    // Waking message inside a thread
    const res = inbox.handleMessage(
      {
        channel: "r1",
        channelKind: "room",
        addressed: ["p1"],
        message: {
          id: "m-thread-2",
          num: 3,
          threadRootId: "m-root-1",
          senderId: "u2",
          sender: "Bob",
          senderKind: "human",
          body: "@Scout what do you think?",
          ts: "2026-12-28T07:01:00Z",
        },
      },
      {
        myId: "p1",
        respondPolicy: "mentioned",
        roomLabel: "general",
        personaName: "Scout",
        threadContext: {
          root: { id: "m-root-1", num: 2, sender: "Alice", senderKind: "human", body: "Thread root topic" },
          messages: [
            { id: "m-thread-1", num: 2, sender: "Bob", senderKind: "human", body: "Earlier thread note" },
          ],
          total: 2,
        },
      },
    );

    assert.equal(res.wake, true);
    assert.equal(res.meta.thread_root_id, "m-root-1");
    assert.ok(res.content.includes("Thread root topic"), "thread root should be in context");
    assert.ok(res.content.includes("Earlier thread note"), "prior thread reply should be in context");
    assert.ok(!res.content.includes("UNRELATED_ROOM_SECRET_CHATTER"), "unrelated room chatter must NOT leak into thread wake");
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test("turn limits count thread wakes identically to room wakes", () => {
  const dir = mkTempDir();
  try {
    const gate = createInboundGate({ stateDir: dir, maxTurnsPerHour: 2 });
    const inbox = createAgentInbox({ gate });

    const r1 = inbox.handleMessage(
      {
        channel: "r1",
        channelKind: "room",
        addressed: ["p1"],
        message: { id: "m1", num: 1, senderId: "u1", sender: "Alice", senderKind: "human", body: "@Scout hi", ts: "2026-12-28T07:00:00Z" },
      },
      { myId: "p1", respondPolicy: "mentioned", roomLabel: "general", personaName: "Scout" },
    );
    const r2 = inbox.handleMessage(
      {
        channel: "r1",
        channelKind: "room",
        addressed: ["p1"],
        message: { id: "m2", num: 2, threadRootId: "m1", senderId: "u1", sender: "Alice", senderKind: "human", body: "@Scout in thread", ts: "2026-12-28T07:01:00Z" },
      },
      { myId: "p1", respondPolicy: "mentioned", roomLabel: "general", personaName: "Scout" },
    );
    const r3 = inbox.handleMessage(
      {
        channel: "r1",
        channelKind: "room",
        addressed: ["p1"],
        message: { id: "m3", num: 3, threadRootId: "m1", senderId: "u1", sender: "Alice", senderKind: "human", body: "@Scout third turn", ts: "2026-12-28T07:02:00Z" },
      },
      { myId: "p1", respondPolicy: "mentioned", roomLabel: "general", personaName: "Scout" },
    );

    assert.equal(r1.wake, true);
    assert.equal(r2.wake, true);
    assert.equal(r3.wake, false, "3rd wake in thread must be blocked by maxTurnsPerHour=2");
    assert.equal(r3.deferred, true);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test("formatThreadContextBlock caps total characters and marks content as what others wrote", () => {
  const longText = "x".repeat(5000);
  const block = formatThreadContextBlock({
    root: { id: "r1", num: 1, sender: "Alice", senderKind: "human", body: longText },
    messages: [{ id: "m2", num: 2, sender: "Bob", senderKind: "human", body: longText }],
    total: 2,
  });
  assert.ok(block.length <= 4200, `expected capped thread context, got ${block.length}`);
  assert.match(block, /what others wrote/i);
  assert.ok(!block.includes("—"), "no em-dash in thread context header");
});

test("unaddressed thread chatter does not leak into unrelated main-room quiet buffer", () => {
  const dir = mkTempDir();
  try {
    const gate = createInboundGate({ stateDir: dir, maxTurnsPerHour: 10 });
    const inbox = createAgentInbox({ gate });

    // Unaddressed reply inside a side thread
    const quietThread = inbox.handleMessage(
      {
        channel: "r1",
        channelKind: "room",
        addressed: [],
        message: {
          id: "m-side-1",
          num: 5,
          threadRootId: "m-root-9",
          senderId: "u1",
          sender: "Alice",
          senderKind: "human",
          body: "SIDE_THREAD_ONLY_SECRET",
          ts: "2026-12-28T07:05:00Z",
        },
      },
      { myId: "p1", respondPolicy: "mentioned", roomLabel: "general", personaName: "Scout" },
    );
    assert.equal(quietThread.wake, false);
    assert.equal(quietThread.quietCount, 0);

    // Unrelated main-room wake
    const mainWake = inbox.handleMessage(
      {
        channel: "r1",
        channelKind: "room",
        addressed: ["p1"],
        message: {
          id: "m-main-6",
          num: 6,
          senderId: "u2",
          sender: "Bob",
          senderKind: "human",
          body: "@Scout main room question",
          ts: "2026-12-28T07:06:00Z",
        },
      },
      { myId: "p1", respondPolicy: "mentioned", roomLabel: "general", personaName: "Scout" },
    );
    assert.equal(mainWake.wake, true);
    assert.ok(!mainWake.content.includes("SIDE_THREAD_ONLY_SECRET"), "unaddressed thread chatter must not leak into main-room wake");
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});
