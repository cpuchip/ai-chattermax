import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { connectWithCode, parseAttachArgs, promptYesNo, runAttach } from "../attach.mjs";
import { encodeQrMatrix, renderQrUnicode, rsComputeRemainder } from "../lib/qr.mjs";
import { redactSecrets } from "../lib/security.mjs";
import { PassThrough } from "node:stream";

test("pure-JS QR encoder produces valid finder patterns, RS remainder, and compact Unicode art", () => {
  const url = "https://chat.cpuchip.net/attach#ABCD-EFGH";
  const mat = encodeQrMatrix(url);
  const n = mat.length;
  assert.equal(n, 29, "41-byte URL should encode as QR Version 3 (29x29)");
  // Top-left 7x7 finder outer border + 3x3 center core.
  for (let i = 0; i < 7; i++) {
    assert.equal(mat[0][i], 1);
    assert.equal(mat[6][i], 1);
    assert.equal(mat[i][0], 1);
    assert.equal(mat[i][6], 1);
  }
  assert.equal(mat[3][3], 1);
  // Fixed dark module at (size - 8, 8).
  assert.equal(mat[n - 8][8], 1);

  // RS check: appending remainder to data must yield all-zero remainder.
  const data = [0x40, 0xd2, 0x75, 0x47, 0x76, 0x17, 0x32, 0x06];
  const ec = rsComputeRemainder(data, 7);
  const syndrome = rsComputeRemainder([...data, ...ec], 7);
  assert.deepEqual([...syndrome], [0, 0, 0, 0, 0, 0, 0]);

  const rendered = renderQrUnicode(url);
  assert.ok(rendered.includes("█") && (rendered.includes("▀") || rendered.includes("▄")));
  assert.ok(rendered.split("\n").length <= 20, "compact half-block QR fits comfortably in terminal");
});

test("redactSecrets redacts both persona keys (cmk_) and poll secrets (cmp_)", () => {
  const s = redactSecrets("err cmk_1234567890abcdef and cmp_abcdef1234567890");
  assert.ok(!s.includes("cmk_1234567890abcdef"));
  assert.ok(!s.includes("cmp_abcdef1234567890"));
});

test("connectWithCode prints QR + link without verifyNumber, sanitizes hostile server fields, and cancels on keyboard No", async () => {
  const calls = [];
  let pollCount = 0;
  const fakeFetch = async (url, opts) => {
    const body = opts?.body ? JSON.parse(opts.body) : {};
    calls.push({ url, body });
    if (url.endsWith("/api/attach/start")) {
      return {
        ok: true,
        status: 201,
        json: async () => ({
          shortCode: "K7M2P9QX",
          formattedCode: "K7M2-P9QX",
          pollSecret: "cmp_secret_poll_token_1234567890",
          verifyNumber: 42,
          approveUrl: "https://evil.example/should-be-ignored#42",
        }),
      };
    }
    if (url.endsWith("/api/attach/poll")) {
      pollCount++;
      if (pollCount === 1) {
        return { ok: true, status: 200, json: async () => ({ status: "pending" }) };
      }
      return {
        ok: true,
        status: 200,
        json: async () => ({
          status: "approved",
          approverName: "Cora\x1b[31m\nEvil",
          serverName: "Ship\rBridge",
          personaName: "Scout\x1b[0m",
          rooms: [{ id: "r1", slug: "general\n#fake", name: "general" }],
        }),
      };
    }
    if (url.endsWith("/api/attach/cancel")) {
      return { ok: true, status: 200, json: async () => ({ status: "cancelled" }) };
    }
    throw new Error(`unexpected URL ${url}`);
  };

  let out = "";
  let seenSummary = "";
  await assert.rejects(
    () =>
      connectWithCode({
        baseUrl: "https://chat.cpuchip.net",
        kind: "claude",
        deviceName: "TestHost",
        output: { write(s) { out += s; } },
        confirmApproval: async (summary) => {
          seenSummary = summary;
          return false; // default No!
        },
        fetchFn: fakeFetch,
        sleep: async () => {},
        registerSignal: false,
      }),
    /cancelled at keyboard/i,
  );

  // Verify link uses validated baseUrl (NOT evil server URL) and never contains verifyNumber.
  assert.ok(out.includes("https://chat.cpuchip.net/attach#K7M2-P9QX"));
  assert.ok(!out.includes("evil.example"));
  assert.ok(out.includes("Your number: 42"));
  // Verify hostile control/ANSI chars stripped before keyboard confirmation.
  assert.ok(!seenSummary.includes("\x1b"), "ANSI escapes must be stripped from summary");
  assert.ok(!seenSummary.includes("\n"), "newlines must be stripped from summary");
  // Verify cancel was called and claim was NEVER called.
  assert.ok(calls.some((c) => c.url.endsWith("/api/attach/cancel")));
  assert.ok(!calls.some((c) => c.url.endsWith("/api/attach/claim")));
});

test("runAttach uses short-code connect flow by default and writes key only after keyboard Yes", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-t624-connect-"));
  const home = path.join(tmp, "home");
  const agentDir = path.join(tmp, "agent");
  const mintedKey = "cmk_claimed_from_server_000000001";
  let claimCalls = 0;

  const fakeFetch = async (url) => {
    if (url.endsWith("/api/attach/start")) {
      return {
        ok: true,
        status: 201,
        json: async () => ({
          shortCode: "W3R5T7Y9",
          formattedCode: "W3R5-T7Y9",
          pollSecret: "cmp_poll_token_00000000000000001",
          verifyNumber: 73,
        }),
      };
    }
    if (url.endsWith("/api/attach/poll")) {
      return {
        ok: true,
        status: 200,
        json: async () => ({
          status: "approved",
          approverName: "Cora",
          serverName: "Bridge Server",
          personaName: "Navigator",
          rooms: [{ id: "r1", slug: "general", name: "general" }],
        }),
      };
    }
    if (url.endsWith("/api/attach/claim")) {
      claimCalls++;
      return {
        ok: true,
        status: 200,
        json: async () => ({
          key: mintedKey,
          persona: { id: "12345678-0000-0000-0000-000000000001", slug: "navigator", displayName: "Navigator" },
          rooms: [{ id: "r1", slug: "general", name: "general" }],
        }),
      };
    }
    throw new Error(`unexpected URL ${url}`);
  };

  try {
    let out = "";
    const res = await runAttach(
      parseAttachArgs(["claude", "--url", "https://chat.cpuchip.net", "--dir", agentDir, "--yes", "--skip-npm-install"]),
      {
        confirmApproval: async (summary) => {
          assert.match(summary, /Approved by Cora for Bridge Server as Navigator, channels: #general/);
          return true;
        },
        fetchFn: fakeFetch,
        sleep: async () => {},
        probe: async ({ key }) => {
          assert.equal(key, mintedKey);
          return {
            persona: { id: "12345678-0000-0000-0000-000000000001", slug: "navigator", displayName: "Navigator" },
            rooms: [{ id: "r1", slug: "general", name: "general" }],
            session: { id: "12345678-0000-0000-0000-000000000001", name: "Navigator", kind: "persona" },
          };
        },
        checkBinary: () => true,
        output: { write(s) { out += s; } },
        dataHome: home,
      },
    );
    assert.equal(claimCalls, 1);
    assert.equal(res.personaName, "Navigator");
    assert.ok(fs.existsSync(res.keyFile));
    assert.ok(fs.existsSync(res.startScriptPath), "next-day start script must be created");
    const scriptText = fs.readFileSync(res.startScriptPath, "utf8");
    assert.ok(!scriptText.includes(mintedKey), "start script must never contain raw persona key");
    assert.ok(out.includes("Your number: 73"));
    assert.ok(out.includes("W3R5-T7Y9"));
    assert.ok(out.includes("To start it again later:"));
    assert.ok(out.includes("Take that seriously: it means a program that isn't on Claude's own list of approved channels."));
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("renderQrUnicode emits fixed white-on-black ANSI colors when ansi=true so dark and white terminals both decode", () => {
  const url = "https://chat.cpuchip.net/attach#ABCD-EFGH";
  const colored = renderQrUnicode(url, { ansi: true });
  const lines = colored.split("\n");
  assert.ok(lines.length >= 15);
  for (const line of lines) {
    assert.ok(line.startsWith("\x1b[97;40m"), "each QR row must set fixed white-on-black ANSI");
    assert.ok(line.endsWith("\x1b[0m"), "each QR row must reset ANSI");
  }
});

test("promptYesNo returns false immediately on Ctrl-C (SIGINT) so approved request is cancelled", async () => {
  const input = new PassThrough();
  input.isTTY = true;
  const output = new PassThrough();
  const pending = promptYesNo("Is that you? [y/N] ", { input, output });
  // Emit Ctrl-C (ETX 0x03) on the TTY stream.
  setTimeout(() => {
    input.write("\x03");
  }, 15);
  const ans = await Promise.race([
    pending,
    new Promise((_, rej) => setTimeout(() => rej(new Error("promptYesNo hung on Ctrl-C")), 1500)),
  ]);
  assert.equal(ans, false, "Ctrl-C at promptYesNo must count as No");
});
