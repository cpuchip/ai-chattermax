import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import {
  CLAUDE_ALLOWED_TOOLS,
  CLAUDE_FOLDER_TOOLS_POSIX,
  CLAUDE_MCP_CONFIG_FILE,
  CLAUDE_SETTINGS_FILE,
  assertRealDirAndFiles,
  isPathStrictlyInside,
  normalizePathForCompare,
  parseAttachArgs,
  runAttach,
  sameResolvedPath,
} from "../attach.mjs";
import { AuthRefusedError } from "../lib/gateway.mjs";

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
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--yes", "--skip-npm-install"]),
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
    assert.ok(promptSeen.includes("Scout Live"), "prompt must show server-returned displayName");
    assert.equal(res.renewed, true);
    assert.equal(res.agentDir, fs.realpathSync(seeded.dir));
    assert.equal(fs.readFileSync(claudeMdPath, "utf8"), "Custom Scout instructions\n");
    const rebuilt = JSON.parse(fs.readFileSync(mcpPath, "utf8"));
    assert.equal(rebuilt.mcpServers.chattermax.command, "node", "command must be rebuilt fresh");
    assert.ok(rebuilt.mcpServers.chattermax.args[0].endsWith("channel.mjs"), "args must be rebuilt fresh");
    assert.ok(fs.existsSync(path.join(seeded.dir, CLAUDE_SETTINGS_FILE)));
    assert.ok(out.includes("Renew"), "output should state agent was renewed");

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
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--yes", "--skip-npm-install"]),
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
      /outside.*keys/i,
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
