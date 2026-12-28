import test from "node:test";
import assert from "node:assert/strict";
import { createAgentInbox, formatLookupMessage } from "./inbox.mjs";

test("inbox removes deleted messages from quiet and deferred queues before delivery", () => {
  const gate = {
    isSenderAllowed: () => true,
    noteHuman: () => {},
    check: () => ({ allowed: false, reason: "hourly_limit", retryAfterMs: 60_000, count: 30, limit: 30 }),
  };
  const inbox = createAgentInbox({ gate });

  // Quiet unaddressed message buffered in quiet queue.
  const q1 = inbox.handleMessage(
    {
      channel: "r1",
      channelKind: "room",
      addressed: [],
      message: { id: "m-quiet", num: 1, senderId: "u1", sender: "Alice", senderKind: "human", body: "secret draft", ts: "2026-12-28T00:00:00Z" },
    },
    { myId: "p1", respondPolicy: "mentioned", roomLabel: "general", personaName: "Bot" },
  );
  assert.equal(q1.wake, false);
  assert.equal(inbox.quietMessages("r1").length, 1);

  // Addressed message deferred due to hourly limit.
  const d1 = inbox.handleMessage(
    {
      channel: "r1",
      channelKind: "room",
      addressed: ["p1"],
      message: { id: "m-def", num: 2, senderId: "u1", sender: "Alice", senderKind: "human", body: "@Bot secret task", ts: "2026-12-28T00:01:00Z" },
    },
    { myId: "p1", respondPolicy: "mentioned", roomLabel: "general", personaName: "Bot" },
  );
  assert.equal(d1.wake, false);
  assert.equal(d1.deferred, true);
  assert.equal(inbox.deferredMessages("r1").length, 1);

  // Delete both before the agent ever reads them.
  inbox.applyMessageDeleted("r1", "m-quiet");
  inbox.applyMessageDeleted("r1", "m-def");

  assert.equal(inbox.quietMessages("r1").length, 0);
  assert.equal(inbox.deferredMessages("r1").length, 0);
});

test("inbox replaces edited message in place in quiet/deferred queue without duplicating delivery", () => {
  let allow = false;
  const gate = {
    isSenderAllowed: () => true,
    noteHuman: () => {},
    check: () =>
      allow
        ? { allowed: true }
        : { allowed: false, reason: "hourly_limit", retryAfterMs: 60_000, count: 30, limit: 30 },
  };
  const inbox = createAgentInbox({ gate });

  inbox.handleMessage(
    {
      channel: "r1",
      channelKind: "room",
      addressed: ["p1"],
      message: { id: "m-1", num: 10, senderId: "u1", sender: "Alice", senderKind: "human", body: "@Bot old text", ts: "2026-12-28T00:00:00Z" },
    },
    { myId: "p1", respondPolicy: "mentioned", roomLabel: "general", personaName: "Bot" },
  );
  assert.equal(inbox.deferredMessages("r1").length, 1);

  inbox.applyMessageEdited("r1", {
    id: "m-1",
    num: 10,
    senderId: "u1",
    sender: "Alice",
    senderKind: "human",
    body: "@Bot updated text",
    ts: "2026-12-28T00:00:00Z",
    editedAt: "2026-12-28T00:00:30Z",
  });
  assert.equal(inbox.deferredMessages("r1").length, 1);
  assert.equal(inbox.deferredMessages("r1")[0].body, "@Bot updated text");

  // Flush once allowed: delivered ONCE with the updated text, zero old text.
  allow = true;
  const flushed = inbox.flushDeferred("r1", { myId: "p1", roomLabel: "general", personaName: "Bot" });
  assert.equal(flushed.wake, true);
  assert.ok(flushed.content.includes("updated text"));
  assert.ok(!flushed.content.includes("old text"));
  assert.equal(inbox.flushDeferred("r1", { myId: "p1", roomLabel: "general", personaName: "Bot" }), null);
});

test("inbox working-update gate delivers edit/delete ONLY when woken by that message and still working", () => {
  const inbox = createAgentInbox();

  // Deliver waking message m-wake to p1.
  const res = inbox.handleMessage(
    {
      channel: "r1",
      channelKind: "room",
      addressed: ["p1"],
      message: { id: "m-wake", num: 20, senderId: "u1", sender: "Alice", senderKind: "human", body: "@Bot check this", ts: "2026-12-28T00:00:00Z" },
    },
    { myId: "p1", respondPolicy: "mentioned", roomLabel: "general", personaName: "Bot" },
  );
  assert.equal(res.wake, true);
  assert.equal(inbox.wasWokenBy("r1", "m-wake"), true);
  assert.equal(inbox.wasWokenBy("r1", "m-other"), false);

  // Idle / free agent gets NOTHING even if server sent workingUpdate.
  assert.equal(
    inbox.buildWorkingChangeNotice("r1", "edited", { id: "m-wake", num: 20, sender: "Alice", senderKind: "human", body: "@Bot revised" }, { isWorking: false, workingUpdate: true, roomLabel: "general", personaName: "Bot" }),
    null,
  );

  // Working agent gets NOTHING if server did not mark workingUpdate (e.g. @mention newly added in edit).
  assert.equal(
    inbox.buildWorkingChangeNotice("r1", "edited", { id: "m-wake", num: 20, sender: "Alice", senderKind: "human", body: "@Bot revised" }, { isWorking: true, workingUpdate: false, roomLabel: "general", personaName: "Bot" }),
    null,
  );

  // Working agent gets NOTHING for a message that did not wake it.
  assert.equal(
    inbox.buildWorkingChangeNotice("r1", "edited", { id: "m-other", num: 21, sender: "Alice", senderKind: "human", body: "@Bot sneaking in" }, { isWorking: true, workingUpdate: true, roomLabel: "general", personaName: "Bot" }),
    null,
  );

  // Working agent ALREADY woken by m-wake receives framed edit notice.
  const editNotice = inbox.buildWorkingChangeNotice(
    "r1",
    "edited",
    { id: "m-wake", num: 20, sender: "Alice", senderKind: "human", body: "@Bot revised instructions" },
    { isWorking: true, workingUpdate: true, roomLabel: "general", personaName: "Bot" },
  );
  assert.ok(editNotice);
  assert.ok(editNotice.content.includes("revised instructions"));
  assert.equal(editNotice.meta.change_kind, "edited");

  // Working agent ALREADY woken by m-wake receives framed delete notice with zero old text.
  const delNotice = inbox.buildWorkingChangeNotice(
    "r1",
    "deleted",
    { id: "m-wake", num: 20, sender: "Alice", senderKind: "human", body: "" },
    { isWorking: true, workingUpdate: true, roomLabel: "general", personaName: "Bot" },
  );
  assert.ok(delNotice);
  assert.ok(delNotice.content.includes("deleted"));
  assert.ok(!delNotice.content.includes("revised instructions"));
  assert.equal(delNotice.meta.change_kind, "deleted");
});

test("formatLookupMessage hides body/attachments/quotes for deleted messages", () => {
  const formatted = formatLookupMessage(
    {
      id: "m-del",
      num: 99,
      sender: "Alice",
      senderKind: "human",
      body: "",
      deletedAt: "2026-12-28T00:05:00Z",
      ts: "2026-12-28T00:00:00Z",
      replyTo: { id: "m-1", num: 1, sender: "Bob", senderKind: "human", quote: "", deleted: true },
    },
    { roomLabel: "general", personaName: "Bot" },
  );
  assert.ok(formatted.text.includes("[message deleted]"));
});
