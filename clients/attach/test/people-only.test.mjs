import assert from "node:assert/strict";
import http from "node:http";
import test from "node:test";
import { createGatewayClient } from "../lib/gateway.mjs";

// Minimal RFC 6455 test server in pure Node to verify createGatewayClient
// handles people_only error frames once without waiting for echo timeout or retrying.
import crypto from "node:crypto";

function encodeTextFrame(text) {
  const payload = Buffer.from(text, "utf8");
  let header;
  if (payload.length < 126) {
    header = Buffer.from([0x81, payload.length]);
  } else {
    header = Buffer.alloc(4);
    header[0] = 0x81;
    header[1] = 126;
    header.writeUInt16BE(payload.length, 2);
  }
  return Buffer.concat([header, payload]);
}

function decodeFrames(buf) {
  const frames = [];
  let offset = 0;
  while (offset + 2 <= buf.length) {
    const opcode = buf[offset] & 0x0f;
    const masked = (buf[offset + 1] & 0x80) !== 0;
    let len = buf[offset + 1] & 0x7f;
    offset += 2;
    if (len === 126) {
      if (offset + 2 > buf.length) break;
      len = buf.readUInt16BE(offset);
      offset += 2;
    }
    const maskKey = masked ? buf.subarray(offset, offset + 4) : null;
    if (masked) {
      if (offset + 4 > buf.length) break;
      offset += 4;
    }
    if (offset + len > buf.length) break;
    const data = Buffer.from(buf.subarray(offset, offset + len));
    offset += len;
    if (maskKey) {
      for (let i = 0; i < data.length; i++) data[i] ^= maskKey[i % 4];
    }
    if (opcode === 0x01) frames.push(data.toString("utf8"));
  }
  return frames;
}

test("attach client passes people_only refusal on once and does not retry", async () => {
  const receivedMessages = [];
  const sockets = [];
  const server = http.createServer((req, res) => {
    if (req.url === "/api/persona/rooms") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify({
        persona: { id: "p-1", name: "Cora" },
        rooms: [{ id: "r-1", slug: "chat", name: "chat", peopleOnly: true }],
      }));
      return;
    }
    res.writeHead(404);
    res.end();
  });

  server.on("upgrade", (req, socket) => {
    const key = req.headers["sec-websocket-key"];
    const accept = crypto
      .createHash("sha1")
      .update(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")
      .digest("base64");
    socket.write(
      "HTTP/1.1 101 Switching Protocols\r\n" +
      "Upgrade: websocket\r\n" +
      "Connection: Upgrade\r\n" +
      `Sec-WebSocket-Accept: ${accept}\r\n\r\n`,
    );
    sockets.push(socket);
    socket.write(encodeTextFrame(JSON.stringify({ type: "ready", session: { id: "p-1", name: "Cora", kind: "persona" } })));
    socket.on("data", (chunk) => {
      for (const raw of decodeFrames(chunk)) {
        const f = JSON.parse(raw);
        if (f.type === "message") {
          receivedMessages.push(f);
          socket.write(encodeTextFrame(JSON.stringify({
            type: "error",
            code: "people_only",
            channel: f.channel,
            message: "only people write in this room",
          })));
        }
      }
    });
  });

  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address();
  const baseUrl = `http://127.0.0.1:${port}`;
  const logs = [];
  const errors = [];

  let readyResolve;
  const ready = new Promise((r) => { readyResolve = r; });

  const client = createGatewayClient({
    baseUrl,
    key: "cmk_test_key_0000000000000000000000",
    echoWaitMs: 4_000,
    maxFrameBytes: 400,
    onReady: () => readyResolve(),
    onError: (f) => errors.push(f),
    log: (m) => logs.push(m),
  });

  try {
    client.start();
    await ready;
    const t0 = Date.now();
    // Long message that would split into multiple chunks; must stop after chunk 1 refusal.
    const res = await client.sendMessage("r-1", "word ".repeat(180));
    const elapsed = Date.now() - t0;

    assert.deepEqual(res, [null]);
    assert.ok(elapsed < 1_500, `expected immediate refusal without echo timeout, took ${elapsed}ms`);
    assert.equal(receivedMessages.length, 1, "must not send remaining chunks after people_only refusal");
    assert.equal(errors.length, 1, "onError must fire once");
    assert.equal(errors[0].code, "people_only");
    const refusalLogs = logs.filter((l) => l.includes("only people write in this room"));
    assert.equal(refusalLogs.length, 1, `expected exactly 1 refusal log, got ${JSON.stringify(logs)}`);

    // Force reconnect and verify nothing is retried.
    for (const s of sockets) s.destroy();
    await new Promise((r) => setTimeout(r, 700));
    assert.equal(receivedMessages.length, 1, "must not retry refused message after reconnect");
  } finally {
    client.stop();
    for (const s of sockets) s.destroy();
    server.closeAllConnections?.();
    server.close();
  }
});
