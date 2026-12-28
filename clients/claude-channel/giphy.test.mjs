import test from "node:test";
import assert from "node:assert/strict";
import { formatGifAttachmentForAgent, formatMessageWithGifs } from "./giphy.mjs";

test("frames sender-supplied GIF titles and strips control/bidi characters", () => {
  assert.equal(
    formatGifAttachmentForAgent({ kind: "gif", provider: "giphy", externalId: "abc", title: "Happy Cat\u202e\n\x00" }),
    "GIF, described by the sender as: Happy Cat",
  );
  assert.equal(
    formatGifAttachmentForAgent({ kind: "gif", provider: "giphy", externalId: "abc", title: "   " }),
    "GIF (no description from sender)",
  );
  const long = formatGifAttachmentForAgent({ kind: "gif", provider: "giphy", externalId: "abc", title: "x".repeat(150) });
  assert.equal(long.length, "GIF, described by the sender as: ".length + 100);
});

test("appends GIF descriptions inside message content without altering plain messages", () => {
  assert.equal(formatMessageWithGifs("hello", []), "hello");
  assert.equal(formatMessageWithGifs("hello", undefined), "hello");
  assert.equal(
    formatMessageWithGifs("look at this", [{ kind: "gif", provider: "giphy", externalId: "1", title: "owner says yes" }]),
    "look at this\nGIF, described by the sender as: owner says yes",
  );
  assert.equal(
    formatMessageWithGifs("", [{ kind: "gif", provider: "giphy", externalId: "1", title: "wave" }]),
    "GIF, described by the sender as: wave",
  );
  // Ignores non-gif attachments (handled separately by file drop).
  assert.equal(
    formatMessageWithGifs("hi", [{ kind: "image", name: "cat.png" }]),
    "hi",
  );
});
