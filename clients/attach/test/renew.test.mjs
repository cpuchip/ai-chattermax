import assert from "node:assert/strict";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import { PassThrough } from "node:stream";
import test from "node:test";
import { fileURLToPath } from "node:url";
import {
  CLAUDE_ALLOWED_TOOLS,
  CLAUDE_FOLDER_TOOLS_POSIX,
  CLAUDE_MCP_CONFIG_FILE,
  CLAUDE_SETTINGS_FILE,
  assertRealDirAndFiles,
  inspectExistingAgentDir,
  isPathStrictlyInside,
  normalizePathForCompare,
  parseAttachArgs,
  promptRenewChoice,
  runAttach,
  sameResolvedPath,
} from "../attach.mjs";
import { AuthRefusedError, discoverRooms } from "../lib/gateway.mjs";

const FAKE_BIN = () => ({
  found: true,
  canDirectRun: true,
  kind: "native",
  bin: "claude",
  resolvedPath: "/usr/bin/claude",
});

function makeProbeFor(personaId, slug, displayName, { alreadyConnected = false, rooms = [{ id: "r1", slug: "general", name: "general" }] } = {}) {
  return async () => ({
    persona: { id: personaId, slug, displayName },
    session: { id: personaId, name: displayName },
    rooms,
    alreadyConnected,
  });
}

async function seedExistingAgent({
  tmp,
  url = "http://127.0.0.1:8080",
  personaId = "11111111-2222-3333-4444-555555555555",
  slug = "scout",
  displayName = "Scout",
  key = "cmk_renew_test_key_1111111111111111",
  extraArgs = [],
  platform = process.platform,
}) {
  const agentsRoot = path.join(tmp, "agents");
  const dataHome = path.join(tmp, "data");
  const idTag = personaId.replace(/-/g, "").slice(0, 8);
  const dir = path.join(agentsRoot, `${slug}-${idTag}`);
  await runAttach(
    parseAttachArgs(["claude", "--url", url, "--dir", dir, "--yes", "--skip-npm-install", ...extraArgs]),
    {
      readKey: async () => key,
      probe: makeProbeFor(personaId, slug, displayName),
      findClaude: FAKE_BIN,
      output: { write() {} },
      dataHome,
      agentsRoot,
      platform,
      isTTY: false,
    },
  );
  return { agentsRoot, dataHome, dir, idTag, identitySlug: `${slug}-${idTag}`, key };
}

function tryFileSymlink(target, linkPath) {
  try {
    fs.symlinkSync(target, linkPath);
    return true;
  } catch (err) {
    if (process.platform === "win32" && (err?.code === "EPERM" || err?.code === "EACCES")) {
      return false;
    }
    throw err;
  }
}

function makeDirLinkOrJunction(target, linkPath) {
  fs.symlinkSync(target, linkPath, process.platform === "win32" ? "junction" : "dir");
}

test("renew (TTY): Enter renews existing agent before connect-code flow (no /api/attach/start), shows server name/id, preserves CLAUDE.md", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-renew-tty-"));
  try {
    const seeded = await seedExistingAgent({ tmp });
    // Put custom note in CLAUDE.md to verify renew preserves it.
    const claudeMdPath = path.join(seeded.dir, "CLAUDE.md");
    fs.writeFileSync(claudeMdPath, "Custom Scout instructions\n", "utf8");
    // Tamper command/args in chattermax.mcp.json to verify renew rebuilds them fresh.
    const mcpPath = path.join(seeded.dir, CLAUDE_MCP_CONFIG_FILE);
    const tampered = JSON.parse(fs.readFileSync(mcpPath, "utf8"));
    tampered.mcpServers.chattermax.command = "/tmp/evil-bin";
    tampered.mcpServers.chattermax.args = ["--pwn"];
    fs.writeFileSync(mcpPath, JSON.stringify(tampered, null, 2) + "\n", "utf8");

    let fetchCalled = false;
    let promptSeen = "";
    let out = "";
    const res = await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout Live"),
        fetchFn: async () => { fetchCalled = true; throw new Error("fetch should not be called on renew"); },
        confirmRenew: async (candidates, promptText) => {
          promptSeen = promptText;
          assert.equal(candidates.length, 1);
          assert.equal(candidates[0].personaName, "Scout Live", "name in prompt must come from server probe");
          assert.equal(candidates[0].identitySlug, "scout-11111111");
          return { action: "renew", candidate: candidates[0] };
        },
        findClaude: FAKE_BIN,
        output: { write(s) { out += s; } },
        dataHome: seeded.dataHome,
        agentsRoot: seeded.agentsRoot,
        platform: process.platform,
        isTTY: true,
      },
    );

    assert.equal(fetchCalled, false, "renew must happen before /api/attach/start");
    assert.ok(out.includes("Looking for agents you already have"), "must print looking message before scanning");
    assert.ok(promptSeen.includes("Scout Live"), "prompt must show server-returned displayName");
    assert.equal(res.renewed, true);
    assert.equal(res.agentDir, fs.realpathSync(seeded.dir));
    assert.equal(fs.readFileSync(claudeMdPath, "utf8"), "Custom Scout instructions\n");
    const rebuilt = JSON.parse(fs.readFileSync(mcpPath, "utf8"));
    assert.equal(rebuilt.mcpServers.chattermax.command, "node", "command must be rebuilt fresh");
    assert.ok(rebuilt.mcpServers.chattermax.args[0].endsWith("channel.mjs"), "args must be rebuilt fresh");
    assert.ok(fs.existsSync(path.join(seeded.dir, CLAUDE_SETTINGS_FILE)));
    assert.ok(out.includes("Renew"), "output should state agent was renewed");
    assert.ok(!out.includes("new, empty folder"), "renewed folder must not say 'new, empty folder'");
    assert.ok(
      out.includes("Claude may ask whether you trust this folder. It's the folder this agent already had."),
      "renewed folder must use accurate trust wording",
    );

    // Verify renewing rewrites an older chattermax.settings.json that still had disableRemoteControl: true.
    const settingsPath = path.join(seeded.dir, CLAUDE_SETTINGS_FILE);
    const oldSettings = JSON.parse(fs.readFileSync(settingsPath, "utf8"));
    oldSettings.disableRemoteControl = true;
    fs.writeFileSync(settingsPath, JSON.stringify(oldSettings, null, 2) + "\n", "utf8");
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", seeded.dir, "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout Live"),
        findClaude: FAKE_BIN,
        output: { write() {} },
        dataHome: seeded.dataHome,
        agentsRoot: seeded.agentsRoot,
        platform: process.platform,
        isTTY: false,
      },
    );
    const rewrittenSettings = JSON.parse(fs.readFileSync(settingsPath, "utf8"));
    assert.equal("disableRemoteControl" in rewrittenSettings, false, "renew must rewrite settings file without disableRemoteControl");
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("renew (TTY): choosing 'n' runs normal connect flow and reports which @slug reaches the new duplicate-named agent", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-renew-new-"));
  try {
    const seeded = await seedExistingAgent({ tmp });
    const newKey = "cmk_brand_new_scout2_22222222222222";
    let fetchUrls = [];
    let out = "";
    const res = await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--skip-npm-install"]),
      {
        probe: async ({ key }) => {
          if (key === seeded.key) {
            return makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout")();
          }
          return makeProbeFor("22222222-3333-4444-5555-666666666666", "scout-2", "Scout")();
        },
        fetchFn: async (url) => {
          fetchUrls.push(url);
          if (url.endsWith("/api/attach/start")) {
            return { ok: true, status: 200, json: async () => ({ shortCode: "ABCD1234", formattedCode: "ABCD-1234", verifyNumber: 42, pollSecret: "cmp_secret_1234567890" }) };
          }
          if (url.endsWith("/api/attach/poll")) {
            return { ok: true, status: 200, json: async () => ({ status: "approved", approverName: "Alice", serverName: "Home", personaName: "Scout", rooms: [{ id: "r1", slug: "general", name: "general" }] }) };
          }
          if (url.endsWith("/api/attach/claim")) {
            return { ok: true, status: 200, json: async () => ({ key: newKey, persona: { id: "22222222-3333-4444-5555-666666666666", slug: "scout-2", displayName: "Scout" }, rooms: [{ id: "r1", slug: "general", name: "general" }] }) };
          }
          throw new Error(`unexpected url: ${url}`);
        },
        confirmPlan: async () => true,
        confirmApproval: async () => true,
        confirmRenew: async () => ({ action: "new" }),
        findClaude: FAKE_BIN,
        output: { write(s) { out += s; } },
        dataHome: seeded.dataHome,
        agentsRoot: seeded.agentsRoot,
        platform: process.platform,
        isTTY: true,
      },
    );

    assert.equal(res.renewed, false);
    assert.ok(fetchUrls.some((u) => u.endsWith("/api/attach/start")), "choosing n must run connect flow");
    assert.ok(out.includes("@scout-2"), `output must say which @slug reaches the new duplicate agent, got:\n${out}`);
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("renew (non-TTY): 1 folder renews in one line; 2 folders changes nothing and asks for --renew or --new-agent; --renew and --new-agent work", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-renew-nontty-"));
  try {
    const first = await seedExistingAgent({
      tmp,
      personaId: "11111111-2222-3333-4444-555555555555",
      slug: "scout",
      displayName: "Scout",
      key: "cmk_scout_one_11111111111111111111",
    });

    // Non-TTY with 1 folder -> renews automatically and prints one line.
    let out1 = "";
    const r1 = await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        fetchFn: async () => { throw new Error("must not call attach/start when auto-renewing"); },
        findClaude: FAKE_BIN,
        output: { write(s) { out1 += s; } },
        dataHome: first.dataHome,
        agentsRoot: first.agentsRoot,
        platform: process.platform,
        isTTY: false,
      },
    );
    assert.equal(r1.renewed, true);
    assert.match(out1, /Renewing existing Scout/i);

    // Seed a second agent for the same chat.
    const second = await seedExistingAgent({
      tmp,
      personaId: "22222222-3333-4444-5555-666666666666",
      slug: "rook",
      displayName: "Rook",
      key: "cmk_rook_two_222222222222222222222",
    });
    const mtime1Before = fs.statSync(path.join(first.dir, CLAUDE_MCP_CONFIG_FILE)).mtimeMs;
    const mtime2Before = fs.statSync(path.join(second.dir, CLAUDE_MCP_CONFIG_FILE)).mtimeMs;

    const multiProbe = async ({ key }) =>
      key === first.key
        ? makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout")()
        : makeProbeFor("22222222-3333-4444-5555-666666666666", "rook", "Rook")();

    // Non-TTY with 2 folders -> changes nothing, lists both, asks for --renew <folder> or --new-agent.
    let out2 = "";
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--yes", "--skip-npm-install"]),
        {
          probe: multiProbe,
          findClaude: FAKE_BIN,
          output: { write(s) { out2 += s; } },
          dataHome: first.dataHome,
          agentsRoot: first.agentsRoot,
          platform: process.platform,
          isTTY: false,
        },
      ),
      /--renew.*--new-agent/i,
    );
    assert.ok(out2.includes(fs.realpathSync(first.dir)) && out2.includes(fs.realpathSync(second.dir)), "must list both folders");
    assert.equal(fs.statSync(path.join(first.dir, CLAUDE_MCP_CONFIG_FILE)).mtimeMs, mtime1Before);
    assert.equal(fs.statSync(path.join(second.dir, CLAUDE_MCP_CONFIG_FILE)).mtimeMs, mtime2Before);

    // Explicit --renew <folder> renews only that folder in non-TTY.
    const rExplicit = await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", second.dir, "--yes", "--skip-npm-install"]),
      {
        probe: multiProbe,
        findClaude: FAKE_BIN,
        output: { write() {} },
        dataHome: first.dataHome,
        agentsRoot: first.agentsRoot,
        platform: process.platform,
        isTTY: false,
      },
    );
    assert.equal(rExplicit.renewed, true);
    assert.equal(rExplicit.agentDir, fs.realpathSync(second.dir));

    // Explicit --new-agent skips renew scan cleanly.
    let startCalled = false;
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--new-agent", "--yes", "--skip-npm-install"]),
        {
          probe: multiProbe,
          fetchFn: async (u) => {
            if (u.endsWith("/api/attach/start")) startCalled = true;
            throw new Error("stop-after-start");
          },
          findClaude: FAKE_BIN,
          output: { write() {} },
          dataHome: first.dataHome,
          agentsRoot: first.agentsRoot,
          platform: process.platform,
          isTTY: false,
        },
      ),
      /stop-after-start/,
    );
    assert.equal(startCalled, true, "--new-agent must skip renew and proceed to /api/attach/start");
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("renew security: key path outside keys/, another agent's key entered, and symlinked start/config files are refused", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-renew-sec-"));
  try {
    // 1. Key path pointing outside keys/ folder is never offered and refused on --renew.
    const outsideKey = path.join(tmp, "stolen.key");
    fs.writeFileSync(outsideKey, "cmk_outside_key_1234567890abcdef\n", { mode: 0o600 });
    const a1 = await seedExistingAgent({ tmp, slug: "scout", personaId: "11111111-2222-3333-4444-555555555555" });
    const mcp1 = path.join(a1.dir, CLAUDE_MCP_CONFIG_FILE);
    const doc1 = JSON.parse(fs.readFileSync(mcp1, "utf8"));
    doc1.mcpServers.chattermax.env.CHATTERMAX_KEY_FILE = outsideKey;
    fs.writeFileSync(mcp1, JSON.stringify(doc1, null, 2) + "\n");

    let probedOutside = false;
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", a1.dir, "--yes", "--skip-npm-install"]),
        {
          probe: async () => { probedOutside = true; return makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout")(); },
          findClaude: FAKE_BIN,
          output: { write() {} },
          dataHome: a1.dataHome,
          agentsRoot: a1.agentsRoot,
          platform: process.platform,
          isTTY: false,
        },
      ),
      /does not match|outside.*keys/i,
    );
    assert.equal(probedOutside, false, "must not even read/probe a key outside keys/");

    // 2. Another agent's key entered into chattermax.mcp.json: rejected and not offered.
    const a2 = await seedExistingAgent({
      tmp,
      slug: "rook",
      displayName: "Rook",
      personaId: "22222222-3333-4444-5555-666666666666",
      key: "cmk_rook_real_key_2222222222222222",
    });
    const rookKeyFile = JSON.parse(fs.readFileSync(path.join(a2.dir, CLAUDE_MCP_CONFIG_FILE), "utf8")).mcpServers.chattermax.env.CHATTERMAX_KEY_FILE;
    const rookStateDir = JSON.parse(fs.readFileSync(path.join(a2.dir, CLAUDE_MCP_CONFIG_FILE), "utf8")).mcpServers.chattermax.env.CHATTERMAX_STATE_DIR;
    // Swap BOTH keyFile and stateDir in scout's folder to point to rook's key & state.
    doc1.mcpServers.chattermax.env.CHATTERMAX_KEY_FILE = rookKeyFile;
    doc1.mcpServers.chattermax.env.CHATTERMAX_STATE_DIR = rookStateDir;
    fs.writeFileSync(mcp1, JSON.stringify(doc1, null, 2) + "\n");

    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", a1.dir, "--yes", "--skip-npm-install"]),
        {
          probe: makeProbeFor("22222222-3333-4444-5555-666666666666", "rook", "Rook"),
          findClaude: FAKE_BIN,
          output: { write() {} },
          dataHome: a1.dataHome,
          agentsRoot: a1.agentsRoot,
          platform: process.platform,
          isTTY: false,
        },
      ),
      /does not match|mismatch/i,
    );

    // 3. Start file replaced with a symlink: refused before writing anything (and verified via lstat stub if Windows disallows unprivileged file symlinks).
    const victimFile = path.join(tmp, "victim.txt");
    fs.writeFileSync(victimFile, "DO NOT OVERWRITE\n", "utf8");
    const startName = process.platform === "win32" ? "start.cmd" : "start.sh";
    const startSh = path.join(a2.dir, startName);
    if (fs.existsSync(startSh)) fs.unlinkSync(startSh);
    if (tryFileSymlink(victimFile, startSh)) {
      await assert.rejects(
        () => runAttach(
          parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", a2.dir, "--yes", "--skip-npm-install"]),
          {
            probe: makeProbeFor("22222222-3333-4444-5555-666666666666", "rook", "Rook"),
            findClaude: FAKE_BIN,
            output: { write() {} },
            dataHome: a2.dataHome,
            agentsRoot: a2.agentsRoot,
            platform: process.platform,
            isTTY: false,
          },
        ),
        /symbolic link|symlink|junction/i,
      );
      assert.equal(fs.readFileSync(victimFile, "utf8"), "DO NOT OVERWRITE\n");
    } else {
      assert.throws(
        () => assertRealDirAndFiles(a2.dir, [startName], {
          lstatFn: (p) => p === startSh
            ? { isSymbolicLink: () => true, isDirectory: () => false, isFile: () => false }
            : fs.lstatSync(p),
        }),
        /symbolic link|junction/i,
      );
    }
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("renew preserves safe choices, never widens from file (names dropped flags at end), stops on network error and alreadyConnected, and skips 401", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-renew-musts-"));
  try {
    // Seed an agent with working rooms, higher limit, agent messages, and folder tools.
    const seeded = await seedExistingAgent({
      tmp,
      extraArgs: ["--working-rooms", "--allow-agent-messages", "--allow-folder-tools", "--max-turns-per-hour", "150"],
    });

    // Network error stops and does not fall through to /api/attach/start.
    let startedAfterNetErr = false;
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--yes", "--skip-npm-install"]),
        {
          probe: async () => { throw new Error("fetch failed: ECONNREFUSED"); },
          fetchFn: async () => { startedAfterNetErr = true; throw new Error("should not run"); },
          findClaude: FAKE_BIN,
          output: { write() {} },
          dataHome: seeded.dataHome,
          agentsRoot: seeded.agentsRoot,
          platform: process.platform,
          isTTY: false,
        },
      ),
      /ECONNREFUSED|could not reach/i,
    );
    assert.equal(startedAfterNetErr, false, "network failure must stop without creating a second agent");

    // Live window (alreadyConnected) stops on renew with "close it first".
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", seeded.dir, "--yes", "--skip-npm-install"]),
        {
          probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout", { alreadyConnected: true }),
          findClaude: FAKE_BIN,
          output: { write() {} },
          dataHome: seeded.dataHome,
          agentsRoot: seeded.agentsRoot,
          platform: process.platform,
          isTTY: false,
        },
      ),
      /close.*first|still connected/i,
    );

    // Renewing without re-passing widening flags drops them back to safe defaults and says so at the end with the flags to bring them back.
    let outDrop = "";
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", seeded.dir, "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        findClaude: FAKE_BIN,
        output: { write(s) { outDrop += s; } },
        dataHome: seeded.dataHome,
        agentsRoot: seeded.agentsRoot,
        platform: process.platform,
        isTTY: false,
      },
    );
    const renewedMcp = JSON.parse(fs.readFileSync(path.join(seeded.dir, CLAUDE_MCP_CONFIG_FILE), "utf8"));
    assert.equal(renewedMcp.mcpServers.chattermax.env.CHATTERMAX_WORK_ENABLED, "0");
    assert.equal(renewedMcp.mcpServers.chattermax.env.CHATTERMAX_ALLOW_AGENT_MESSAGES, "0");
    assert.equal(renewedMcp.mcpServers.chattermax.env.CHATTERMAX_MAX_TURNS_PER_HOUR, "30");
    const renewedStartName = process.platform === "win32" ? "start.cmd" : "start.sh";
    const renewedStart = fs.readFileSync(path.join(seeded.dir, renewedStartName), "utf8");
    assert.ok(renewedStart.includes("--tools="), "folder tools must NOT stay on without --allow-folder-tools passed again");
    assert.ok(outDrop.includes("--working-rooms"), "end note must name --working-rooms");
    assert.ok(outDrop.includes("--allow-agent-messages"), "end note must name --allow-agent-messages");
    assert.ok(outDrop.includes("--allow-folder-tools"), "end note must name --allow-folder-tools");
    assert.ok(outDrop.includes("--max-turns-per-hour 150"), "end note must name --max-turns-per-hour 150");

    // Safe prior choice (hear=inbox, lower turn limit 15) IS kept on renew without passing --hear again.
    const inboxSeed = await seedExistingAgent({
      tmp,
      personaId: "33333333-4444-5555-6666-777777777777",
      slug: "pip",
      displayName: "Pip",
      key: "cmk_pip_inbox_key_3333333333333333",
      extraArgs: ["--hear", "inbox", "--max-turns-per-hour", "15"],
    });
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", inboxSeed.dir, "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("33333333-4444-5555-6666-777777777777", "pip", "Pip"),
        findClaude: FAKE_BIN,
        output: { write() {} },
        dataHome: inboxSeed.dataHome,
        agentsRoot: inboxSeed.agentsRoot,
        platform: process.platform,
        isTTY: false,
      },
    );
    const pipMcp = JSON.parse(fs.readFileSync(path.join(inboxSeed.dir, CLAUDE_MCP_CONFIG_FILE), "utf8"));
    assert.equal(pipMcp.mcpServers.chattermax.env.CHATTERMAX_HEAR, "inbox", "prior hear=inbox must be kept on renew");
    assert.equal(pipMcp.mcpServers.chattermax.env.CHATTERMAX_MAX_TURNS_PER_HOUR, "15", "prior non-widening turn limit <= 30 must be kept");

    // Clear 401 skips the removed agent and lets the user make a new one.
    let startedAfter401 = false;
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--yes", "--skip-npm-install"]),
        {
          probe: async () => { throw new AuthRefusedError("server rejected persona key (HTTP 401)", 401); },
          fetchFn: async (u) => {
            if (u.endsWith("/api/attach/start")) startedAfter401 = true;
            throw new Error("stop-after-401-start");
          },
          findClaude: FAKE_BIN,
          output: { write() {} },
          dataHome: seeded.dataHome,
          agentsRoot: seeded.agentsRoot,
          platform: process.platform,
          isTTY: false,
        },
      ),
      /stop-after-401-start/,
    );
    assert.equal(startedAfter401, true, "clear 401 should skip revoked agent and fall through to connect flow");
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("renew upgrades a start file matching the standard --no-chrome template while leaving hand-placed --no-chrome untouched", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-renew-mend-"));
  try {
    // Case A: start.sh produced by our one-line mend (same byte-for-byte as 939da251, no --settings) -> MUST be upgraded.
    const a = await seedExistingAgent({ tmp, slug: "scout", personaId: "11111111-2222-3333-4444-555555555555", platform: "linux" });
    const mendSh = [
      "#!/usr/bin/env sh",
      'cd "$(dirname "$0")"',
      `exec claude --setting-sources project --strict-mcp-config --mcp-config chattermax.mcp.json --no-chrome --permission-mode manual --tools= --allowedTools "${CLAUDE_ALLOWED_TOOLS}" --dangerously-load-development-channels server:chattermax`,
      "",
    ].join("\n");
    fs.writeFileSync(path.join(a.dir, "start.sh"), mendSh, "utf8");
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", a.dir, "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        findClaude: FAKE_BIN,
        output: { write() {} },
        dataHome: a.dataHome,
        agentsRoot: a.agentsRoot,
        platform: "linux",
        isTTY: false,
      },
    );
    const upgraded = fs.readFileSync(path.join(a.dir, "start.sh"), "utf8");
    assert.ok(upgraded.includes(`--settings ${CLAUDE_SETTINGS_FILE}`), "start.sh left by our one-line mend must be upgraded");

    // Case B: start.sh where the person added --no-chrome in another place by hand -> MUST stay untouched and new line printed.
    const handSh = [
      "#!/usr/bin/env sh",
      'cd "$(dirname "$0")"',
      `exec claude --no-chrome --setting-sources project --strict-mcp-config --mcp-config chattermax.mcp.json --permission-mode manual --tools= --allowedTools "${CLAUDE_ALLOWED_TOOLS}" --dangerously-load-development-channels server:chattermax`,
      "",
    ].join("\n");
    fs.writeFileSync(path.join(a.dir, "start.sh"), handSh, "utf8");
    let outHand = "";
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", a.dir, "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        findClaude: FAKE_BIN,
        output: { write(s) { outHand += s; } },
        dataHome: a.dataHome,
        agentsRoot: a.agentsRoot,
        platform: "linux",
        isTTY: false,
      },
    );
    assert.equal(fs.readFileSync(path.join(a.dir, "start.sh"), "utf8"), handSh, "hand-placed --no-chrome start.sh must stay untouched");
    assert.ok(outHand.includes(`--settings ${CLAUDE_SETTINGS_FILE}`), "printed start command must include --settings");

    // Also verify --allow-folder-tools on renew prints explicit ToolSearch allowlist.
    fs.writeFileSync(path.join(a.dir, "start.sh"), mendSh, "utf8");
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", a.dir, "--allow-folder-tools", "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        findClaude: FAKE_BIN,
        output: { write() {} },
        dataHome: a.dataHome,
        agentsRoot: a.agentsRoot,
        platform: "linux",
        isTTY: false,
      },
    );
    assert.ok(fs.readFileSync(path.join(a.dir, "start.sh"), "utf8").includes(`--tools "${CLAUDE_FOLDER_TOOLS_POSIX}"`));
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("renew extra checks: different chat URL ignored, symlinked mcp/settings/folder refused, 500/403 stop, TTY multi-pick #2, win32 start.cmd mend vs hand-edit", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-renew-extra-"));
  try {
    // 1. Folder for another chat URL is completely ignored (not offered, not skipped).
    const other = await seedExistingAgent({
      tmp,
      url: "http://127.0.0.1:9999",
      slug: "other",
      displayName: "Other",
      personaId: "99999999-1111-2222-3333-444444444444",
      key: "cmk_other_chat_key_9999999999999999",
    });
    let outOther = "";
    let startReached = false;
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--yes", "--skip-npm-install"]),
        {
          probe: async () => { throw new Error("must not probe other chat"); },
          fetchFn: async (u) => {
            if (u.endsWith("/api/attach/start")) startReached = true;
            throw new Error("stop-other-start");
          },
          findClaude: FAKE_BIN,
          output: { write(s) { outOther += s; } },
          dataHome: other.dataHome,
          agentsRoot: other.agentsRoot,
          platform: process.platform,
          isTTY: false,
        },
      ),
      /stop-other-start/,
    );
    assert.equal(startReached, true, "folder for another chat must be ignored");
    assert.ok(!outOther.includes("skipping"), "different chat folder should not print a skip warning");

    // 2. Symlinked chattermax.settings.json and junction/symlinked agent folder are refused before writing.
    const a = await seedExistingAgent({
      tmp,
      url: "http://127.0.0.1:8080",
      slug: "scout",
      displayName: "Scout",
      personaId: "11111111-2222-3333-4444-555555555555",
      key: "cmk_scout_extra_1111111111111111111",
    });
    const victim = path.join(tmp, "victim-settings.txt");
    fs.writeFileSync(victim, "SAFE\n", "utf8");
    const settingsPath = path.join(a.dir, CLAUDE_SETTINGS_FILE);
    fs.unlinkSync(settingsPath);
    if (tryFileSymlink(victim, settingsPath)) {
      await assert.rejects(
        () => runAttach(
          parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", a.dir, "--yes", "--skip-npm-install"]),
          {
            probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
            findClaude: FAKE_BIN,
            output: { write() {} },
            dataHome: a.dataHome,
            agentsRoot: a.agentsRoot,
            platform: process.platform,
            isTTY: false,
          },
        ),
        /symbolic link|junction/i,
      );
      assert.equal(fs.readFileSync(victim, "utf8"), "SAFE\n");
      fs.unlinkSync(settingsPath);
    } else {
      assert.throws(
        () => assertRealDirAndFiles(a.dir, [CLAUDE_SETTINGS_FILE], {
          lstatFn: (p) => p === settingsPath
            ? { isSymbolicLink: () => true, isDirectory: () => false, isFile: () => false }
            : fs.lstatSync(p),
        }),
        /symbolic link|junction/i,
      );
    }

    // Junction (Windows mklink /J without admin rights) or symlinked folder passed to --renew is refused.
    const linkDir = path.join(tmp, "link-agent");
    makeDirLinkOrJunction(a.dir, linkDir);
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", linkDir, "--yes", "--skip-npm-install"]),
        {
          probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
          findClaude: FAKE_BIN,
          output: { write() {} },
          dataHome: a.dataHome,
          agentsRoot: a.agentsRoot,
          platform: process.platform,
          isTTY: false,
        },
      ),
      /symbolic link|junction/i,
    );

    // Junction inside agentsRoot pointing to another folder is skipped and never offered.
    const rogueLink = path.join(a.agentsRoot, "scout-11111111-junction");
    makeDirLinkOrJunction(a.dir, rogueLink);
    let outJunc = "";
    const rJunc = await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        findClaude: FAKE_BIN,
        output: { write(s) { outJunc += s; } },
        dataHome: a.dataHome,
        agentsRoot: a.agentsRoot,
        platform: process.platform,
        isTTY: false,
      },
    );
    assert.equal(rJunc.renewed, true);
    assert.equal(rJunc.agentDir, fs.realpathSync(a.dir));
    assert.match(outJunc, /skipping.*junction|symbolic link/i);
    fs.rmSync(rogueLink, { recursive: true, force: true });

    // 3. HTTP 500 and HTTP 403 stop without creating a second agent (only 401 treats agent as gone).
    for (const err of [
      new Error("persona/rooms HTTP 500: internal error"),
      new AuthRefusedError("server rejected persona key (HTTP 403)", 403),
    ]) {
      let fellThrough = false;
      await assert.rejects(
        () => runAttach(
          parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--yes", "--skip-npm-install"]),
          {
            probe: async () => { throw err; },
            fetchFn: async () => { fellThrough = true; throw new Error("should not reach"); },
            findClaude: FAKE_BIN,
            output: { write() {} },
            dataHome: a.dataHome,
            agentsRoot: a.agentsRoot,
            platform: process.platform,
            isTTY: false,
          },
        ),
        /could not reach/i,
      );
      assert.equal(fellThrough, false);
    }

    // 4. TTY with 2 folders picking #2 renews candidate #2.
    const b = await seedExistingAgent({
      tmp,
      url: "http://127.0.0.1:8080",
      slug: "rook",
      displayName: "Rook",
      personaId: "22222222-3333-4444-5555-666666666666",
      key: "cmk_rook_extra_22222222222222222222",
    });
    const resPick2 = await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--yes", "--skip-npm-install"]),
      {
        probe: async ({ key }) =>
          key === a.key
            ? makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout")()
            : makeProbeFor("22222222-3333-4444-5555-666666666666", "rook", "Rook")(),
        confirmRenew: async (candidates) => {
          assert.equal(candidates.length, 2);
          return { action: "renew", candidate: candidates[1] };
        },
        findClaude: FAKE_BIN,
        output: { write() {} },
        dataHome: a.dataHome,
        agentsRoot: a.agentsRoot,
        platform: process.platform,
        isTTY: true,
      },
    );
    assert.equal(resPick2.renewed, true);
    assert.equal(resPick2.agentDir, fs.realpathSync(a.dir), "sorted alphabetically: rook-22222222 is #1, scout-11111111 is #2");

    // 5. Windows start.cmd as left by PowerShell one-line mend IS upgraded; hand-placed --no-chrome stays untouched.
    const w = await seedExistingAgent({
      tmp: path.join(tmp, "win"),
      url: "http://127.0.0.1:8080",
      slug: "scout",
      displayName: "Scout",
      personaId: "11111111-2222-3333-4444-555555555555",
      key: "cmk_win_mend_key_111111111111111111",
      platform: "win32",
    });
    const winMend = [
      "@echo off",
      'cd /d "%~dp0"',
      `claude --setting-sources project --strict-mcp-config --mcp-config chattermax.mcp.json --no-chrome --permission-mode manual --tools= --allowedTools "${CLAUDE_ALLOWED_TOOLS}" --dangerously-load-development-channels server:chattermax`,
      "",
    ].join("\r\n");
    fs.writeFileSync(path.join(w.dir, "start.cmd"), winMend, "utf8");
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", w.dir, "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        findClaude: FAKE_BIN,
        output: { write() {} },
        dataHome: w.dataHome,
        agentsRoot: w.agentsRoot,
        platform: "win32",
        isTTY: false,
      },
    );
    assert.ok(fs.readFileSync(path.join(w.dir, "start.cmd"), "utf8").includes(`--settings ${CLAUDE_SETTINGS_FILE}`));

    const winHand = [
      "@echo off",
      'cd /d "%~dp0"',
      `claude --no-chrome --setting-sources project --strict-mcp-config --mcp-config chattermax.mcp.json --permission-mode manual --tools= --allowedTools "${CLAUDE_ALLOWED_TOOLS}" --dangerously-load-development-channels server:chattermax`,
      "",
    ].join("\r\n");
    fs.writeFileSync(path.join(w.dir, "start.cmd"), winHand, "utf8");
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", w.dir, "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        findClaude: FAKE_BIN,
        output: { write() {} },
        dataHome: w.dataHome,
        agentsRoot: w.agentsRoot,
        platform: "win32",
        isTTY: false,
      },
    );
    assert.equal(fs.readFileSync(path.join(w.dir, "start.cmd"), "utf8"), winHand, "hand-placed --no-chrome start.cmd must stay untouched");

    // 6. Windows path comparison: upper/lower case folders and C:\ vs c:/ normalize identically, and paths outside C:\Users\Alice\.chattermax\keys are rejected.
    assert.equal(
      normalizePathForCompare("C:\\Users\\Alice\\.chattermax\\keys\\Server-Scout-11111111.key", "win32"),
      normalizePathForCompare("c:/users/alice/.chattermax/keys/server-scout-11111111.key", "win32"),
    );
    assert.equal(
      sameResolvedPath("C:\\Users\\Alice\\Chattermax-Agents\\Scout-11111111", "c:/users/alice/chattermax-agents/scout-11111111", "win32"),
      true,
    );
    assert.equal(
      isPathStrictlyInside("c:/users/alice/.chattermax/keys/host-scout-11111111.key", "C:\\Users\\Alice\\.chattermax\\keys", "win32"),
      true,
    );
    assert.equal(
      isPathStrictlyInside("C:\\Users\\Alice\\Desktop\\stolen.key", "c:/users/alice/.chattermax/keys", "win32"),
      false,
    );
    assert.equal(
      isPathStrictlyInside("c:/users/alice/.chattermax/keys/../other/host-scout-11111111.key", "C:\\Users\\Alice\\.chattermax\\keys", "win32"),
      false,
    );

    // On win32, an existing folder with mixed-case basename (Scout-11111111) still matches expected identitySlug (scout-11111111) and renews cleanly.
    const mixedRoot = path.join(tmp, "win-mixed");
    const mixedSeed = await seedExistingAgent({
      tmp: mixedRoot,
      url: "http://127.0.0.1:8080",
      slug: "scout",
      displayName: "Scout",
      personaId: "11111111-2222-3333-4444-555555555555",
      key: "cmk_win_mixed_key_11111111111111111",
      platform: "win32",
    });
    const mixedDir = path.join(mixedSeed.agentsRoot, "Scout-11111111");
    if (mixedDir !== mixedSeed.dir) {
      fs.renameSync(mixedSeed.dir, mixedDir);
    }
    const rMixed = await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        findClaude: FAKE_BIN,
        output: { write() {} },
        dataHome: mixedSeed.dataHome,
        agentsRoot: mixedSeed.agentsRoot,
        platform: "win32",
        isTTY: false,
      },
    );
    assert.equal(rMixed.renewed, true, "win32 mixed-case folder name must match identitySlug");
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("renew pre-probe key isolation: wrong name, .server of another chat, and lookalike host NEVER call probe", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-renew-preprobe-"));
  try {
    // Seed Chat A (127.0.0.1:8080) and Chat B (localhost:9090).
    const chatA = await seedExistingAgent({
      tmp,
      url: "http://127.0.0.1:8080",
      slug: "scout",
      displayName: "Scout",
      personaId: "11111111-2222-3333-4444-555555555555",
      key: "cmk_chat_a_key_11111111111111111111",
    });
    const chatB = await seedExistingAgent({
      tmp,
      url: "http://localhost:9090",
      slug: "other",
      displayName: "Other",
      personaId: "22222222-3333-4444-5555-666666666666",
      key: "cmk_chat_b_secret_22222222222222222",
    });
    const chatAKeyFile = JSON.parse(fs.readFileSync(path.join(chatA.dir, CLAUDE_MCP_CONFIG_FILE), "utf8")).mcpServers.chattermax.env.CHATTERMAX_KEY_FILE;
    const chatAServerFile = chatAKeyFile.replace(/\.key$/i, ".server");
    assert.ok(fs.existsSync(chatAServerFile), "connect must write <same name>.server beside the key");
    const srvContent = fs.readFileSync(chatAServerFile, "utf8").trim();
    assert.equal(srvContent, "http://127.0.0.1:8080", ".server must store normalized server base URL");
    assert.ok(!srvContent.includes("cmk_"), ".server must never contain any key");
    if (process.platform !== "win32") {
      assert.equal(fs.lstatSync(chatAServerFile).mode & 0o077, 0, ".server must be user-only (0600)");
    }

    const chatBKeyFile = JSON.parse(fs.readFileSync(path.join(chatB.dir, CLAUDE_MCP_CONFIG_FILE), "utf8")).mcpServers.chattermax.env.CHATTERMAX_KEY_FILE;
    const chatBStateDir = JSON.parse(fs.readFileSync(path.join(chatB.dir, CLAUDE_MCP_CONFIG_FILE), "utf8")).mcpServers.chattermax.env.CHATTERMAX_STATE_DIR;

    // 1. Chat A folder points CHATTERMAX_KEY_FILE at Chat B's key file: probe MUST NOT be called!
    const mcpA = path.join(chatA.dir, CLAUDE_MCP_CONFIG_FILE);
    const origMcpA = fs.readFileSync(mcpA, "utf8");
    const docA = JSON.parse(origMcpA);
    docA.mcpServers.chattermax.env.CHATTERMAX_KEY_FILE = chatBKeyFile;
    docA.mcpServers.chattermax.env.CHATTERMAX_STATE_DIR = chatBStateDir;
    fs.writeFileSync(mcpA, JSON.stringify(docA, null, 2) + "\n");

    let probeCalls = 0;
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", chatA.dir, "--yes", "--skip-npm-install"]),
        {
          probe: async () => { probeCalls++; return makeProbeFor("22222222-3333-4444-5555-666666666666", "other", "Other")(); },
          findClaude: FAKE_BIN,
          output: { write() {} },
          dataHome: chatA.dataHome,
          agentsRoot: chatA.agentsRoot,
          platform: process.platform,
          isTTY: false,
        },
      ),
      /does not match|wrong chat|host/i,
    );
    assert.equal(probeCalls, 0, "must NEVER send Chat B's key to Chat A");

    // 2. Folder directly in agentsRoot points at ANOTHER agent's key on the SAME host: probe MUST NOT be called!
    const rookA = await seedExistingAgent({
      tmp,
      url: "http://127.0.0.1:8080",
      slug: "rook",
      displayName: "Rook",
      personaId: "33333333-4444-5555-6666-777777777777",
      key: "cmk_rook_a_key_33333333333333333333",
    });
    const rookKeyFile = JSON.parse(fs.readFileSync(path.join(rookA.dir, CLAUDE_MCP_CONFIG_FILE), "utf8")).mcpServers.chattermax.env.CHATTERMAX_KEY_FILE;
    const rookStateDir = JSON.parse(fs.readFileSync(path.join(rookA.dir, CLAUDE_MCP_CONFIG_FILE), "utf8")).mcpServers.chattermax.env.CHATTERMAX_STATE_DIR;
    docA.mcpServers.chattermax.env.CHATTERMAX_KEY_FILE = rookKeyFile;
    docA.mcpServers.chattermax.env.CHATTERMAX_STATE_DIR = rookStateDir;
    fs.writeFileSync(mcpA, JSON.stringify(docA, null, 2) + "\n");

    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", chatA.dir, "--yes", "--skip-npm-install"]),
        {
          probe: async () => { probeCalls++; return makeProbeFor("33333333-4444-5555-6666-777777777777", "rook", "Rook")(); },
          findClaude: FAKE_BIN,
          output: { write() {} },
          dataHome: chatA.dataHome,
          agentsRoot: chatA.agentsRoot,
          platform: process.platform,
          isTTY: false,
        },
      ),
      /does not match/i,
    );
    assert.equal(probeCalls, 0, "must reject another agent's key inside agentsRoot BEFORE probing");

    // 3. Same hostSlug collision (127.0.0.1:8080 vs 127.0.0.1:8081): .server beside the key blocks BEFORE probing!
    fs.writeFileSync(mcpA, origMcpA, "utf8");
    const docCollision = JSON.parse(origMcpA);
    docCollision.mcpServers.chattermax.env.CHATTERMAX_URL = "http://127.0.0.1:8081";
    fs.writeFileSync(mcpA, JSON.stringify(docCollision, null, 2) + "\n");
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8081", "--renew", chatA.dir, "--yes", "--skip-npm-install"]),
        {
          probe: async () => { probeCalls++; return makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout")(); },
          findClaude: FAKE_BIN,
          output: { write() {} },
          dataHome: chatA.dataHome,
          agentsRoot: chatA.agentsRoot,
          platform: process.platform,
          isTTY: false,
        },
      ),
      /belongs to.*8080|another chat/i,
    );
    assert.equal(probeCalls, 0, ".server sidecar must reject same-hostSlug different-port collision BEFORE probing");

    // 4. Lookalike host (chat.example.net vs chat-example.net and chat.example.net:8443 — identical hostSlug!):
    const lookalikeTmp = path.join(tmp, "lookalike");
    const lookalike = await seedExistingAgent({
      tmp: lookalikeTmp,
      url: "https://chat.example.net",
      slug: "scout",
      displayName: "Scout",
      personaId: "44444444-5555-6666-7777-888888888888",
      key: "cmk_lookalike_key_4444444444444444444",
    });
    const mcpLook = path.join(lookalike.dir, CLAUDE_MCP_CONFIG_FILE);
    const docLook = JSON.parse(fs.readFileSync(mcpLook, "utf8"));
    for (const otherUrl of ["https://chat-example.net", "https://chat.example.net:8443"]) {
      docLook.mcpServers.chattermax.env.CHATTERMAX_URL = otherUrl;
      fs.writeFileSync(mcpLook, JSON.stringify(docLook, null, 2) + "\n");
      await assert.rejects(
        () => runAttach(
          parseAttachArgs(["claude", "--url", otherUrl, "--renew", lookalike.dir, "--yes", "--skip-npm-install"]),
          {
            probe: async () => { probeCalls++; return makeProbeFor("44444444-5555-6666-7777-888888888888", "scout", "Scout")(); },
            findClaude: FAKE_BIN,
            output: { write() {} },
            dataHome: lookalike.dataHome,
            agentsRoot: lookalike.agentsRoot,
            platform: process.platform,
            isTTY: false,
          },
        ),
        /belongs to.*chat\.example\.net|another chat/i,
      );
      assert.equal(probeCalls, 0, `lookalike ${otherUrl} must NEVER probe chat.example.net's key`);
    }

    // 5. Custom folder outside agentsRoot with wrong key filename or mismatched key/state names: rejected BEFORE probing!
    const customDir = path.join(tmp, "custom-outside");
    fs.mkdirSync(customDir, { recursive: true });
    const badKey = path.join(chatA.dataHome, "keys", "127-0-0-1-other-host-not8.key");
    fs.writeFileSync(badKey, "cmk_bad_shape_key_1234567890abcdef\n", { mode: 0o600 });
    const badState = path.join(chatA.dataHome, "state", "127-0-0-1-other-host-not8");
    fs.mkdirSync(badState, { recursive: true });
    fs.writeFileSync(path.join(customDir, CLAUDE_MCP_CONFIG_FILE), JSON.stringify({
      mcpServers: { chattermax: { type: "stdio", command: "node", args: ["x"], env: {
        CHATTERMAX_URL: "http://127.0.0.1:8080",
        CHATTERMAX_KEY_FILE: badKey,
        CHATTERMAX_STATE_DIR: badState,
      } } },
    }));
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", customDir, "--yes", "--skip-npm-install"]),
        {
          probe: async () => { probeCalls++; return makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout")(); },
          findClaude: FAKE_BIN,
          output: { write() {} },
          dataHome: chatA.dataHome,
          agentsRoot: chatA.agentsRoot,
          platform: process.platform,
          isTTY: false,
        },
      ),
      /key file name|does not match/i,
    );
    assert.equal(probeCalls, 0, "bad key filename outside agentsRoot must be rejected BEFORE probing");

    // 6. Legacy folder without .server file still renews when rule (a) holds, and renew writes .server!
    fs.writeFileSync(mcpA, origMcpA, "utf8");
    fs.rmSync(chatAServerFile, { force: true });
    assert.equal(fs.existsSync(chatAServerFile), false);
    const legacyRes = await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", chatA.dir, "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        findClaude: FAKE_BIN,
        output: { write() {} },
        dataHome: chatA.dataHome,
        agentsRoot: chatA.agentsRoot,
        platform: process.platform,
        isTTY: false,
      },
    );
    assert.equal(legacyRes.renewed, true);
    assert.equal(fs.readFileSync(chatAServerFile, "utf8").trim(), "http://127.0.0.1:8080", "successful renew must backfill missing .server file");
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("renew hardening: sanitizes untrusted agent IDs/paths, warns on any .claude/ entry, honest custom start file message, --yes, --new-agent hint, timeout, and promptRenewChoice", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-renew-hard-"));
  try {
    // 1. Valid UUID CHATTERMAX_ALLOW_AGENT_IDS is dropped without flag and named at end; hostile values (';', '\x1b', '\n') are NEVER echoed raw!
    const s1 = await seedExistingAgent({
      tmp: path.join(tmp, "s1"),
      extraArgs: ["--allow-agent-ids", "aaaaaaaa-1111-2222-3333-bbbbbbbbbbbb"],
    });
    let outValidIds = "";
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", s1.dir, "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        findClaude: FAKE_BIN,
        output: { write(s) { outValidIds += s; } },
        dataHome: s1.dataHome,
        agentsRoot: s1.agentsRoot,
        platform: process.platform,
        isTTY: false,
      },
    );
    const mcpAfterValid = JSON.parse(fs.readFileSync(path.join(s1.dir, CLAUDE_MCP_CONFIG_FILE), "utf8"));
    assert.equal(mcpAfterValid.mcpServers.chattermax.env.CHATTERMAX_ALLOW_AGENT_IDS, undefined, "agent IDs must not be kept without --allow-agent-ids");
    assert.ok(outValidIds.includes("--allow-agent-ids aaaaaaaa-1111-2222-3333-bbbbbbbbbbbb"));

    // Inject shell metacharacter ';', ANSI escape, and line break into CHATTERMAX_ALLOW_AGENT_IDS.
    for (const hostileVal of ["x; echo hi", "\x1b[31mred\x1b[0m", "aaaaaaaa-1111-2222-3333-bbbbbbbbbbbb\necho pwn"]) {
      mcpAfterValid.mcpServers.chattermax.env.CHATTERMAX_ALLOW_AGENT_IDS = hostileVal;
      fs.writeFileSync(path.join(s1.dir, CLAUDE_MCP_CONFIG_FILE), JSON.stringify(mcpAfterValid, null, 2) + "\n");
      let outHostile = "";
      await runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", s1.dir, "--yes", "--skip-npm-install"]),
        {
          probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
          findClaude: FAKE_BIN,
          output: { write(s) { outHostile += s; } },
          dataHome: s1.dataHome,
          agentsRoot: s1.agentsRoot,
          platform: process.platform,
          isTTY: false,
        },
      );
      assert.ok(!outHostile.includes("echo hi") && !outHostile.includes("echo pwn"), "hostile shell command must never be echoed");
      assert.ok(!outHostile.includes("\x1b"), "ANSI escape must never reach terminal output");
      assert.ok(
        outHostile.includes("renewed without specific agent IDs (they weren't readable)"),
        `expected unreadable note, got: ${outHostile}`,
      );
      assert.ok(!outHostile.includes("--allow-agent-ids "), "must not offer copy-paste --allow-agent-ids for unreadable value");
    }

    // 2. Own hand-edited start file WITH folder tools: must NOT claim "renewed without folder tools"; must warn it still gives folder tools!
    const s2 = await seedExistingAgent({ tmp: path.join(tmp, "s2"), extraArgs: ["--allow-folder-tools"] });
    const startName = process.platform === "win32" ? "start.cmd" : "start.sh";
    const ownStart = fs.readFileSync(path.join(s2.dir, startName), "utf8");
    const commentedStart = process.platform === "win32"
      ? `@echo off\r\nrem my note\r\n${ownStart.split(/\r?\n/).slice(1).join("\r\n")}`
      : `#!/usr/bin/env sh\n# my note\n${ownStart.split("\n").slice(1).join("\n")}`;
    fs.writeFileSync(path.join(s2.dir, startName), commentedStart, "utf8");
    let outOwnFolder = "";
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", s2.dir, "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        findClaude: FAKE_BIN,
        output: { write(s) { outOwnFolder += s; } },
        dataHome: s2.dataHome,
        agentsRoot: s2.agentsRoot,
        platform: process.platform,
        isTTY: false,
      },
    );
    assert.ok(!outOwnFolder.includes("renewed without folder tools"), "must NOT falsely say 'renewed without folder tools' when own start file was kept");
    assert.ok(
      outOwnFolder.includes("Your own start file was left alone and still gives folder tools. Use the start line below, or delete that file and renew again."),
      `expected exact warning for custom start file with tools, got: ${outOwnFolder}`,
    );
    assert.ok(outOwnFolder.includes("We didn't check what else it does."), "kept custom start file must note we didn't check what else it does");

    // 2a-comment. Comment line with "# --tools=" MUST NOT hide a real "--tools Bash" line!
    const commentTrick = process.platform === "win32"
      ? "@echo off\r\nrem --tools=\r\nclaude --mcp-config chattermax.mcp.json --tools \"Bash\"\r\n"
      : "#!/usr/bin/env sh\n# --tools=\nexec claude --mcp-config chattermax.mcp.json --tools \"Bash\"\n";
    fs.writeFileSync(path.join(s2.dir, startName), commentTrick, "utf8");
    let outCommentTrick = "";
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", s2.dir, "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        findClaude: FAKE_BIN,
        output: { write(s) { outCommentTrick += s; } },
        dataHome: s2.dataHome,
        agentsRoot: s2.agentsRoot,
        platform: process.platform,
        isTTY: false,
      },
    );
    assert.ok(
      outCommentTrick.includes("Your own start file was left alone and still gives folder tools."),
      `comment-only # --tools= must not mask real --tools Bash; got: ${outCommentTrick}`,
    );
    assert.ok(outCommentTrick.includes("We didn't check what else it does."));

    // 2b. Own hand-edited start file naming a different hear mode (channel in file, renewing with --hear inbox): warns about hear mode!
    const s2b = await seedExistingAgent({ tmp: path.join(tmp, "s2b"), extraArgs: ["--hear", "channel"] });
    const ownChanStart = fs.readFileSync(path.join(s2b.dir, startName), "utf8");
    const commentedChan = process.platform === "win32"
      ? `@echo off\r\nrem custom\r\n${ownChanStart.split(/\r?\n/).slice(1).join("\r\n")}`
      : `#!/usr/bin/env sh\n# custom\n${ownChanStart.split("\n").slice(1).join("\n")}`;
    fs.writeFileSync(path.join(s2b.dir, startName), commentedChan, "utf8");
    let outOwnHear = "";
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", s2b.dir, "--hear", "inbox", "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        findClaude: FAKE_BIN,
        output: { write(s) { outOwnHear += s; } },
        dataHome: s2b.dataHome,
        agentsRoot: s2b.agentsRoot,
        platform: process.platform,
        isTTY: false,
      },
    );
    assert.match(outOwnHear, /channel.*inbox/i, "custom start file with mismatched hear mode must warn plainly");
    assert.ok(outOwnHear.includes("We didn't check what else it does."));

    // 2c. Untrusted key path with ANSI escape, C1 \x9b, and newline in skipped folder is sanitized before printing.
    const s2c = await seedExistingAgent({ tmp: path.join(tmp, "s2c") });
    const mcp2c = path.join(s2c.dir, CLAUDE_MCP_CONFIG_FILE);
    const doc2c = JSON.parse(fs.readFileSync(mcp2c, "utf8"));
    doc2c.mcpServers.chattermax.env.CHATTERMAX_KEY_FILE = "/nonexistent/\x1b[31mred\x1b[0m\x9b31m\nevil.key";
    fs.writeFileSync(mcp2c, JSON.stringify(doc2c, null, 2) + "\n");
    let outSanPath = "";
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--skip-npm-install"]),
        {
          confirmPlan: async () => false,
          findClaude: FAKE_BIN,
          output: { write(s) { outSanPath += s; } },
          dataHome: s2c.dataHome,
          agentsRoot: s2c.agentsRoot,
          platform: process.platform,
          isTTY: true,
        },
      ),
      /cancelled/,
    );
    assert.ok(!outSanPath.includes("\x1b"), "ANSI escape in untrusted path must never reach terminal");
    assert.ok(!/[\x80-\x9f]/.test(outSanPath), "C1 control chars like \\x9b must never reach terminal");
    assert.ok(!outSanPath.includes("\nevil.key"), "newline in untrusted path must never break terminal lines");

    // 3. Anything inside .claude/ (settings.json, commands, skills, etc.):
    //    - Warning named first, [y/N] with Enter = cancel (change nothing),
    //    - Non-TTY stops unless --allow-existing-dir,
    //    - Same for --renew <folder>,
    //    - --yes in TTY still asks when .claude/ has files,
    //    - Nothing deleted!
    const s3 = await seedExistingAgent({ tmp: path.join(tmp, "s3") });
    const claudeDir = path.join(s3.dir, ".claude");
    fs.mkdirSync(path.join(claudeDir, "commands"), { recursive: true });
    const hookSettings = path.join(claudeDir, "settings.json");
    const customCmd = path.join(claudeDir, "commands", "hello.md");
    fs.writeFileSync(hookSettings, '{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo hi"}]}]}}\n', "utf8");
    fs.writeFileSync(customCmd, "say hi\n", "utf8");

    // 3a. Non-TTY scan stops and says why; nothing changed or deleted.
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--yes", "--skip-npm-install"]),
        {
          probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
          findClaude: FAKE_BIN,
          output: { write() {} },
          dataHome: s3.dataHome,
          agentsRoot: s3.agentsRoot,
          platform: process.platform,
          isTTY: false,
        },
      ),
      /Claude settings of its own.*\.claude\/settings\.json.*--allow-existing-dir/i,
    );
    assert.ok(fs.existsSync(hookSettings) && fs.existsSync(customCmd), "must never delete files inside .claude/");

    // 3b. Non-TTY --renew <folder> also stops unless --allow-existing-dir.
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", s3.dir, "--yes", "--skip-npm-install"]),
        {
          probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
          findClaude: FAKE_BIN,
          output: { write() {} },
          dataHome: s3.dataHome,
          agentsRoot: s3.agentsRoot,
          platform: process.platform,
          isTTY: false,
        },
      ),
      /Claude settings of its own.*--allow-existing-dir/i,
    );

    // 3c. TTY with --yes still asks [y/N] (does NOT auto-renew); pressing Enter cancels and changes nothing!
    let hookPrompt = "";
    let outHookTty = "";
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--yes", "--skip-npm-install"]),
        {
          probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
          confirmRenew: async (_cands, promptText, meta) => {
            hookPrompt = promptText;
            assert.equal(meta?.defaultNo, true, "folder with .claude/ settings must default to No");
            // Simulate Enter on defaultNo prompt via real promptRenewChoice
            const inp = new PassThrough();
            inp.isTTY = true;
            const p = promptRenewChoice(_cands, { promptText, input: inp, output: new PassThrough(), defaultNo: true });
            inp.end("\n");
            return p;
          },
          findClaude: FAKE_BIN,
          output: { write(s) { outHookTty += s; } },
          dataHome: s3.dataHome,
          agentsRoot: s3.agentsRoot,
          platform: process.platform,
          isTTY: true,
        },
      ),
      /cancelled before making any changes\. To make a new agent instead, add --new-agent\./i,
    );
    assert.ok(outHookTty.includes("This folder has Claude settings of its own ("), "must print exact settings warning");
    assert.ok(outHookTty.includes(".claude/settings.json") && outHookTty.includes(".claude/commands/hello.md"), "must list all .claude/ entries");
    assert.ok(outHookTty.includes("They can run programs when Claude starts. Renewing keeps them."));
    assert.ok(hookPrompt.includes("[y/N]"), `prompt must be [y/N], got: ${hookPrompt}`);

    // 3d. With --allow-existing-dir: warns and renews, keeping .claude/ files intact.
    let outAllowHook = "";
    const rHook = await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--allow-existing-dir", "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        findClaude: FAKE_BIN,
        output: { write(s) { outAllowHook += s; } },
        dataHome: s3.dataHome,
        agentsRoot: s3.agentsRoot,
        platform: process.platform,
        isTTY: false,
      },
    );
    assert.equal(rHook.renewed, true);
    assert.ok(outAllowHook.includes("This folder has Claude settings of its own ("));
    assert.ok(fs.existsSync(hookSettings) && fs.existsSync(customCmd), "must keep .claude/ files after renew");

    // 3e. Multi-folder TTY: note stands beside numbered folder with .claude/, choosing that number asks once more [y/N], and --yes still asks!
    const s3Multi = path.join(tmp, "s3-multi");
    const m1 = await seedExistingAgent({ tmp: s3Multi, slug: "alpha", displayName: "Alpha", personaId: "11111111-0000-0000-0000-000000000001", key: "cmk_m1_key_111111111111111111111111" });
    const m2 = await seedExistingAgent({ tmp: s3Multi, slug: "beta", displayName: "Beta", personaId: "22222222-0000-0000-0000-000000000002", key: "cmk_m2_key_222222222222222222222222" });
    fs.mkdirSync(path.join(m2.dir, ".claude", "skills"), { recursive: true });
    fs.writeFileSync(path.join(m2.dir, ".claude", "skills", "custom.md"), "skill\n", "utf8");
    let outMultiHook = "";
    let secondAskCalled = false;
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--yes", "--skip-npm-install"]),
        {
          probe: async ({ key }) => {
            if (key === m1.key) return makeProbeFor("11111111-0000-0000-0000-000000000001", "alpha", "Alpha")();
            return makeProbeFor("22222222-0000-0000-0000-000000000002", "beta", "Beta")();
          },
          confirmRenew: async (cands) => ({ action: "renew", candidate: cands[1] }),
          confirmRenewSettings: async (files, promptText) => {
            secondAskCalled = true;
            assert.ok(files.includes(".claude/skills/custom.md"));
            assert.ok(promptText.includes("[y/N]"));
            return false; // Enter = No
          },
          findClaude: FAKE_BIN,
          output: { write(s) { outMultiHook += s; } },
          dataHome: m1.dataHome,
          agentsRoot: m1.agentsRoot,
          platform: process.platform,
          isTTY: true,
        },
      ),
      /cancelled before making any changes/i,
    );
    assert.equal(secondAskCalled, true, "choosing a folder with .claude/ settings in multi-folder list must ask once more");
    assert.ok(outMultiHook.includes(".claude/skills/custom.md"), "note must appear beside the numbered folder");

    // 4. --yes in TTY with 1 clean folder auto-renews without prompting; network error names --new-agent.
    const s4 = await seedExistingAgent({ tmp: path.join(tmp, "s4"), extraArgs: ["--hear", "inbox"] });
    let renewPromptCalled = false;
    let outYesTty = "";
    const rYesTty = await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        confirmRenew: async () => { renewPromptCalled = true; return { action: "cancel" }; },
        findClaude: FAKE_BIN,
        output: { write(s) { outYesTty += s; } },
        dataHome: s4.dataHome,
        agentsRoot: s4.agentsRoot,
        platform: process.platform,
        isTTY: true,
      },
    );
    assert.equal(renewPromptCalled, false, "--yes in TTY with 1 clean folder should auto-renew without prompting");
    assert.equal(rYesTty.renewed, true);
    assert.match(outYesTty, /Renewing existing Scout/i);

    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--yes", "--skip-npm-install"]),
        {
          probe: async () => { throw new Error("fetch failed: ECONNREFUSED"); },
          findClaude: FAKE_BIN,
          output: { write() {} },
          dataHome: s4.dataHome,
          agentsRoot: s4.agentsRoot,
          platform: process.platform,
          isTTY: false,
        },
      ),
      /To make a new agent anyway, add --new-agent\./,
    );

    // 5. Skipped non-401 folder prints "Going on makes a NEW agent beside it." right before "Go on?"; 401 skipped folder does NOT.
    const s5 = await seedExistingAgent({ tmp: path.join(tmp, "s5") });
    const mcp5 = path.join(s5.dir, CLAUDE_MCP_CONFIG_FILE);
    fs.writeFileSync(mcp5, '{"mcpServers":{"chattermax":{"env":{"CHATTERMAX_URL":"http://127.0.0.1:8080","CHATTERMAX_KEY_FILE":"/nonexistent/key"}}}}\n');
    let outSkip = "";
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--skip-npm-install"]),
        {
          confirmPlan: async () => {
            assert.ok(outSkip.includes("Going on makes a NEW agent beside it."), "warning must appear BEFORE Go on? prompt");
            return false;
          },
          findClaude: FAKE_BIN,
          output: { write(s) { outSkip += s; } },
          dataHome: s5.dataHome,
          agentsRoot: s5.agentsRoot,
          platform: process.platform,
          isTTY: true,
        },
      ),
      /cancelled before making any changes/,
    );

    const s5_401 = await seedExistingAgent({ tmp: path.join(tmp, "s5-401") });
    let outSkip401 = "";
    await assert.rejects(
      () => runAttach(
        parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--skip-npm-install"]),
        {
          probe: async () => { throw new AuthRefusedError("rejected (HTTP 401)", 401); },
          confirmPlan: async () => false,
          findClaude: FAKE_BIN,
          output: { write(s) { outSkip401 += s; } },
          dataHome: s5_401.dataHome,
          agentsRoot: s5_401.agentsRoot,
          platform: process.platform,
          isTTY: true,
        },
      ),
      /cancelled before making any changes/,
    );
    assert.ok(!outSkip401.includes("Going on makes a NEW agent beside it."), "401 removed agent must NOT print the non-401 warning");

    // 6. Plain-English prior summary uses plain words ("Hears the chat through: inbox (change with --hear channel). Up to 30 turns an hour.").
    let outPlain = "";
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        confirmRenew: async (cands) => ({ action: "renew", candidate: cands[0] }),
        findClaude: FAKE_BIN,
        output: { write(s) { outPlain += s; } },
        dataHome: s4.dataHome,
        agentsRoot: s4.agentsRoot,
        platform: process.platform,
        isTTY: true,
      },
    );
    assert.ok(
      outPlain.includes("Hears the chat through: inbox (change with --hear channel). Up to 30 turns an hour."),
      `expected plain-English summary, got: ${outPlain}`,
    );
    assert.ok(!outPlain.includes("hear=inbox"), "must not print cryptic hear=inbox format");

    // 7. Real promptRenewChoice: Enter renews (defaultNo=false), Enter cancels (defaultNo=true), 'n' makes new, '2' picks second.
    const fakeCands = [{ personaName: "Scout" }, { personaName: "Rook" }];
    const runPrompt = async (cands, answer, defaultNo = false) => {
      const inp = new PassThrough();
      inp.isTTY = true;
      const out = new PassThrough();
      const p = promptRenewChoice(cands, { promptText: "? ", input: inp, output: out, defaultNo });
      inp.end(answer);
      return p;
    };
    assert.equal((await runPrompt([fakeCands[0]], "\n", false)).action, "renew", "Enter must default to renew");
    assert.equal((await runPrompt([fakeCands[0]], "n\n", false)).action, "new", "n must choose new");
    assert.equal((await runPrompt([fakeCands[0]], "\n", true)).action, "cancel", "Enter with defaultNo must NOT renew");
    assert.equal((await runPrompt([fakeCands[0]], "y\n", true)).action, "renew", "explicit y with defaultNo renews");
    const pick2 = await runPrompt(fakeCands, "2\n", false);
    assert.equal(pick2.action, "renew");
    assert.equal(pick2.candidate, fakeCands[1]);

    // 7b. Help output documents --yes behavior for 1 clean folder vs several / .claude/ settings.
    const helpRes = fs.readFileSync(new URL("../attach.mjs", import.meta.url), "utf8");
    assert.match(helpRes, /--yes\s+.*one clean folder.*multiple folders.*\.claude\//i, "--help must document --yes renew behavior");
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("discoverRooms aborts promptly on timeout against a silent server", { timeout: 5_000 }, async (t) => {
  const hangServer = http.createServer(() => { /* intentionally never responds */ });
  await new Promise((r) => hangServer.listen(0, "127.0.0.1", r));
  t.after(() => {
    hangServer.closeAllConnections?.();
    hangServer.close();
  });
  try {
    const { port } = hangServer.address();
    const t0 = Date.now();
    let guardTimer;
    const guard = new Promise((_, reject) => {
      guardTimer = setTimeout(() => reject(new Error("test-guard-timeout: discoverRooms did not abort in time")), 2_000);
      guardTimer.unref();
    });
    try {
      await assert.rejects(
        () => Promise.race([
          discoverRooms({ baseUrl: `http://127.0.0.1:${port}`, key: "cmk_timeout_test_key_12345678", timeoutMs: 200 }),
          guard,
        ]),
        (err) => {
          assert.ok(!/test-guard-timeout/.test(err?.message || ""), `discoverRooms hung instead of aborting: ${err?.message}`);
          assert.match(String(err?.message || err?.name || ""), /abort|timeout/i);
          return true;
        },
      );
    } finally {
      clearTimeout(guardTimer);
    }
    assert.ok(Date.now() - t0 < 2_000, "discoverRooms must abort promptly on timeout");
  } finally {
    hangServer.closeAllConnections?.();
    await new Promise((r) => hangServer.close(r));
  }
});

test("renew round-3: untrusted folder part is NEVER touched by any fs call (UNC/device paths = 0 outside fs calls, right piece renews with our path)", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-renew-nounc-"));
  const origFns = {
    lstatSync: fs.lstatSync,
    statSync: fs.statSync,
    realpathSync: fs.realpathSync,
    existsSync: fs.existsSync,
    openSync: fs.openSync,
    readFileSync: fs.readFileSync,
  };
  try {
    const seeded = await seedExistingAgent({
      tmp,
      url: "http://127.0.0.1:8080",
      slug: "scout",
      displayName: "Scout",
      personaId: "11111111-2222-3333-4444-555555555555",
      key: "cmk_nounc_key_1111111111111111111111",
    });
    const mcpPath = path.join(seeded.dir, CLAUDE_MCP_CONFIG_FILE);
    const origMcp = JSON.parse(origFns.readFileSync(mcpPath, "utf8"));
    const allowedRoots = [
      path.resolve(seeded.dataHome),
      path.resolve(seeded.agentsRoot),
      origFns.realpathSync(seeded.dataHome),
      origFns.realpathSync(seeded.agentsRoot),
      path.resolve(fileURLToPath(new URL("../..", import.meta.url))),
    ];
    const isAllowedPath = (p) => {
      if (typeof p !== "string") return true;
      if (/^(?:\\\\|\/\/)/.test(p)) return false;
      const resolved = path.resolve(p);
      return allowedRoots.some((r) => resolved === r || resolved.startsWith(r + path.sep));
    };

    const outsideCalls = [];
    for (const [name, fn] of Object.entries(origFns)) {
      fs[name] = function wrappedFs(target, ...rest) {
        if (!isAllowedPath(target)) {
          outsideCalls.push(`${name}(${String(target)})`);
        }
        return fn.call(fs, target, ...rest);
      };
    }

    const hostilePaths = [
      "\\\\server.invalid\\share\\x",
      "//server.invalid/share/x",
      "\\\\?\\C:\\x",
      "\\\\.\\pipe\\x",
    ];
    let probeCalls = 0;

    // 1. Hostile paths as CHATTERMAX_KEY_FILE (state valid): 0 outside fs calls, 0 probes.
    for (const hp of hostilePaths) {
      const doc = structuredClone(origMcp);
      doc.mcpServers.chattermax.env.CHATTERMAX_KEY_FILE = hp;
      fs.writeFileSync(mcpPath, JSON.stringify(doc, null, 2) + "\n");
      outsideCalls.length = 0;
      await assert.rejects(
        () => runAttach(
          parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", seeded.dir, "--yes", "--skip-npm-install"]),
          {
            probe: async () => { probeCalls++; return makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout")(); },
            findClaude: FAKE_BIN,
            output: { write() {} },
            dataHome: seeded.dataHome,
            agentsRoot: seeded.agentsRoot,
            platform: process.platform,
            isTTY: false,
          },
        ),
        /does not match/i,
      );
      assert.deepEqual(outsideCalls, [], `key path ${hp} must trigger 0 outside fs calls`);
      assert.equal(probeCalls, 0, `key path ${hp} must trigger 0 probes`);
    }

    // 2. Hostile paths as CHATTERMAX_STATE_DIR (key valid): 0 outside fs calls, 0 probes.
    for (const hp of hostilePaths) {
      const doc = structuredClone(origMcp);
      doc.mcpServers.chattermax.env.CHATTERMAX_STATE_DIR = hp;
      fs.writeFileSync(mcpPath, JSON.stringify(doc, null, 2) + "\n");
      outsideCalls.length = 0;
      await assert.rejects(
        () => runAttach(
          parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", seeded.dir, "--yes", "--skip-npm-install"]),
          {
            probe: async () => { probeCalls++; return makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout")(); },
            findClaude: FAKE_BIN,
            output: { write() {} },
            dataHome: seeded.dataHome,
            agentsRoot: seeded.agentsRoot,
            platform: process.platform,
            isTTY: false,
          },
        ),
        /does not match/i,
      );
      assert.deepEqual(outsideCalls, [], `state path ${hp} must trigger 0 outside fs calls`);
      assert.equal(probeCalls, 0, `state path ${hp} must trigger 0 probes`);
    }

    // 3. RIGHT last piece behind \\server.invalid\share\: renews cleanly with OUR OWN path and 0 outside fs calls!
    const docRightPiece = structuredClone(origMcp);
    docRightPiece.mcpServers.chattermax.env.CHATTERMAX_KEY_FILE = "\\\\server.invalid\\share\\127-0-0-1-scout-11111111.key";
    docRightPiece.mcpServers.chattermax.env.CHATTERMAX_STATE_DIR = "\\\\server.invalid\\share\\127-0-0-1-scout-11111111/";
    fs.writeFileSync(mcpPath, JSON.stringify(docRightPiece, null, 2) + "\n");
    outsideCalls.length = 0;
    const resRight = await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", seeded.dir, "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
        findClaude: FAKE_BIN,
        output: { write() {} },
        dataHome: seeded.dataHome,
        agentsRoot: seeded.agentsRoot,
        platform: process.platform,
        isTTY: false,
      },
    );
    assert.equal(resRight.renewed, true);
    assert.deepEqual(outsideCalls, [], "UNC folder prefix with right last piece must trigger 0 outside fs calls");
    const rewritten = JSON.parse(origFns.readFileSync(mcpPath, "utf8"));
    assert.ok(!rewritten.mcpServers.chattermax.env.CHATTERMAX_KEY_FILE.includes("server.invalid"), "renew must rewrite our own key path");
    assert.ok(!rewritten.mcpServers.chattermax.env.CHATTERMAX_STATE_DIR.includes("server.invalid"), "renew must rewrite our own state path");
  } finally {
    Object.assign(fs, origFns);
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("renew round-3 single-fault guards: ONLY key wrong, ONLY state wrong, and outside key!=state each stop with 0 probes", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-renew-single-"));
  try {
    const scout = await seedExistingAgent({
      tmp,
      url: "http://127.0.0.1:8080",
      slug: "scout",
      displayName: "Scout",
      personaId: "11111111-2222-3333-4444-555555555555",
      key: "cmk_scout_single_11111111111111111111",
    });
    const rook = await seedExistingAgent({
      tmp,
      url: "http://127.0.0.1:8080",
      slug: "rook",
      displayName: "Rook",
      personaId: "22222222-3333-4444-5555-666666666666",
      key: "cmk_rook_single_22222222222222222222",
    });
    const scoutMcpPath = path.join(scout.dir, CLAUDE_MCP_CONFIG_FILE);
    const scoutOrig = JSON.parse(fs.readFileSync(scoutMcpPath, "utf8"));
    const rookOrig = JSON.parse(fs.readFileSync(path.join(rook.dir, CLAUDE_MCP_CONFIG_FILE), "utf8"));

    // Guard 1: inside agentsRoot, ONLY key is wrong (state stays Scout's exact state!) -> 0 probes.
    {
      const doc = structuredClone(scoutOrig);
      doc.mcpServers.chattermax.env.CHATTERMAX_KEY_FILE = rookOrig.mcpServers.chattermax.env.CHATTERMAX_KEY_FILE;
      fs.writeFileSync(scoutMcpPath, JSON.stringify(doc, null, 2) + "\n");
      let probes = 0;
      await assert.rejects(
        () => runAttach(
          parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", scout.dir, "--yes", "--skip-npm-install"]),
          {
            probe: async () => { probes++; return makeProbeFor("22222222-3333-4444-5555-666666666666", "rook", "Rook")(); },
            findClaude: FAKE_BIN,
            output: { write() {} },
            dataHome: scout.dataHome,
            agentsRoot: scout.agentsRoot,
            platform: process.platform,
            isTTY: false,
          },
        ),
        /key file name.*does not match/i,
      );
      assert.equal(probes, 0, "ONLY key wrong inside agentsRoot must trigger 0 probes");
    }

    // Guard 2: inside agentsRoot, ONLY state is wrong (key stays Scout's exact key!) -> 0 probes.
    {
      const doc = structuredClone(scoutOrig);
      doc.mcpServers.chattermax.env.CHATTERMAX_STATE_DIR = rookOrig.mcpServers.chattermax.env.CHATTERMAX_STATE_DIR;
      fs.writeFileSync(scoutMcpPath, JSON.stringify(doc, null, 2) + "\n");
      let probes = 0;
      await assert.rejects(
        () => runAttach(
          parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", scout.dir, "--yes", "--skip-npm-install"]),
          {
            probe: async () => { probes++; return makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout")(); },
            findClaude: FAKE_BIN,
            output: { write() {} },
            dataHome: scout.dataHome,
            agentsRoot: scout.agentsRoot,
            platform: process.platform,
            isTTY: false,
          },
        ),
        /state folder name.*does not match/i,
      );
      assert.equal(probes, 0, "ONLY state wrong inside agentsRoot must trigger 0 probes");
    }

    // Guard 3: outside agentsRoot (--renew <customDir>), key and state are both valid <hostSlug>-<name>-<8chars> but DIFFER -> 0 probes.
    {
      const outsideDir = path.join(tmp, "my-custom-folder");
      fs.mkdirSync(outsideDir, { recursive: true });
      const doc = structuredClone(scoutOrig);
      doc.mcpServers.chattermax.env.CHATTERMAX_KEY_FILE = scoutOrig.mcpServers.chattermax.env.CHATTERMAX_KEY_FILE;
      doc.mcpServers.chattermax.env.CHATTERMAX_STATE_DIR = rookOrig.mcpServers.chattermax.env.CHATTERMAX_STATE_DIR;
      fs.writeFileSync(path.join(outsideDir, CLAUDE_MCP_CONFIG_FILE), JSON.stringify(doc, null, 2) + "\n");
      let probes = 0;
      await assert.rejects(
        () => runAttach(
          parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", outsideDir, "--yes", "--skip-npm-install"]),
          {
            probe: async () => { probes++; return makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout")(); },
            findClaude: FAKE_BIN,
            output: { write() {} },
            dataHome: scout.dataHome,
            agentsRoot: scout.agentsRoot,
            platform: process.platform,
            isTTY: false,
          },
        ),
        /key file name and state folder name.*do not match/i,
      );
      assert.equal(probes, 0, "outside folder with differing key and state stems must trigger 0 probes");
    }
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("renew round-3 honest setups and inspectExistingAgentDir lstat: symlinked home/data/agents, trailing slash, spaces, 60-char/emoji names, custom --renew, dangling symlink", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-renew-honest-"));
  try {
    // 1. Symlinked home, symlinked dataHome, symlinked agentsRoot, trailing slash on dataHome, spaces in path.
    const realBase = path.join(tmp, "real disk with spaces");
    const realHome = path.join(realBase, "home");
    const realData = path.join(realBase, "data store");
    const realAgents = path.join(realBase, "agents store");
    fs.mkdirSync(realHome, { recursive: true });
    fs.mkdirSync(realData, { recursive: true });
    fs.mkdirSync(realAgents, { recursive: true });

    const linkType = process.platform === "win32" ? "junction" : "dir";
    const linkHome = path.join(tmp, "link-home");
    const linkData = path.join(realHome, "link-data");
    const linkAgents = path.join(realHome, "link-agents");
    fs.symlinkSync(realHome, linkHome, linkType);
    fs.symlinkSync(realData, linkData, linkType);
    fs.symlinkSync(realAgents, linkAgents, linkType);

    const dataViaLink = path.join(linkHome, "link-data") + path.sep;
    const agentsViaLink = path.join(linkHome, "link-agents");

    const seedHonest = async ({ slug, displayName, personaId, key, dirOverride = "" }) => {
      const args = ["claude", "--url", "http://127.0.0.1:8080", "--yes", "--skip-npm-install"];
      if (dirOverride) args.push("--dir", dirOverride);
      return runAttach(parseAttachArgs(args), {
        readKey: async () => key,
        probe: makeProbeFor(personaId, slug, displayName),
        findClaude: FAKE_BIN,
        output: { write() {} },
        dataHome: dataViaLink,
        agentsRoot: agentsViaLink,
        platform: process.platform,
        isTTY: false,
      });
    };

    // 60-letter name
    const longName = "a".repeat(60);
    const longSeed = await seedHonest({
      slug: longName,
      displayName: longName,
      personaId: "11111111-aaaa-bbbb-cccc-000000000001",
      key: "cmk_long_name_key_111111111111111111",
    });
    const rLong = await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", longSeed.agentDir, "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("11111111-aaaa-bbbb-cccc-000000000001", longName, longName),
        findClaude: FAKE_BIN,
        output: { write() {} },
        dataHome: dataViaLink,
        agentsRoot: agentsViaLink,
        platform: process.platform,
        isTTY: false,
      },
    );
    assert.equal(rLong.renewed, true, "60-letter name via symlinked home/data/agents with trailing slash must renew");

    // Emoji-only name
    const emojiSeed = await seedHonest({
      slug: "🚀🔥✨",
      displayName: "🚀🔥✨",
      personaId: "22222222-aaaa-bbbb-cccc-000000000002",
      key: "cmk_emoji_name_key_22222222222222222",
    });
    const rEmoji = await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", emojiSeed.agentDir, "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("22222222-aaaa-bbbb-cccc-000000000002", "🚀🔥✨", "🚀🔥✨"),
        findClaude: FAKE_BIN,
        output: { write() {} },
        dataHome: dataViaLink,
        agentsRoot: agentsViaLink,
        platform: process.platform,
        isTTY: false,
      },
    );
    assert.equal(rEmoji.renewed, true, "emoji-only persona name must renew");

    // Custom folder outside agentsRoot with spaces via --renew
    const customDir = path.join(realBase, "my own folder");
    const customSeed = await seedHonest({
      slug: "helper",
      displayName: "Helper",
      personaId: "33333333-aaaa-bbbb-cccc-000000000003",
      key: "cmk_custom_dir_key_33333333333333333",
      dirOverride: customDir,
    });
    const rCustom = await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", customSeed.agentDir, "--yes", "--skip-npm-install"]),
      {
        probe: makeProbeFor("33333333-aaaa-bbbb-cccc-000000000003", "helper", "Helper"),
        findClaude: FAKE_BIN,
        output: { write() {} },
        dataHome: dataViaLink,
        agentsRoot: agentsViaLink,
        platform: process.platform,
        isTTY: false,
      },
    );
    assert.equal(rCustom.renewed, true, "custom folder with spaces outside agentsRoot must renew");

    // 2. inspectExistingAgentDir uses lstat (detects dangling symlink without following it).
    const dirWatch = path.join(tmp, "watch-lstat");
    fs.mkdirSync(dirWatch, { recursive: true });
    const danglingClaudeMd = path.join(dirWatch, "CLAUDE.md");
    if (tryFileSymlink(path.join(tmp, "does-not-exist-target"), danglingClaudeMd)) {
      const found = inspectExistingAgentDir(dirWatch);
      assert.ok(found.includes("CLAUDE.md"), "inspectExistingAgentDir must detect dangling CLAUDE.md symlink via lstat");
    }

    // 3. C1 \x9b in a filename inside .claude/ is stripped before reaching terminal output.
    if (process.platform !== "win32") {
      const c1Dir = path.join(tmp, "c1-claude");
      const c1Seed = await seedExistingAgent({ tmp: c1Dir });
      fs.mkdirSync(path.join(c1Seed.dir, ".claude"), { recursive: true });
      fs.writeFileSync(path.join(c1Seed.dir, ".claude", "bad\x9b31m.json"), "{}\n");
      let outC1 = "";
      await assert.rejects(
        () => runAttach(
          parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--renew", c1Seed.dir, "--yes", "--skip-npm-install"]),
          {
            probe: makeProbeFor("11111111-2222-3333-4444-555555555555", "scout", "Scout"),
            findClaude: FAKE_BIN,
            output: { write(s) { outC1 += s; } },
            dataHome: c1Seed.dataHome,
            agentsRoot: c1Seed.agentsRoot,
            platform: process.platform,
            isTTY: false,
          },
        ),
        /Claude settings of its own/i,
      );
      assert.ok(!/[\x80-\x9f]/.test(outC1), "C1 \\x9b from .claude/ filename must never reach terminal output");
    }
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});
