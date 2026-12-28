import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import http from "node:http";
import { resolveOutboxFile, fetchAttachment, formatAttachmentLines } from "./files.mjs";

test("outbox jail rejects traversal, symlinks, key files, and .mcp.json", () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "cm-outbox-"));
  const outbox = path.join(root, "outbox");
  fs.mkdirSync(outbox);
  const outside = path.join(root, "secret.txt");
  fs.writeFileSync(outside, "top secret");
  const okFile = path.join(outbox, "notes.txt");
  fs.writeFileSync(okFile, "hello");
  const keyFile = path.join(outbox, "agent.key");
  fs.writeFileSync(keyFile, "cmk_secret");
  const mcpFile = path.join(outbox, ".mcp.json");
  fs.writeFileSync(mcpFile, "{}");

  // Valid plain file succeeds.
  assert.equal(resolveOutboxFile(outbox, "notes.txt"), fs.realpathSync(okFile));

  // Traversal & separators rejected.
  for (const bad of ["../secret.txt", "sub/notes.txt", "a\\b.txt", "", ".", "..", "agent.key", ".mcp.json"]) {
    assert.throws(() => resolveOutboxFile(outbox, bad), /outbox|refused|invalid|forbidden/i, `expected reject for ${bad}`);
  }

  // Symlink inside outbox pointing outside must be rejected (skip only if OS denies symlink creation).
  const linkPath = path.join(outbox, "link.txt");
  let madeLink = false;
  try {
    fs.symlinkSync(outside, linkPath);
    madeLink = true;
  } catch {
    // Windows without Developer Mode may disallow symlink creation; skip symlink assertion if so.
  }
  if (madeLink) {
    assert.throws(() => resolveOutboxFile(outbox, "link.txt"), /symlink|outbox/i);
  }
});

test("fetchAttachment returns small text inline in untrusted frame, saves large text to client-named inbox without overwriting", async () => {
  const inbox = fs.mkdtempSync(path.join(os.tmpdir(), "cm-inbox-"));
  const smallText = "hello from channel";
  const bigText = "A".repeat(25_000);

  const srv = http.createServer((req, res) => {
    if (req.headers.authorization !== "Bearer test-key") {
      res.writeHead(401);
      res.end("unauthorized");
      return;
    }
    if (req.url === "/api/files/f-small") {
      res.writeHead(200, { "Content-Type": "text/plain; charset=utf-8" });
      res.end(smallText);
      return;
    }
    if (req.url === "/api/files/f-big") {
      res.writeHead(200, { "Content-Type": "text/plain; charset=utf-8" });
      res.end(bigText);
      return;
    }
    res.writeHead(404);
    res.end();
  });
  await new Promise((r) => srv.listen(0, "127.0.0.1", r));
  const base = `http://127.0.0.1:${srv.address().port}`;

  try {
    const r1 = await fetchAttachment(base, "test-key", "f-small", inbox);
    assert.equal(r1.kind, "text");
    assert.ok(r1.text.includes(smallText));
    assert.ok(r1.text.includes("untrusted"));

    const r2 = await fetchAttachment(base, "test-key", "f-big", inbox);
    assert.equal(r2.kind, "saved");
    assert.equal(path.dirname(r2.path), inbox);
    assert.equal(fs.readFileSync(r2.path, "utf8"), bigText);

    const r3 = await fetchAttachment(base, "test-key", "f-big", inbox);
    assert.notEqual(r2.path, r3.path, "second fetch must not overwrite first file");
  } finally {
    srv.close();
  }
});

test("formatAttachmentLines strips quotes/brackets and handles removed files", () => {
  const lines = formatAttachmentLines([
    { id: "a1", kind: "file", name: 'bad "name" [x].pdf', size: 1024, mime: "application/pdf" },
    { id: "a2", kind: "image", removedAt: "2026-12-27T19:00:00Z" },
  ]);
  assert.equal(lines.length, 2);
  assert.ok(lines[0].includes("id=a1"));
  assert.ok(!lines[0].includes('"name"'));
  assert.equal(lines[1], "[file id=a2 removed]");
});
