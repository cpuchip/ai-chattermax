#!/usr/bin/env node
/**
 * bootstrap.mjs: pinned-version one-command installer for Chattermax attach.
 *
 * Security rules:
 * - Requires Node.js 22 or newer (checked at entry before touching disk).
 * - Accepts ONLY an immutable 40-hex commit SHA or a release tag matching attach-vN.N.N.
 *   Refuses moving refs (main, master, develop, release, HEAD, etc.).
 * - Requires --ref <pinned-ref> so the caller explicitly pins the version downloaded.
 * - Explains every step and destination path before writing anything, and asks confirmation.
 * - Downloads only over HTTPS from GitHub (github.com / codeload.github.com).
 * - Unpacks into a sibling temp directory and renames atomically into place so a broken
 *   unpack never leaves a partial install behind.
 * - Installs under the current user's ~/.chattermax/client/<ref> (no admin rights).
 * - Never accepts a persona key on the command line.
 */
import { spawn, spawnSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import readline from "node:readline";
import { fileURLToPath } from "node:url";

export const REPO = "cpuchip/ai-chattermax";
export const MIN_NODE_MAJOR = 22;

const COMMIT_SHA_RE = /^[0-9a-f]{40}$/i;
const RELEASE_TAG_RE = /^attach-v\d+\.\d+\.\d+$/;
const ALLOWED_DOWNLOAD_HOSTS = new Set(["github.com", "codeload.github.com"]);
const KEY_RE = /cmk_[A-Za-z0-9_-]{8,}/;

export function assertNodeVersion(versionStr = process.versions.node, minMajor = MIN_NODE_MAJOR) {
  const major = Number(String(versionStr || "").split(".")[0]);
  if (!Number.isInteger(major) || major < minMajor) {
    throw new Error(
      `Chattermax requires Node.js ${minMajor} or newer (found Node.js ${versionStr || "unknown"}). Please upgrade Node.js from https://nodejs.org and try again.`,
    );
  }
  return major;
}

export function assertPinnedRef(ref) {
  const clean = String(ref || "").trim();
  if (!clean) {
    throw new Error("a pinned --ref (40-hex commit SHA or attach-vN.N.N tag) is required");
  }
  if (!COMMIT_SHA_RE.test(clean) && !RELEASE_TAG_RE.test(clean)) {
    throw new Error(
      `refusing unpinned or invalid ref "${clean}"; only a 40-character hex commit SHA or attach-vN.N.N tag is allowed`,
    );
  }
  return COMMIT_SHA_RE.test(clean) ? clean.toLowerCase() : clean;
}

function refuseCliKeys(argv) {
  for (const a of argv) {
    const s = String(a || "");
    if (s === "--key" || s === "-k" || s.startsWith("--key=") || KEY_RE.test(s)) {
      throw new Error("refused: never pass a persona key on the command line");
    }
  }
}

export function archiveUrlForRef(ref) {
  const pinned = assertPinnedRef(ref);
  return `https://github.com/${REPO}/archive/${encodeURIComponent(pinned)}.tar.gz`;
}

async function downloadGitHubArchive(url, destFile) {
  let current = url;
  for (let hops = 0; hops < 4; hops++) {
    const u = new URL(current);
    if (u.protocol !== "https:" || !ALLOWED_DOWNLOAD_HOSTS.has(u.hostname.toLowerCase())) {
      throw new Error(`refused download from untrusted host: ${u.origin}`);
    }
    const res = await fetch(current, { redirect: "manual" });
    if (res.status >= 300 && res.status < 400) {
      const loc = res.headers.get("location");
      if (!loc) throw new Error(`redirect ${res.status} without location`);
      current = new URL(loc, current).toString();
      continue;
    }
    if (!res.ok) {
      throw new Error(`download failed with HTTP ${res.status} for ${u.origin}${u.pathname}`);
    }
    const buf = Buffer.from(await res.arrayBuffer());
    fs.writeFileSync(destFile, buf);
    return;
  }
  throw new Error("too many redirects while downloading archive");
}

function tarBin() {
  if (process.platform === "win32") {
    const sysTar = path.join(process.env.SystemRoot || "C:\\Windows", "System32", "tar.exe");
    if (fs.existsSync(sysTar)) return sysTar;
  }
  return "tar";
}

/**
 * Unpacks a downloaded .tar.gz into a sibling temp dir, verifies the expected
 * entrypoint exists, and atomically renames into installDir.
 */
export function unpackAtomically(tarballPath, installDir, { runTar = null } = {}) {
  const parent = path.dirname(installDir);
  fs.mkdirSync(parent, { recursive: true, mode: 0o700 });
  const stageDir = path.join(parent, `.stage-${path.basename(installDir)}-${process.pid}-${crypto.randomBytes(6).toString("hex")}`);
  fs.mkdirSync(stageDir, { recursive: true, mode: 0o700 });
  try {
    const status = runTar
      ? runTar(tarballPath, stageDir)
      : (spawnSync(tarBin(), ["-xzf", tarballPath, "--strip-components=1", "-C", stageDir], { stdio: "inherit" }).status ?? 1);
    if (status !== 0) {
      throw new Error(`tar extraction failed with exit code ${status}`);
    }
    const expectedEntry = path.join(stageDir, "clients", "attach", "attach.mjs");
    if (!fs.existsSync(expectedEntry)) {
      throw new Error("archive is incomplete: clients/attach/attach.mjs not found after unpack");
    }
    if (!fs.existsSync(installDir)) {
      fs.renameSync(stageDir, installDir);
    } else {
      fs.rmSync(stageDir, { recursive: true, force: true });
    }
    return path.join(installDir, "clients", "attach", "attach.mjs");
  } catch (err) {
    try { fs.rmSync(stageDir, { recursive: true, force: true }); } catch {}
    throw err;
  }
}

export function formatBootstrapPlan({
  pinned,
  installDir,
  url,
  passThrough = [],
  details = false,
  folderDisplay = "~/.chattermax",
}) {
  if (details) {
    const attachEntry = path.join(installDir, "clients", "attach", "attach.mjs");
    return [
      "",
      "Chattermax client bootstrap",
      `  Repository:   https://github.com/${REPO}`,
      `  Pinned ref:   ${pinned} (immutable version)`,
      `  Download URL: ${url}`,
      `  Install dir:  ${installDir} (user-owned, no admin rights)`,
      `  Next step:    node "${attachEntry}" ${passThrough.join(" ")}`,
      "",
    ].join("\n");
  }
  return [
    "",
    `This downloads this chat's own connector (open code: https://github.com/${REPO}/tree/${pinned}/clients) into a folder of yours, ${folderDisplay}, and starts it.`,
    "",
  ].join("\n");
}

async function askConfirm(question) {
  if (!process.stdin.isTTY) return false;
  const rl = readline.createInterface({ input: process.stdin, output: process.stderr, terminal: true });
  return new Promise((resolve) => {
    let settled = false;
    const finish = (val) => {
      if (settled) return;
      settled = true;
      rl.close();
      resolve(val);
    };
    rl.once("SIGINT", () => {
      try { process.stderr.write("\n"); } catch {}
      finish(false);
    });
    rl.once("close", () => finish(false));
    rl.question(question, (answer) => {
      const norm = String(answer || "").trim().toLowerCase();
      finish(norm === "y" || norm === "yes");
    });
  });
}

async function main() {
  try {
    assertNodeVersion();
  } catch (err) {
    console.error(`[bootstrap] ${err.message}`);
    process.exitCode = 2;
    return;
  }

  const rawArgs = process.argv.slice(2);
  refuseCliKeys(rawArgs);

  let ref = "";
  let yes = false;
  let details = false;
  const passThrough = [];

  for (let i = 0; i < rawArgs.length; i++) {
    const a = rawArgs[i];
    if (a === "--ref" && rawArgs[i + 1]) {
      ref = rawArgs[++i];
    } else if (a.startsWith("--ref=")) {
      ref = a.slice("--ref=".length);
    } else if (a === "--yes" || a === "-y") {
      yes = true;
      passThrough.push(a);
    } else if (a === "--details") {
      details = true;
      passThrough.push(a);
    } else {
      passThrough.push(a);
    }
  }

  const pinned = assertPinnedRef(ref);
  const url = archiveUrlForRef(pinned);
  const customHome = Boolean(process.env.CHATTERMAX_HOME);
  const home = customHome
    ? path.resolve(process.env.CHATTERMAX_HOME)
    : path.join(os.homedir(), ".chattermax");
  const installDir = path.join(home, "client", pinned);
  const attachEntry = path.join(installDir, "clients", "attach", "attach.mjs");

  console.log(formatBootstrapPlan({
    pinned,
    installDir,
    url,
    passThrough,
    details,
    folderDisplay: customHome ? home : "~/.chattermax",
  }));

  if (!yes) {
    const ok = await askConfirm("Download it? [y/N] ");
    if (!ok) {
      console.error("Cancelled.");
      process.exitCode = 1;
      return;
    }
  }

  if (!fs.existsSync(attachEntry)) {
    const tmpTar = path.join(os.tmpdir(), `chattermax-${pinned}-${process.pid}.tar.gz`);
    try {
      console.log(`Downloading ${pinned}...`);
      await downloadGitHubArchive(url, tmpTar);
      unpackAtomically(tmpTar, installDir);
    } finally {
      try { fs.unlinkSync(tmpTar); } catch {}
    }
  }

  const child = spawn(process.execPath, [attachEntry, ...passThrough], {
    stdio: "inherit",
  });
  const forwardSigInt = () => {
    // On Windows, child.kill("SIGINT") terminates the child abruptly instead of
    // delivering Ctrl-C, and console Ctrl-C already reaches the child directly.
    if (process.platform !== "win32" && !child.killed && child.exitCode === null) {
      try { child.kill("SIGINT"); } catch {}
    }
  };
  process.on("SIGINT", forwardSigInt);
  const cleanupSignal = () => process.off("SIGINT", forwardSigInt);
  child.on("error", (err) => {
    cleanupSignal();
    console.error(`[bootstrap] ${err.message}`);
    process.exitCode = 1;
  });
  child.on("exit", (code, signal) => {
    cleanupSignal();
    process.exitCode = code ?? (signal ? 130 : 0);
  });
}

const samePath = (a, b) => {
  const norm = (p) => {
    try { p = fs.realpathSync(p); } catch { p = path.resolve(p); }
    return process.platform === "win32" ? p.toLowerCase() : p;
  };
  return norm(a) === norm(b);
};

if (process.argv[1] && samePath(process.argv[1], fileURLToPath(import.meta.url))) {
  main().catch((err) => {
    console.error(`[bootstrap] ${err.message}`);
    process.exitCode = 1;
  });
}
