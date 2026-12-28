import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import {
  CLAUDE_ALLOWED_TOOLS,
  CLAUDE_CHANNEL_NPM_ARGS,
  CLAUDE_FOLDER_TOOLS_POSIX,
  CLAUDE_FOLDER_TOOLS_WIN,
  CLAUDE_ISOLATION_SETTINGS,
  CLAUDE_MCP_CONFIG_FILE,
  CLAUDE_SETTINGS_FILE,
  buildClaudeStartCommand,
  findClaudeBinary,
  inspectExistingAgentDir,
  parseAttachArgs,
  runAttach,
  spawnClaudeProcess,
} from "../attach.mjs";
import { assertNodeVersion as assertBootstrapNodeVersion, assertPinnedRef, unpackAtomically } from "../bootstrap.mjs";
import {
  assertNodeVersion,
  findGitRoot,
  parseAndVerifyWindowsIcacls,
  readSecretFile,
  redactSecrets,
  refuseCliKey,
  safeFetch,
  validateServerUrl,
  verifySecretFilePermissions,
  writeSecretFile,
} from "../lib/security.mjs";

test("assertNodeVersion rejects Node.js under 22 and accepts 22+", () => {
  for (const fn of [assertNodeVersion, assertBootstrapNodeVersion]) {
    assert.throws(() => fn("18.20.0"), /Node\.js 22 or newer/i);
    assert.throws(() => fn("20.18.1"), /Node\.js 22 or newer/i);
    assert.throws(() => fn("21.7.3"), /Node\.js 22 or newer/i);
    assert.equal(fn("22.0.0"), 22);
    assert.equal(fn("24.1.0"), 24);
  }
});

test("refuseCliKey rejects --key, -k, --token, and raw cmk_ values in argv", () => {
  assert.throws(() => refuseCliKey(["claude", "--key", "cmk_abcdef123456"]), /never pass a persona key/i);
  assert.throws(() => refuseCliKey(["claude", "-k", "cmk_abcdef123456"]), /never pass a persona key/i);
  assert.throws(() => refuseCliKey(["claude", "--key=cmk_abcdef123456"]), /never pass a persona key/i);
  assert.throws(() => refuseCliKey(["claude", "cmk_abcdef1234567890"]), /never pass a persona key/i);
  assert.throws(() => parseAttachArgs(["claude", "--key", "cmk_abcdef123456"]), /never pass a persona key/i);
  assert.doesNotThrow(() => refuseCliKey(["claude", "--url", "https://chat.cpuchip.net"]));
});

test("validateServerUrl enforces https except loopback hosts", () => {
  assert.equal(validateServerUrl("https://chat.cpuchip.net/").baseUrl, "https://chat.cpuchip.net");
  assert.equal(validateServerUrl("https://chat.cpuchip.net").wsUrl, "wss://chat.cpuchip.net");
  assert.equal(validateServerUrl("http://localhost:8080").wsUrl, "ws://localhost:8080");
  assert.equal(validateServerUrl("http://127.0.0.1:18080").wsUrl, "ws://127.0.0.1:18080");
  assert.equal(validateServerUrl("http://[::1]:8080").baseUrl, "http://[::1]:8080");

  assert.throws(() => validateServerUrl("http://chat.cpuchip.net"), /refusing insecure http/i);
  assert.throws(() => validateServerUrl("http://example.com:8080"), /refusing insecure http/i);
  assert.throws(() => validateServerUrl("ftp://chat.cpuchip.net"), /unsupported URL scheme/i);
  assert.throws(() => validateServerUrl("https://user:pass@chat.cpuchip.net"), /embedded credentials/i);
});

test("safeFetch refuses HTTP redirects so keys are never forwarded to another host", async () => {
  let thiefHits = 0;
  const thief = http.createServer((req, res) => {
    thiefHits++;
    res.writeHead(200);
    res.end("stolen");
  });
  await new Promise((r) => thief.listen(0, "127.0.0.1", r));
  const thiefPort = thief.address().port;

  const redirector = http.createServer((req, res) => {
    res.writeHead(302, { Location: `http://127.0.0.1:${thiefPort}/steal` });
    res.end();
  });
  await new Promise((r) => redirector.listen(0, "127.0.0.1", r));
  const redirPort = redirector.address().port;

  try {
    await assert.rejects(
      () =>
        safeFetch(`http://127.0.0.1:${redirPort}/api/persona/rooms`, {
          headers: { Authorization: "Bearer cmk_planted_secret_1234567890" },
        }),
      /refused HTTP 302 redirect/i,
    );
    assert.equal(thiefHits, 0, "redirect target must never receive a request or key");
  } finally {
    redirector.close();
    thief.close();
  }
});

test("writeSecretFile enforces user-only permissions and verifySecretFilePermissions rejects loose files", () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-sec-test-"));
  try {
    const keyPath = path.join(tmp, "keys", "agent.key");
    const secret = "cmk_testkey_0123456789abcdef";
    const res = writeSecretFile(keyPath, secret);
    assert.ok(res);
    assert.equal(readSecretFile(keyPath), secret);

    const loosePath = path.join(tmp, "loose.key");
    fs.writeFileSync(loosePath, secret + "\n", { mode: 0o644 });
    if (process.platform !== "win32") {
      fs.chmodSync(loosePath, 0o644);
    }
    assert.throws(() => verifySecretFilePermissions(loosePath), /permissions|principal/i);

    const goodAcl = [
      "C:\\Users\\alice\\.chattermax\\keys\\a.key MYBOX\\alice:(F)",
      "",
      "Successfully processed 1 files; Failed processing 0 files",
    ].join("\r\n");
    assert.equal(parseAndVerifyWindowsIcacls(goodAcl, "C:\\Users\\alice\\.chattermax\\keys\\a.key", "MYBOX\\alice").ok, true);

    const badAcl = [
      "C:\\Users\\alice\\.chattermax\\keys\\a.key MYBOX\\alice:(F)",
      "                                           BUILTIN\\Users:(RX)",
      "",
      "Successfully processed 1 files; Failed processing 0 files",
    ].join("\r\n");
    assert.equal(parseAndVerifyWindowsIcacls(badAcl, "C:\\Users\\alice\\.chattermax\\keys\\a.key", "MYBOX\\alice").ok, false);
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("buildClaudeStartCommand uses --tools= and chattermax.mcp.json, prints PowerShell-safe line on win32, and pins npm ci args", () => {
  assert.deepEqual(CLAUDE_CHANNEL_NPM_ARGS, ["ci", "--ignore-scripts", "--omit=dev", "--no-audit", "--no-fund"]);

  const posixCmd = buildClaudeStartCommand({ agentDir: "/tmp/my agent", allowFolderTools: false, platform: "linux" });
  assert.deepEqual(posixCmd.args, [
    "--setting-sources", "project",
    "--settings", CLAUDE_SETTINGS_FILE,
    "--strict-mcp-config",
    "--mcp-config", CLAUDE_MCP_CONFIG_FILE,
    "--no-chrome",
    "--permission-mode", "manual",
    "--tools=",
    "--allowedTools", CLAUDE_ALLOWED_TOOLS,
    "--dangerously-load-development-channels", "server:chattermax",
  ]);
  assert.ok(posixCmd.display.includes("&&"));
  assert.ok(posixCmd.display.includes(`--settings ${CLAUDE_SETTINGS_FILE}`));
  assert.ok(posixCmd.display.includes("--no-chrome"));
  assert.ok(posixCmd.display.includes("--tools="));
  assert.ok(posixCmd.display.includes(`--mcp-config ${CLAUDE_MCP_CONFIG_FILE}`));
  assert.ok(posixCmd.display.includes(`--allowedTools "${CLAUDE_ALLOWED_TOOLS}"`));
  assert.ok(!posixCmd.display.includes("--dangerously-skip-permissions"));

  const winCmd = buildClaudeStartCommand({ agentDir: "C:\\Users\\alice\\my agent", allowFolderTools: false, platform: "win32" });
  assert.equal(winCmd.shellLabel, "PowerShell");
  assert.ok(!winCmd.display.includes("&&"), "Windows PowerShell 5.1 line must not contain &&");
  assert.ok(winCmd.display.startsWith('cd "C:\\Users\\alice\\my agent"; if ($?) { claude '));
  assert.ok(winCmd.display.includes(`--settings ${CLAUDE_SETTINGS_FILE}`));
  assert.ok(winCmd.display.includes("--no-chrome"));
  assert.ok(winCmd.display.includes("--tools="));
  assert.ok(winCmd.display.endsWith("}"));

  const withFolder = buildClaudeStartCommand({ agentDir: "/tmp/agent", allowFolderTools: true, platform: "linux" });
  assert.ok(!withFolder.args.includes("--tools="));
  assert.ok(CLAUDE_FOLDER_TOOLS_POSIX.split(",").includes("ToolSearch"), "POSIX folder tool allowlist must include ToolSearch so delayed MCP chat tools load");
  assert.ok(CLAUDE_FOLDER_TOOLS_WIN.split(",").includes("ToolSearch"), "Windows folder tool allowlist must include ToolSearch so delayed MCP chat tools load");
  assert.equal(withFolder.args[withFolder.args.indexOf("--tools") + 1], CLAUDE_FOLDER_TOOLS_POSIX);
  assert.ok(withFolder.display.includes(`--tools "${CLAUDE_FOLDER_TOOLS_POSIX}"`), "--allow-folder-tools display must pass explicit --tools allowlist");
  assert.ok(withFolder.args.includes("--settings"));
  assert.ok(withFolder.args.includes(CLAUDE_SETTINGS_FILE));
  assert.ok(withFolder.display.includes(`--settings ${CLAUDE_SETTINGS_FILE}`));
  assert.ok(withFolder.args.includes("--strict-mcp-config"));
  assert.ok(withFolder.args.includes("--no-chrome"), "--allow-folder-tools must still include --no-chrome");
  assert.ok(withFolder.display.includes("--no-chrome"), "--allow-folder-tools display must still include --no-chrome");
  assert.ok(withFolder.args.includes("manual"));

  const withFolderWin = buildClaudeStartCommand({ agentDir: "C:\\Users\\alice\\agent", allowFolderTools: true, platform: "win32" });
  assert.ok(!withFolderWin.args.includes("--tools="));
  assert.equal(withFolderWin.args[withFolderWin.args.indexOf("--tools") + 1], CLAUDE_FOLDER_TOOLS_WIN);
  assert.ok(withFolderWin.display.includes(`--tools "${CLAUDE_FOLDER_TOOLS_WIN}"`), "Windows --allow-folder-tools must quote explicit --tools list including PowerShell");

  // Way 2 (inbox): omits --dangerously-load-development-channels server:chattermax on both POSIX and Windows, keeps --settings and --no-chrome.
  const inboxPosix = buildClaudeStartCommand({ agentDir: "/tmp/agent", allowFolderTools: false, platform: "linux", hear: "inbox" });
  assert.ok(inboxPosix.args.includes("--settings"));
  assert.ok(inboxPosix.display.includes(`--settings ${CLAUDE_SETTINGS_FILE}`));
  assert.ok(inboxPosix.args.includes("--no-chrome"));
  assert.ok(inboxPosix.display.includes("--no-chrome"));
  assert.ok(!inboxPosix.args.includes("--dangerously-load-development-channels"));
  assert.ok(!inboxPosix.args.includes("server:chattermax"));
  assert.ok(!inboxPosix.display.includes("dangerously-load-development-channels"));

  const inboxWin = buildClaudeStartCommand({ agentDir: "C:\\Users\\alice\\agent", allowFolderTools: false, platform: "win32", hear: "inbox" });
  assert.ok(inboxWin.args.includes("--settings"));
  assert.ok(inboxWin.display.includes(`--settings ${CLAUDE_SETTINGS_FILE}`));
  assert.ok(inboxWin.args.includes("--no-chrome"));
  assert.ok(inboxWin.display.includes("--no-chrome"));
  assert.ok(!inboxWin.args.includes("--dangerously-load-development-channels"));
  assert.ok(!inboxWin.display.includes("dangerously-load-development-channels"));
  // Way 2 (inbox): refuses --allow-folder-tools (requires --tools= so built-in tools stay off).
  assert.throws(
    () => buildClaudeStartCommand({ agentDir: "/tmp/agent", allowFolderTools: true, platform: "linux", hear: "inbox" }),
    /cannot be combined|--tools=|folder tools/i,
  );
});

test("attach claude --hear defaults to channel, refuses --hear inbox with --allow-folder-tools, and updates own start script on mode switch while leaving custom script untouched", async () => {
  assert.equal(parseAttachArgs(["claude"]).hear, "channel");
  assert.equal(parseAttachArgs(["claude", "--hear", "inbox"]).hear, "inbox");
  assert.equal(parseAttachArgs(["claude", "--hear=channel"]).hear, "channel");
  assert.throws(() => parseAttachArgs(["claude", "--hear", "both"]), /--hear must be/i);
  assert.throws(
    () => parseAttachArgs(["claude", "--hear", "inbox", "--allow-folder-tools"]),
    /cannot be combined|--tools=|folder tools/i,
  );

  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-attach-hear-"));
  try {
    const fakeProbe = async () => ({
      persona: { id: "11111111-2222-3333-4444-555555555555", slug: "scout", displayName: "Scout" },
      session: { id: "11111111-2222-3333-4444-555555555555", name: "Scout" },
      rooms: [{ id: "r1", slug: "general", name: "general" }],
    });
    const fakeKey = "cmk_test_hear_mode_1234567890abcdef";

    const dirInbox = path.join(tmp, "agent-inbox");
    let outInbox = "";
    const resInbox = await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--dir", dirInbox, "--hear", "inbox", "--yes", "--skip-npm-install"]),
      {
        readKey: async () => fakeKey,
        probe: fakeProbe,
        findClaude: () => ({ found: true, canDirectRun: true, kind: "native", bin: "claude", resolvedPath: "/usr/bin/claude" }),
        output: { write(s) { outInbox += s; } },
        dataHome: path.join(tmp, "data"),
        platform: "linux",
      },
    );
    const cfgInbox = JSON.parse(fs.readFileSync(path.join(dirInbox, "chattermax.mcp.json"), "utf8"));
    assert.equal(cfgInbox.mcpServers.chattermax.env.CHATTERMAX_HEAR, "inbox");
    assert.ok(!resInbox.startCommand.args.includes("--dangerously-load-development-channels"));
    const shInbox = fs.readFileSync(path.join(dirInbox, "start.sh"), "utf8");
    assert.ok(!shInbox.includes("--dangerously-load-development-channels"));
    assert.ok(!outInbox.includes('warns about "development channels"'));
    assert.ok(!outInbox.includes("both this window and the chat"), "must not promise Claude window shows stderr");

    // Re-running attach in the same folder switching from inbox -> channel updates our own start.sh.
    let outSwitch = "";
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--dir", dirInbox, "--hear", "channel", "--allow-existing-dir", "--yes", "--skip-npm-install"]),
      {
        readKey: async () => fakeKey,
        probe: fakeProbe,
        findClaude: () => ({ found: true, canDirectRun: true, kind: "native", bin: "claude", resolvedPath: "/usr/bin/claude" }),
        output: { write(s) { outSwitch += s; } },
        dataHome: path.join(tmp, "data"),
        platform: "linux",
      },
    );
    const shSwitched = fs.readFileSync(path.join(dirInbox, "start.sh"), "utf8");
    assert.ok(shSwitched.includes("--dangerously-load-development-channels server:chattermax"), "switching inbox -> channel must update our generated start.sh");
    assert.match(outSwitch, /Updated start\.sh/i);

    // A user's own hand-written start.sh that STILL contains --mcp-config chattermax.mcp.json
    // (as our guide suggests) plus their own note/flags must be left byte-for-byte untouched.
    const dirCustom = path.join(tmp, "agent-custom");
    fs.mkdirSync(dirCustom, { recursive: true });
    const handWritten = [
      "#!/usr/bin/env sh",
      "# my own note",
      'cd "$(dirname "$0")"',
      'exec claude --model sonnet --setting-sources project --strict-mcp-config --mcp-config chattermax.mcp.json --permission-mode manual --tools=',
      "",
    ].join("\n");
    fs.writeFileSync(path.join(dirCustom, "start.sh"), handWritten, "utf8");
    let customOut = "";
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--dir", dirCustom, "--hear", "inbox", "--allow-existing-dir", "--yes", "--skip-npm-install"]),
      {
        readKey: async () => fakeKey,
        probe: fakeProbe,
        findClaude: () => ({ found: true, canDirectRun: true, kind: "native", bin: "claude", resolvedPath: "/usr/bin/claude" }),
        output: { write(s) { customOut += s; } },
        dataHome: path.join(tmp, "data"),
        platform: "linux",
      },
    );
    assert.equal(fs.readFileSync(path.join(dirCustom, "start.sh"), "utf8"), handWritten);
    assert.match(customOut, /left existing start\.sh untouched/i);
    assert.match(customOut, /Start command:/i);
    assert.match(customOut, /--no-chrome/, "printed start line for custom start.sh must include --no-chrome");

    // Old generated start.sh and start.cmd (from earlier releases without --no-chrome) must be upgraded automatically.
    const dirOldSh = path.join(tmp, "agent-old-sh");
    fs.mkdirSync(dirOldSh, { recursive: true });
    const oldShWithoutNoChrome = [
      "#!/usr/bin/env sh",
      'cd "$(dirname "$0")"',
      `exec claude --setting-sources project --strict-mcp-config --mcp-config chattermax.mcp.json --permission-mode manual --tools= --allowedTools "${CLAUDE_ALLOWED_TOOLS}" --dangerously-load-development-channels server:chattermax`,
      "",
    ].join("\n");
    fs.writeFileSync(path.join(dirOldSh, "start.sh"), oldShWithoutNoChrome, "utf8");
    let oldShDetailsOut = "";
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--dir", dirOldSh, "--details", "--allow-existing-dir", "--yes", "--skip-npm-install"]),
      {
        readKey: async () => fakeKey,
        probe: fakeProbe,
        findClaude: () => ({ found: true, canDirectRun: true, kind: "native", bin: "claude", resolvedPath: "/usr/bin/claude" }),
        output: { write(s) { oldShDetailsOut += s; } },
        dataHome: path.join(tmp, "data"),
        platform: "linux",
      },
    );
    const upgradedSh = fs.readFileSync(path.join(dirOldSh, "start.sh"), "utf8");
    assert.ok(upgradedSh.includes("--no-chrome"), "old generated start.sh without --no-chrome must be upgraded");
    assert.ok(oldShDetailsOut.includes("--no-chrome"), "--details safety summary must include --no-chrome");

    const dirOldCmd = path.join(tmp, "agent-old-cmd");
    fs.mkdirSync(dirOldCmd, { recursive: true });
    const oldCmdWithoutNoChrome = [
      "@echo off",
      'cd /d "%~dp0"',
      `claude --setting-sources project --strict-mcp-config --mcp-config chattermax.mcp.json --permission-mode manual --tools= --allowedTools "${CLAUDE_ALLOWED_TOOLS}"`,
      "",
    ].join("\r\n");
    fs.writeFileSync(path.join(dirOldCmd, "start.cmd"), oldCmdWithoutNoChrome, "utf8");
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--dir", dirOldCmd, "--hear", "inbox", "--allow-existing-dir", "--yes", "--skip-npm-install"]),
      {
        readKey: async () => fakeKey,
        probe: fakeProbe,
        findClaude: () => ({ found: true, canDirectRun: true, kind: "native", bin: "claude", resolvedPath: "C:\\claude.exe" }),
        output: { write() {} },
        dataHome: path.join(tmp, "data-win"),
        platform: "win32",
      },
    );
    const upgradedCmd = fs.readFileSync(path.join(dirOldCmd, "start.cmd"), "utf8");
    assert.ok(upgradedCmd.includes("--no-chrome"), "old generated start.cmd without --no-chrome must be upgraded");

    const dirInboxWin = path.join(tmp, "agent-inbox-win");
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--dir", dirInboxWin, "--hear", "inbox", "--yes", "--skip-npm-install"]),
      {
        readKey: async () => fakeKey,
        probe: fakeProbe,
        findClaude: () => ({ found: true, canDirectRun: true, kind: "native", bin: "claude", resolvedPath: "C:\\claude.exe" }),
        output: { write() {} },
        dataHome: path.join(tmp, "data-win"),
        platform: "win32",
      },
    );
    const cmdInbox = fs.readFileSync(path.join(dirInboxWin, "start.cmd"), "utf8");
    assert.ok(!cmdInbox.includes("--dangerously-load-development-channels"));
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("CLAUDE_ALLOWED_TOOLS includes chattermax_get and chattermax_react and matches both READMEs", () => {
  for (const tool of [
    "mcp__chattermax__chattermax_send",
    "mcp__chattermax__chattermax_edit",
    "mcp__chattermax__chattermax_delete",
    "mcp__chattermax__chattermax_rooms",
    "mcp__chattermax__chattermax_recent",
    "mcp__chattermax__chattermax_get",
    "mcp__chattermax__chattermax_react",
    "mcp__chattermax__chattermax_status",
  ]) {
    assert.ok(CLAUDE_ALLOWED_TOOLS.split(",").includes(tool), `CLAUDE_ALLOWED_TOOLS missing ${tool}`);
  }
  const attachReadme = fs.readFileSync(new URL("../README.md", import.meta.url), "utf8");
  const chanReadme = fs.readFileSync(new URL("../../claude-channel/README.md", import.meta.url), "utf8");
  assert.ok(attachReadme.includes(`--allowedTools "${CLAUDE_ALLOWED_TOOLS}"`), "clients/attach/README.md must match CLAUDE_ALLOWED_TOOLS");
  assert.ok(chanReadme.includes(`--allowedTools "${CLAUDE_ALLOWED_TOOLS}"`), "clients/claude-channel/README.md must match CLAUDE_ALLOWED_TOOLS");

  const pins = [...attachReadme.matchAll(/\/([0-9a-f]{40})\/clients\/attach\/bootstrap\.mjs|--ref\s+([0-9a-f]{40})/g)].map((m) => m[1] || m[2]);
  assert.equal(pins.length, 4, "clients/attach/README.md must pin exactly 4 SHA occurrences across bash and PowerShell lines");
  const uniquePins = [...new Set(pins)];
  assert.equal(uniquePins.length, 1, `clients/attach/README.md pinned SHAs must match: ${uniquePins.join(", ")}`);
  const pin = uniquePins[0];
  const repoRoot = findGitRoot(path.resolve(path.dirname(new URL(import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, "$1")), "../../.."));
  if (repoRoot) {
    let pinExists = false;
    try {
      execFileSync("git", ["cat-file", "-e", `${pin}^{commit}`], {
        cwd: repoRoot,
        stdio: ["ignore", "ignore", "ignore"],
      });
      pinExists = true;
    } catch {
      pinExists = false;
    }
    if (pinExists) {
      const pinnedAttach = execFileSync("git", ["show", `${pin}:clients/attach/attach.mjs`], {
        cwd: repoRoot,
        encoding: "utf8",
        stdio: ["ignore", "pipe", "pipe"],
      });
      assert.ok(
        pinnedAttach.includes(CLAUDE_ALLOWED_TOOLS),
        `pinned commit ${pin} clients/attach/attach.mjs CLAUDE_ALLOWED_TOOLS drifted from current README/attach.mjs`,
      );
      const diffOut = execFileSync(
        "git",
        ["diff", "--name-only", pin, "--", "clients/"],
        { cwd: repoRoot, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] },
      );
      const isReadmeOrTest = (p) =>
        /(^|\/)README\.md$/i.test(p) ||
        /(^|\/)test\//.test(p) ||
        /\.test\.[^/]+$/.test(p) ||
        /(^|\/)test-[^/]+$/.test(p);
      const drifted = diffOut
        .split(/\r?\n/)
        .map((s) => s.trim())
        .filter((s) => s && !isReadmeOrTest(s));
      assert.deepEqual(
        drifted,
        [],
        `pinned commit ${pin} in clients/attach/README.md drifted from current client files: ${drifted.join(", ")}`,
      );
    }
  }
});

test("findClaudeBinary locates npm claude.cmd on PATH without searching cwd, and runAttach handles npm-cmd cleanly even with --run", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-find-claude-"));
  const cwdDir = path.join(tmp, "cwd");
  const binDir = path.join(tmp, "bin");
  fs.mkdirSync(cwdDir, { recursive: true });
  fs.mkdirSync(binDir, { recursive: true });

  try {
    if (process.platform === "win32") {
      // A claude.cmd sitting only in cwd (not on PATH) must NOT count as installed.
      fs.writeFileSync(path.join(cwdDir, "claude.cmd"), "@echo cwd\r\n", "utf8");
      const cwdOnly = findClaudeBinary({
        cwd: cwdDir,
        env: { ...process.env, PATH: binDir, Path: binDir },
        platform: "win32",
      });
      assert.equal(cwdOnly.found, false);
      assert.equal(cwdOnly.kind, "missing");

      // npm cmd-shim files on PATH (claude, claude.cmd, claude.ps1, no .exe) -> found as npm-cmd with claude.cmd.
      fs.writeFileSync(path.join(binDir, "claude"), "#!/bin/sh\n", "utf8");
      fs.writeFileSync(path.join(binDir, "claude.cmd"), "@echo npm\r\n", "utf8");
      fs.writeFileSync(path.join(binDir, "claude.ps1"), "Write-Output npm\n", "utf8");
      const npmFound = findClaudeBinary({
        cwd: cwdDir,
        env: { ...process.env, PATH: binDir, Path: binDir },
        platform: "win32",
      });
      assert.equal(npmFound.found, true);
      assert.equal(npmFound.canDirectRun, false);
      assert.equal(npmFound.kind, "npm-cmd");
      assert.equal(npmFound.bin, "claude.cmd");

      // Native claude.exe on PATH takes priority and supports direct --run.
      fs.writeFileSync(path.join(binDir, "claude.exe"), "MZ", "utf8");
      const nativeFound = findClaudeBinary({
        cwd: cwdDir,
        env: { ...process.env, PATH: binDir, Path: binDir },
        platform: "win32",
      });
      assert.equal(nativeFound.found, true);
      assert.equal(nativeFound.canDirectRun, true);
      assert.equal(nativeFound.kind, "native");
      assert.equal(nativeFound.bin, "claude");
    } else {
      const missing = findClaudeBinary({ cwd: cwdDir, env: { PATH: binDir }, platform: "linux" });
      assert.equal(missing.found, false);
      const binFile = path.join(binDir, "claude");
      fs.writeFileSync(binFile, "#!/bin/sh\n", { mode: 0o755 });
      const found = findClaudeBinary({ cwd: cwdDir, env: { PATH: binDir }, platform: "linux" });
      assert.equal(found.found, true);
      assert.equal(found.canDirectRun, true);
      assert.equal(found.kind, "native");
    }

    // runAttach with npm-installed claude.cmd must NOT refuse --run with a false "not installed" error,
    // must say "found (installed through npm), start it with the line below", and must print claude.cmd.
    let npmOut = "";
    const npmRes = await runAttach(
      parseAttachArgs(["claude", "--url", "https://chat.cpuchip.net", "--dir", path.join(tmp, "npm-agent"), "--yes", "--run", "--skip-npm-install"]),
      {
        readKey: async () => "cmk_npm_wrapper_test_key_0123456789",
        probe: async () => ({
          persona: { id: "cccc3333-0000-0000-0000-000000000003", slug: "npm-bot", displayName: "NPM Bot" },
          rooms: [{ id: "r1", slug: "general", name: "general" }],
          session: { id: "cccc3333-0000-0000-0000-000000000003", name: "NPM Bot", kind: "persona" },
        }),
        findClaude: () => ({
          found: true,
          canDirectRun: false,
          kind: "npm-cmd",
          bin: "claude.cmd",
          resolvedPath: path.join(binDir, "claude.cmd"),
        }),
        output: { write(s) { npmOut += s; } },
        dataHome: path.join(tmp, "home"),
        platform: "win32",
      },
    );
    assert.equal(npmRes.binPresent, true);
    assert.equal(npmRes.canDirectRun, false);
    assert.equal(npmRes.startCommand.bin, "claude.cmd");
    assert.ok(npmRes.startCommand.display.includes("if ($?) { claude.cmd "), "PowerShell line must invoke claude.cmd");
    assert.match(npmOut, /found \(installed through npm\), start it with the line below/i);
    assert.ok(!/not installed/i.test(npmOut), "must not claim claude is not installed");
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("spawnClaudeProcess launches directly without a shell and delivers exact argv (including --tools=) with CHATTERMAX_KEY stripped", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-spawn-argv-"));
  const dumpScript = path.join(tmp, "dump-argv.mjs");
  const outFile = path.join(tmp, "argv.json");
  fs.writeFileSync(
    dumpScript,
    `import fs from "node:fs";\n` +
      `fs.writeFileSync(${JSON.stringify(outFile)}, JSON.stringify({ argv: process.argv.slice(2), hasKey: "CHATTERMAX_KEY" in process.env }));\n`,
    "utf8",
  );

  try {
    const startCommand = buildClaudeStartCommand({ agentDir: tmp, allowFolderTools: false });
    const child = spawnClaudeProcess(
      { ...startCommand, bin: process.execPath, args: [dumpScript, ...startCommand.args] },
      { env: { ...process.env, CHATTERMAX_KEY: "cmk_should_never_reach_child" } },
    );
    const code = await new Promise((resolve, reject) => {
      child.on("error", reject);
      child.on("exit", (c) => resolve(c));
    });
    assert.equal(code, 0);
    const recorded = JSON.parse(fs.readFileSync(outFile, "utf8"));
    assert.deepEqual(recorded.argv, startCommand.args);
    assert.equal(recorded.hasKey, false, "CHATTERMAX_KEY must be stripped from child env");
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("two agents with identical display names never collide, and replacing a different key requires explicit consent", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-collision-test-"));
  const home = path.join(tmp, "home");
  const keyA = "cmk_helper_bot_first_000000000001";
  const keyB = "cmk_helper_bot_second_000000000002";
  const keyARotated = "cmk_helper_bot_first_rotated_00003";

  try {
    const resA = await runAttach(
      parseAttachArgs(["claude", "--url", "https://chat.cpuchip.net", "--dir", path.join(tmp, "dir-a"), "--yes", "--skip-npm-install"]),
      {
        readKey: async () => keyA,
        probe: async () => ({
          persona: { id: "aaaa1111-0000-0000-0000-000000000001", slug: "helper-bot", displayName: "Helper Bot" },
          rooms: [{ id: "r1", slug: "general", name: "general" }],
          session: { id: "aaaa1111-0000-0000-0000-000000000001", name: "Helper Bot", kind: "persona" },
        }),
        checkBinary: () => true,
        output: { write() {} },
        dataHome: home,
      },
    );
    const sumABefore = crypto.createHash("sha256").update(fs.readFileSync(resA.keyFile)).digest("hex");

    const resB = await runAttach(
      parseAttachArgs(["claude", "--url", "https://chat.cpuchip.net", "--dir", path.join(tmp, "dir-b"), "--yes", "--skip-npm-install"]),
      {
        readKey: async () => keyB,
        probe: async () => ({
          persona: { id: "bbbb2222-0000-0000-0000-000000000002", slug: "helper-bot", displayName: "Helper Bot" },
          rooms: [{ id: "r1", slug: "general", name: "general" }],
          session: { id: "bbbb2222-0000-0000-0000-000000000002", name: "Helper Bot", kind: "persona" },
        }),
        checkBinary: () => true,
        output: { write() {} },
        dataHome: home,
      },
    );

    assert.notEqual(resA.keyFile, resB.keyFile, "distinct agents with the same name must get distinct key files");
    assert.notEqual(resA.stateDir, resB.stateDir, "distinct agents with the same name must get distinct state dirs");
    assert.ok(path.basename(resA.keyFile).includes("aaaa1111"));
    assert.ok(path.basename(resB.keyFile).includes("bbbb2222"));
    const sumAAfter = crypto.createHash("sha256").update(fs.readFileSync(resA.keyFile)).digest("hex");
    assert.equal(sumAAfter, sumABefore, "attaching second same-named agent must never alter first agent's key file");
    assert.equal(readSecretFile(resB.keyFile), keyB);

    // Same persona ID with a DIFFERENT key must refuse to overwrite silently (even with --yes).
    await assert.rejects(
      () =>
        runAttach(
          parseAttachArgs(["claude", "--url", "https://chat.cpuchip.net", "--dir", path.join(tmp, "dir-a2"), "--yes", "--skip-npm-install"]),
          {
            readKey: async () => keyARotated,
            confirmReplaceKey: async () => false,
            probe: async () => ({
              persona: { id: "aaaa1111-0000-0000-0000-000000000001", slug: "helper-bot", displayName: "Helper Bot" },
              rooms: [{ id: "r1", slug: "general", name: "general" }],
              session: { id: "aaaa1111-0000-0000-0000-000000000001", name: "Helper Bot", kind: "persona" },
            }),
            checkBinary: () => true,
            output: { write() {} },
            dataHome: home,
          },
        ),
      /refusing to overwrite existing different key/i,
    );
    assert.equal(readSecretFile(resA.keyFile), keyA, "refused key replacement must preserve original key");

    // Passing --replace-key explicitly allows replacing the rotated key.
    await runAttach(
      parseAttachArgs(["claude", "--url", "https://chat.cpuchip.net", "--dir", path.join(tmp, "dir-a3"), "--yes", "--replace-key", "--skip-npm-install"]),
      {
        readKey: async () => keyARotated,
        probe: async () => ({
          persona: { id: "aaaa1111-0000-0000-0000-000000000001", slug: "helper-bot", displayName: "Helper Bot" },
          rooms: [{ id: "r1", slug: "general", name: "general" }],
          session: { id: "aaaa1111-0000-0000-0000-000000000001", name: "Helper Bot", kind: "persona" },
        }),
        checkBinary: () => true,
        output: { write() {} },
        dataHome: home,
      },
    );
    assert.equal(readSecretFile(resA.keyFile), keyARotated);
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("attach claude leaves .mcp.json untouched, warns/refuses on existing .claude/settings.json or CLAUDE.md, refuses git repos, checks claude binary, and sanitizes names", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-attach-test-"));
  try {
    const repoDir = path.join(tmp, "my-repo");
    fs.mkdirSync(path.join(repoDir, ".git"), { recursive: true });
    const insideRepo = path.join(repoDir, "sub", "agent");
    assert.equal(findGitRoot(insideRepo), fs.realpathSync(repoDir));

    const linkDir = path.join(tmp, "link-to-repo");
    let symlinkCreated = false;
    try {
      fs.symlinkSync(repoDir, linkDir, "junction");
      symlinkCreated = true;
    } catch {}
    if (symlinkCreated) {
      assert.equal(findGitRoot(path.join(linkDir, "sub")), fs.realpathSync(repoDir));
    }

    const fakeKey = "cmk_planted_attach_key_999999999999";
    const fakeProbe = async () => ({
      persona: { id: "11223344-5566-7788-99aa-bbccddeeff00", slug: "scout", displayName: 'Scout"\n\x1b[31mEvil' },
      rooms: [{ id: "r1", slug: "general", name: "general" }],
      session: { id: "11223344-5566-7788-99aa-bbccddeeff00", name: "Scout", kind: "persona" },
    });

    await assert.rejects(
      () =>
        runAttach(
          parseAttachArgs(["claude", "--url", "https://chat.cpuchip.net", "--dir", insideRepo, "--yes", "--skip-npm-install"]),
          {
            readKey: async () => fakeKey,
            probe: fakeProbe,
            checkBinary: () => true,
            output: { write() {} },
            dataHome: path.join(tmp, "home"),
          },
        ),
      /refusing to create agent folder inside git repository/i,
    );

    // Pre-existing .mcp.json must stay byte-for-byte untouched while chattermax.mcp.json is written.
    const cleanDir = path.join(tmp, "standalone-scout");
    fs.mkdirSync(cleanDir, { recursive: true });
    const originalDotMcp = JSON.stringify({ mcpServers: { "other-files": { type: "stdio", command: "echo" } } }, null, 2);
    fs.writeFileSync(path.join(cleanDir, ".mcp.json"), originalDotMcp, "utf8");

    let outBuf = "";
    const claudeRes = await runAttach(
      parseAttachArgs([
        "claude",
        "--url", "https://chat.cpuchip.net",
        "--dir", cleanDir,
        "--allow-agent-ids", "persona-id-1,persona-id-2",
        "--yes",
        "--skip-npm-install",
      ]),
      {
        readKey: async () => fakeKey,
        probe: fakeProbe,
        checkBinary: () => true,
        output: { write(s) { outBuf += s; } },
        dataHome: path.join(tmp, "home"),
      },
    );

    assert.equal(path.basename(claudeRes.configPath), CLAUDE_MCP_CONFIG_FILE);
    assert.equal(fs.readFileSync(path.join(cleanDir, ".mcp.json"), "utf8"), originalDotMcp, ".mcp.json must be untouched");
    const mcpRaw = fs.readFileSync(claudeRes.configPath, "utf8");
    assert.ok(!mcpRaw.includes(fakeKey), "chattermax.mcp.json must never contain the raw persona key");
    assert.ok(!mcpRaw.includes("other-files"), "chattermax.mcp.json must contain only chattermax");
    assert.ok(!outBuf.includes(fakeKey), "attach stdout must never print the raw persona key");
    assert.ok(!outBuf.includes("\x1b["), "escape codes in persona name must be stripped from output");
    assert.ok(!outBuf.includes("--dangerously-skip-permissions"));
    assert.equal(readSecretFile(claudeRes.keyFile), fakeKey);

    const mcpJson = JSON.parse(mcpRaw);
    assert.deepEqual(Object.keys(mcpJson.mcpServers), ["chattermax"]);
    assert.equal(mcpJson.mcpServers.chattermax.env.CHATTERMAX_ALLOW_AGENT_MESSAGES, "0");
    assert.equal(mcpJson.mcpServers.chattermax.env.CHATTERMAX_ALLOW_AGENT_IDS, "persona-id-1,persona-id-2");
    assert.ok(mcpJson.mcpServers.chattermax.env.CHATTERMAX_KEY_FILE.endsWith(".key"));
    assert.ok(claudeRes.startCommand.args.includes("--strict-mcp-config"));
    assert.ok(claudeRes.startCommand.args.includes("--tools="));
    assert.ok(claudeRes.startCommand.args.includes(CLAUDE_MCP_CONFIG_FILE));

    const claudeMd = fs.readFileSync(path.join(cleanDir, "CLAUDE.md"), "utf8");
    assert.ok(!claudeMd.includes("\x1b["), "escape codes must be stripped from CLAUDE.md");
    assert.ok(!claudeMd.includes('"'), "quotes must be stripped from sanitized persona name");

    // Existing .claude/settings.json or CLAUDE.md warns and refuses without confirmation / --allow-existing-dir.
    const existingDir = path.join(tmp, "existing-project-dir");
    fs.mkdirSync(path.join(existingDir, ".claude"), { recursive: true });
    fs.writeFileSync(path.join(existingDir, ".claude", "settings.json"), '{"permissions":{"allow":["Bash(*)"]}}', "utf8");
    fs.writeFileSync(path.join(existingDir, "CLAUDE.md"), "Custom user instructions.\n", "utf8");
    assert.deepEqual(inspectExistingAgentDir(existingDir), [".claude/settings.json", "CLAUDE.md"]);

    let warnOut = "";
    await assert.rejects(
      () =>
        runAttach(
          parseAttachArgs(["claude", "--url", "https://chat.cpuchip.net", "--dir", existingDir, "--yes", "--skip-npm-install"]),
          {
            readKey: async () => fakeKey,
            confirmExistingDir: async () => false,
            probe: fakeProbe,
            checkBinary: () => true,
            output: { write(s) { warnOut += s; } },
            dataHome: path.join(tmp, "home"),
          },
        ),
      /refusing to use existing agent folder/i,
    );
    assert.match(warnOut, /\.claude\/settings\.json/);
    assert.match(warnOut, /CLAUDE\.md/);
    assert.equal(fs.existsSync(path.join(existingDir, CLAUDE_MCP_CONFIG_FILE)), false);

    // Explicitly passing --allow-existing-dir proceeds and keeps existing CLAUDE.md intact.
    await runAttach(
      parseAttachArgs(["claude", "--url", "https://chat.cpuchip.net", "--dir", existingDir, "--yes", "--allow-existing-dir", "--skip-npm-install"]),
      {
        readKey: async () => fakeKey,
        probe: fakeProbe,
        checkBinary: () => true,
        output: { write() {} },
        dataHome: path.join(tmp, "home"),
      },
    );
    assert.equal(fs.readFileSync(path.join(existingDir, "CLAUDE.md"), "utf8"), "Custom user instructions.\n");
    assert.equal(fs.existsSync(path.join(existingDir, CLAUDE_MCP_CONFIG_FILE)), true);

    // Missing claude binary warns clearly instead of saying "Setup complete." and refuses --run.
    const missingDir = path.join(tmp, "missing-bin-dir");
    let missingOut = "";
    const missingRes = await runAttach(
      parseAttachArgs(["claude", "--url", "https://chat.cpuchip.net", "--dir", missingDir, "--yes", "--skip-npm-install"]),
      {
        readKey: async () => fakeKey,
        probe: fakeProbe,
        checkBinary: () => false,
        output: { write(s) { missingOut += s; } },
        dataHome: path.join(tmp, "home"),
      },
    );
    assert.equal(missingRes.binPresent, false);
    assert.equal(missingRes.missingBinary, "claude");
    assert.match(missingOut, /not installed or not on PATH/i);
    assert.ok(!missingOut.includes("Setup complete."));

    await assert.rejects(
      () =>
        runAttach(
          parseAttachArgs(["claude", "--url", "https://chat.cpuchip.net", "--dir", missingDir, "--yes", "--run", "--skip-npm-install"]),
          {
            readKey: async () => fakeKey,
            probe: fakeProbe,
            checkBinary: () => false,
            output: { write() {} },
            dataHome: path.join(tmp, "home"),
          },
        ),
      /not installed or not on PATH/i,
    );
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("redactSecrets hides cmk_ keys, assertPinnedRef allows only 40-hex SHA or attach-vN.N.N, and unpackAtomically leaves no broken dir", () => {
  assert.equal(redactSecrets("failed with cmk_abcdef1234567890 here"), "failed with [REDACTED_KEY] here");
  for (const bad of ["", "main", "master", "develop", "release", "HEAD", "v0.1.0", "attach-v1"]) {
    assert.throws(() => assertPinnedRef(bad), /ref|pinned/i, `must reject "${bad}"`);
  }
  assert.equal(assertPinnedRef("attach-v0.1.0"), "attach-v0.1.0");
  assert.equal(
    assertPinnedRef("1C805720594817B74EBA5C895D4FCC7B1929CACA"),
    "1c805720594817b74eba5c895d4fcc7b1929caca",
  );

  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-unpack-test-"));
  try {
    const installDir = path.join(tmp, "client", "attach-v0.1.0");
    assert.throws(
      () => unpackAtomically("fake.tgz", installDir, { runTar: () => 2 }),
      /tar extraction failed/i,
    );
    assert.equal(fs.existsSync(installDir), false, "failed unpack must not leave installDir behind");

    assert.throws(
      () => unpackAtomically("fake.tgz", installDir, { runTar: () => 0 }),
      /archive is incomplete/i,
    );
    assert.equal(fs.existsSync(installDir), false);
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("attach claude defaults working rooms off (30/hr) and writes opt-in env (120/hr, 400/day) with --working-rooms", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-attach-work-test-"));
  try {
    const dataHome = path.join(tmp, "data");
    const fakeProbe = async () => ({
      persona: { id: "11111111-2222-3333-4444-555555555555", slug: "scout", displayName: "Scout" },
      session: { id: "11111111-2222-3333-4444-555555555555", name: "Scout" },
      rooms: [{ id: "r1", slug: "bench", name: "bench" }],
    });
    const fakeKey = "cmk_test_working_rooms_1234567890abcdef";
    const sink = { write() {} };

    const dirOff = path.join(tmp, "agent-off");
    const optsOff = parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--dir", dirOff, "--yes", "--skip-npm-install"]);
    await runAttach(optsOff, {
      readKey: async () => fakeKey,
      probe: fakeProbe,
      findClaude: () => ({ found: true, canDirectRun: true, kind: "native", bin: "claude", resolvedPath: "/usr/bin/claude" }),
      output: sink,
      dataHome,
    });
    const cfgOff = JSON.parse(fs.readFileSync(path.join(dirOff, "chattermax.mcp.json"), "utf8"));
    assert.equal(cfgOff.mcpServers.chattermax.env.CHATTERMAX_WORK_ENABLED, "0");
    assert.equal(cfgOff.mcpServers.chattermax.env.CHATTERMAX_MAX_TURNS_PER_HOUR, "30");

    const dirOn = path.join(tmp, "agent-on");
    const optsOn = parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--dir", dirOn, "--working-rooms", "--yes", "--skip-npm-install"]);
    await runAttach(optsOn, {
      readKey: async () => fakeKey,
      probe: fakeProbe,
      findClaude: () => ({ found: true, canDirectRun: true, kind: "native", bin: "claude", resolvedPath: "/usr/bin/claude" }),
      output: sink,
      dataHome,
    });
    const cfgOn = JSON.parse(fs.readFileSync(path.join(dirOn, "chattermax.mcp.json"), "utf8"));
    assert.equal(cfgOn.mcpServers.chattermax.env.CHATTERMAX_WORK_ENABLED, "1");
    assert.equal(cfgOn.mcpServers.chattermax.env.CHATTERMAX_MAX_TURNS_PER_HOUR, "120");
    assert.equal(cfgOn.mcpServers.chattermax.env.CHATTERMAX_WORK_MAX_AGENT_TURNS_PER_DAY, "400");
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("page ATTACH_CLIENT_REF matches clients/attach/README.md pinned SHA and exists in git history", () => {
  const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..", "..");
  const readme = fs.readFileSync(path.join(repoRoot, "clients", "attach", "README.md"), "utf8");
  const attachTs = fs.readFileSync(path.join(repoRoot, "frontend", "src", "lib", "attach.ts"), "utf8");

  const pageMatch = attachTs.match(/export const ATTACH_CLIENT_REF\s*=\s*['"]([0-9a-f]{40})['"]/);
  assert.ok(pageMatch, "frontend/src/lib/attach.ts must export 40-hex ATTACH_CLIENT_REF");
  const pageSha = pageMatch[1];

  const readmePins = [...readme.matchAll(/--ref\s+([0-9a-f]{40})\b/g)].map((m) => m[1]);
  assert.ok(readmePins.length >= 2, "clients/attach/README.md must pin at least Mac/Linux and Windows commands");
  for (const pin of readmePins) {
    assert.equal(pin, pageSha, `README --ref ${pin} must equal page ATTACH_CLIENT_REF ${pageSha}`);
  }
  const urlPins = [...readme.matchAll(/raw\.githubusercontent\.com\/cpuchip\/ai-chattermax\/([0-9a-f]{40})\//g)].map((m) => m[1]);
  assert.ok(urlPins.length >= 2);
  for (const pin of urlPins) {
    assert.equal(pin, pageSha, `README URL pin ${pin} must equal page ATTACH_CLIENT_REF ${pageSha}`);
  }

  const cat = spawnSync("git", ["cat-file", "-t", pageSha], {
    cwd: repoRoot,
    encoding: "utf8",
    windowsHide: true,
  });
  assert.equal(cat.status, 0, `pinned commit ${pageSha} must exist in git history`);
  assert.equal(cat.stdout.trim(), "commit");
});

test("every claude start line in attach.mjs, both client READMEs, and docs/bring-your-team.md includes --no-chrome and omits ENABLE_TOOL_SEARCH", () => {
  const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..", "..");
  const attachSrc = fs.readFileSync(path.join(repoRoot, "clients", "attach", "attach.mjs"), "utf8");
  assert.ok(!attachSrc.includes("ENABLE_TOOL_SEARCH"), "attach.mjs must not use ENABLE_TOOL_SEARCH");
  const attachTemplateLines = attachSrc
    .split(/\r?\n/)
    .filter((l) => l.includes("--setting-sources project") && l.includes("--strict-mcp-config") && !l.trim().startsWith("*") && !l.trim().startsWith("//"));
  assert.equal(attachTemplateLines.length, 3, "attach.mjs should have 3 start-line templates (display, --details, start script)");
  for (const line of attachTemplateLines) {
    assert.ok(
      line.includes("--no-chrome") || line.includes("${chromeFlag}"),
      `attach.mjs template line missing --no-chrome: ${line}`,
    );
    assert.ok(
      line.includes("--settings ${CLAUDE_SETTINGS_FILE}") || line.includes("${settingsFlag}"),
      `attach.mjs template line missing --settings: ${line}`,
    );
  }

  const docChecks = [
    { rel: path.join("clients", "attach", "README.md"), expectedCount: 1 },
    { rel: path.join("clients", "claude-channel", "README.md"), expectedCount: 1 },
    { rel: path.join("docs", "bring-your-team.md"), expectedCount: 2 },
  ];
  for (const { rel, expectedCount } of docChecks) {
    const content = fs.readFileSync(path.join(repoRoot, rel), "utf8");
    assert.ok(!content.includes("ENABLE_TOOL_SEARCH"), `${rel} must not use ENABLE_TOOL_SEARCH`);
    const startLines = content.split(/\r?\n/).filter((l) => l.includes("--strict-mcp-config"));
    assert.equal(startLines.length, expectedCount, `${rel} expected ${expectedCount} start line(s)`);
    for (const line of startLines) {
      assert.ok(line.includes("--no-chrome"), `${rel} start line missing --no-chrome: ${line}`);
    }
  }
  const guide = fs.readFileSync(path.join(repoRoot, "docs", "bring-your-team.md"), "utf8");
  assert.ok(
    guide.includes("This agent can use the chat. It can't use your files, your shell or your browser."),
    "docs/bring-your-team.md must include the browser tools sentence",
  );
  assert.ok(
    guide.includes("Remote Control") && guide.includes("Require trusted devices") && !guide.includes("disableRemoteControl"),
    "docs/bring-your-team.md must explain Remote Control follows the user's Claude setting and mention Require trusted devices",
  );

  // Both guides must carry the complete chattermax.settings.json matching CLAUDE_ISOLATION_SETTINGS.
  for (const rel of [path.join("clients", "claude-channel", "README.md"), path.join("docs", "bring-your-team.md")]) {
    const md = fs.readFileSync(path.join(repoRoot, rel), "utf8");
    const jsonBlocks = [...md.matchAll(/```json\r?\n([\s\S]*?)```/g)].map((m) => m[1]);
    const parsedSettings = jsonBlocks
      .map((raw) => { try { return JSON.parse(raw); } catch { return null; } })
      .find((obj) => obj && obj.enableArtifact === false);
    assert.ok(parsedSettings, `${rel} must include a complete chattermax.settings.json code block`);
    assert.deepEqual(parsedSettings, CLAUDE_ISOLATION_SETTINGS, `${rel} chattermax.settings.json must match CLAUDE_ISOLATION_SETTINGS`);
    assert.ok(md.includes(CLAUDE_FOLDER_TOOLS_POSIX), `${rel} must include the explicit folder tool allowlist with ToolSearch`);
  }

  const attachReadme = fs.readFileSync(path.join(repoRoot, "clients", "attach", "README.md"), "utf8");
  assert.ok(
    attachReadme.includes(`--settings ${CLAUDE_SETTINGS_FILE}`),
    "clients/attach/README.md must include --settings chattermax.settings.json",
  );
  assert.ok(
    attachReadme.includes(CLAUDE_FOLDER_TOOLS_POSIX),
    "clients/attach/README.md must document the explicit --allow-folder-tools allowlist with ToolSearch",
  );
});

test("attach writes chattermax.settings.json disabling account tools, passes explicit --tools allowlist for --allow-folder-tools, and upgrades previous start files", async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cm-attach-settings-"));
  try {
    const fakeProbe = async () => ({
      persona: { id: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", slug: "scout", displayName: "Scout" },
      session: { id: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", name: "Scout" },
      rooms: [{ id: "r1", slug: "general", name: "general" }],
    });
    const fakeKey = "cmk_test_settings_isolation_12345678";

    // Previous release start.sh WITH --no-chrome and --allow-folder-tools (no --settings, no --tools) must upgrade cleanly.
    const dirPrevSh = path.join(tmp, "prev-folder-sh");
    fs.mkdirSync(dirPrevSh, { recursive: true });
    const prevFolderSh = [
      "#!/usr/bin/env sh",
      'cd "$(dirname "$0")"',
      `exec claude --setting-sources project --strict-mcp-config --mcp-config chattermax.mcp.json --no-chrome --permission-mode manual --allowedTools "${CLAUDE_ALLOWED_TOOLS}" --dangerously-load-development-channels server:chattermax`,
      "",
    ].join("\n");
    fs.writeFileSync(path.join(dirPrevSh, "start.sh"), prevFolderSh, "utf8");

    let detailsOut = "";
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--dir", dirPrevSh, "--allow-folder-tools", "--details", "--allow-existing-dir", "--yes", "--skip-npm-install"]),
      {
        readKey: async () => fakeKey,
        probe: fakeProbe,
        findClaude: () => ({ found: true, canDirectRun: true, kind: "native", bin: "claude", resolvedPath: "/usr/bin/claude" }),
        output: { write(s) { detailsOut += s; } },
        dataHome: path.join(tmp, "data"),
        platform: "linux",
      },
    );

    const settingsPath = path.join(dirPrevSh, CLAUDE_SETTINGS_FILE);
    assert.ok(fs.existsSync(settingsPath), "chattermax.settings.json must be written inside agentDir");
    const settings = JSON.parse(fs.readFileSync(settingsPath, "utf8"));
    assert.equal(settings.enableArtifact, false);
    assert.equal(settings.disableClaudeAiConnectors, true);
    assert.equal("disableRemoteControl" in settings, false, "must leave Remote Control as the person configured it in Claude Code");
    assert.equal(settings.agentPushNotifEnabled, false);
    assert.equal("crossSessionInbound" in settings, false, "must not override user crossSessionInbound setting");
    assert.equal("syncClaudeAiSkills" in settings, false, "must not trash user synced skills");
    assert.equal("syncClaudeAiPlugins" in settings, false, "must not trash user synced plugins");
    for (const tool of ["Artifact", "ListAgents", "SendMessage", "RemoteTrigger", "PushNotification", "SavePlugin", "SendToProject", "SendToProjectContext", "Agent(isolation:remote)"]) {
      assert.ok(settings.permissions?.deny?.includes(tool), `chattermax.settings.json must deny ${tool}`);
    }

    const upgradedSh = fs.readFileSync(path.join(dirPrevSh, "start.sh"), "utf8");
    assert.ok(upgradedSh.includes(`--settings ${CLAUDE_SETTINGS_FILE}`), "previous --allow-folder-tools start.sh must upgrade to include --settings");
    assert.ok(!upgradedSh.includes("--tools="), "--allow-folder-tools start.sh must not use empty --tools=");
    assert.ok(upgradedSh.includes(`--tools "${CLAUDE_FOLDER_TOOLS_POSIX}"`), "--allow-folder-tools start.sh must include explicit --tools allowlist");
    assert.ok(detailsOut.includes(`--settings ${CLAUDE_SETTINGS_FILE}`), "--details output must include --settings");
    assert.ok(detailsOut.includes(`--tools "${CLAUDE_FOLDER_TOOLS_POSIX}"`), "--details output must include explicit --tools allowlist");
    assert.ok(inspectExistingAgentDir(dirPrevSh).includes(CLAUDE_SETTINGS_FILE), "inspectExistingAgentDir must detect chattermax.settings.json");

    // Previous release start.cmd WITH --no-chrome (no --settings, no --tools) must upgrade cleanly on win32.
    const dirPrevCmd = path.join(tmp, "prev-folder-cmd");
    fs.mkdirSync(dirPrevCmd, { recursive: true });
    const prevFolderCmd = [
      "@echo off",
      'cd /d "%~dp0"',
      `claude --setting-sources project --strict-mcp-config --mcp-config chattermax.mcp.json --no-chrome --permission-mode manual --allowedTools "${CLAUDE_ALLOWED_TOOLS}" --dangerously-load-development-channels server:chattermax`,
      "",
    ].join("\r\n");
    fs.writeFileSync(path.join(dirPrevCmd, "start.cmd"), prevFolderCmd, "utf8");
    await runAttach(
      parseAttachArgs(["claude", "--url", "http://127.0.0.1:8080", "--dir", dirPrevCmd, "--allow-folder-tools", "--allow-existing-dir", "--yes", "--skip-npm-install"]),
      {
        readKey: async () => fakeKey,
        probe: fakeProbe,
        findClaude: () => ({ found: true, canDirectRun: true, kind: "native", bin: "claude", resolvedPath: "C:\\claude.exe" }),
        output: { write() {} },
        dataHome: path.join(tmp, "data-win"),
        platform: "win32",
      },
    );
    const upgradedCmd = fs.readFileSync(path.join(dirPrevCmd, "start.cmd"), "utf8");
    assert.ok(upgradedCmd.includes(`--settings ${CLAUDE_SETTINGS_FILE}`), "previous start.cmd must upgrade to include --settings");
    assert.ok(upgradedCmd.includes(`--tools "${CLAUDE_FOLDER_TOOLS_WIN}"`), "Windows --allow-folder-tools start.cmd must include explicit --tools allowlist with PowerShell");
    assert.ok(fs.existsSync(path.join(dirPrevCmd, CLAUDE_SETTINGS_FILE)), "chattermax.settings.json must be written on win32");
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});
