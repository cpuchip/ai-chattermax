/**
 * Security primitives for Chattermax agent clients:
 * - Node.js version enforcement (22+)
 * - URL scheme and redirect enforcement (HTTPS only except loopback; never follow redirects with keys)
 * - CLI argument key refusal (keys must never appear in argv)
 * - Secret redaction for logs and error messages
 * - User-only secret file creation and verification (0600 on POSIX; icacls verified on Windows)
 * - Git repository detection so agent folders stay outside git working trees by default
 */
import { execFileSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

const KEY_RE = /(?:cmk|cmp)_[A-Za-z0-9_-]{8,}/g;
const LOOPBACK_HOSTS = new Set(["localhost", "127.0.0.1", "::1", "[::1]"]);

export const MIN_NODE_MAJOR = 22;

/**
 * Verifies the running Node.js version is at least minMajor (default 22).
 */
export function assertNodeVersion(versionStr = process.versions.node, minMajor = MIN_NODE_MAJOR) {
  const major = Number(String(versionStr || "").split(".")[0]);
  if (!Number.isInteger(major) || major < minMajor) {
    throw new Error(
      `Chattermax requires Node.js ${minMajor} or newer (found Node.js ${versionStr || "unknown"}). Please upgrade Node.js from https://nodejs.org and try again.`,
    );
  }
  return major;
}

export function redactSecrets(text) {
  return String(text ?? "").replace(KEY_RE, "[REDACTED_KEY]");
}

export function isLoopbackHost(hostname) {
  const h = String(hostname || "").toLowerCase();
  return LOOPBACK_HOSTS.has(h);
}

/**
 * Validates a Chattermax server base URL.
 * Allows https:// everywhere; allows http:// ONLY for loopback hosts (local tests).
 * Rejects embedded credentials, fragments, query strings, and other schemes.
 */
export function validateServerUrl(raw) {
  const input = String(raw ?? "").trim();
  if (!input) throw new Error("server URL is required");
  let u;
  try {
    u = new URL(input);
  } catch {
    throw new Error(`invalid server URL: ${redactSecrets(input)}`);
  }
  if (u.username || u.password) {
    throw new Error("server URL must not contain embedded credentials");
  }
  if (u.search || u.hash) {
    throw new Error("server URL must not contain query parameters or fragments");
  }
  if (u.protocol === "https:") {
    // always allowed
  } else if (u.protocol === "http:") {
    if (!isLoopbackHost(u.hostname)) {
      throw new Error(`refusing insecure http:// URL for non-local host "${u.hostname}" (use https://)`);
    }
  } else {
    throw new Error(`unsupported URL scheme "${u.protocol}" (use https://)`);
  }
  const baseUrl = u.toString().replace(/\/+$/, "");
  const wsUrl = baseUrl.replace(/^http/, "ws");
  return { baseUrl, wsUrl, origin: u.origin, hostname: u.hostname, protocol: u.protocol };
}

/**
 * Fetches a Chattermax URL without ever following HTTP redirects (so keys/Authorization
 * headers can never be forwarded to another host or path).
 */
export async function safeFetch(url, options = {}) {
  let u;
  try {
    u = new URL(url);
  } catch {
    throw new Error(`invalid request URL: ${redactSecrets(url)}`);
  }
  validateServerUrl(u.origin);
  if (u.username || u.password) {
    throw new Error("request URL must not contain embedded credentials");
  }
  const res = await fetch(u.toString(), {
    ...options,
    redirect: "manual",
  });
  if (res.status >= 300 && res.status < 400) {
    const loc = res.headers.get("location") || "";
    throw new Error(
      `refused HTTP ${res.status} redirect from ${u.origin}${loc ? " (location omitted for safety)" : ""}; keys are never sent across redirects`,
    );
  }
  return res;
}

/**
 * Rejects any attempt to pass a persona key on the command line.
 */
export function refuseCliKey(argv) {
  for (const arg of argv) {
    const s = String(arg ?? "");
    if (
      s === "--key" ||
      s === "-k" ||
      s === "--token" ||
      s.startsWith("--key=") ||
      s.startsWith("-k=") ||
      s.startsWith("--token=") ||
      KEY_RE.test(s)
    ) {
      KEY_RE.lastIndex = 0;
      throw new Error(
        "refused: never pass a persona key on the command line (argv is visible in process lists and shell history). Enter it at the hidden prompt or via stdin.",
      );
    }
    KEY_RE.lastIndex = 0;
  }
}

export function validateKeyFormat(raw) {
  const key = String(raw ?? "").trim();
  if (!key) throw new Error("persona key is empty");
  if (/\s/.test(key)) throw new Error("persona key must not contain whitespace");
  if (!key.startsWith("cmk_") || key.length < 12) {
    throw new Error("persona key must start with cmk_");
  }
  return key;
}

function winSystemTool(exe) {
  const sysRoot = process.env.SystemRoot || "C:\\Windows";
  return path.join(sysRoot, "System32", exe);
}

let cachedWinIdentity = null;

/**
 * Resolves the current Windows user's DOMAIN\User and SID via System32\whoami.exe
 * (explicitly using System32 so Git Bash /usr/bin/whoami on PATH cannot shadow it).
 */
export function getWindowsCurrentUser() {
  if (cachedWinIdentity) return cachedWinIdentity;
  const out = execFileSync(winSystemTool("whoami.exe"), ["/user", "/fo", "csv", "/nh"], {
    encoding: "utf8",
    windowsHide: true,
  }).trim();
  const m = /^"([^"]+)","([^"]+)"/.exec(out);
  if (!m) {
    throw new Error("could not determine current Windows user SID via whoami.exe");
  }
  cachedWinIdentity = { account: m[1], sid: m[2] };
  return cachedWinIdentity;
}

function lockWindowsAcl(targetPath, isDir = false) {
  const { sid } = getWindowsCurrentUser();
  const icacls = winSystemTool("icacls.exe");
  const perm = isDir ? `*${sid}:(OI)(CI)(F)` : `*${sid}:(F)`;
  execFileSync(icacls, [targetPath, "/reset"], {
    encoding: "utf8",
    windowsHide: true,
    stdio: ["ignore", "pipe", "pipe"],
  });
  execFileSync(icacls, [targetPath, "/inheritance:r", "/grant:r", perm], {
    encoding: "utf8",
    windowsHide: true,
    stdio: ["ignore", "pipe", "pipe"],
  });
}

/**
 * Parses icacls output for a single file/directory and verifies that ONLY the
 * current Windows user has an ACE (no Users, Everyone, Administrators, SYSTEM, etc.).
 */
export function parseAndVerifyWindowsIcacls(icaclsOutput, targetPath, currentAccount) {
  const lines = String(icaclsOutput || "")
    .split(/\r?\n/)
    .map((l) => l.trimEnd())
    .filter((l) => l.trim() && !/^Successfully processed /i.test(l.trim()));

  if (lines.length === 0) {
    return { ok: false, reason: "icacls returned no ACL entries" };
  }
  const expectedLower = currentAccount.toLowerCase();
  const normalizedTarget = path.resolve(targetPath);
  const principals = [];

  for (let idx = 0; idx < lines.length; idx++) {
    let entry = lines[idx];
    if (idx === 0) {
      const resolvedPrefix = normalizedTarget;
      if (entry.toLowerCase().startsWith(resolvedPrefix.toLowerCase())) {
        entry = entry.slice(resolvedPrefix.length).trim();
      } else if (entry.toLowerCase().startsWith(targetPath.toLowerCase())) {
        entry = entry.slice(targetPath.length).trim();
      } else {
        const m = /\s+([^\s:]+:[\(\)A-Za-z,]+)$/.exec(entry);
        entry = m ? m[1] : entry.trim();
      }
    } else {
      entry = entry.trim();
    }
    const colon = entry.indexOf(":");
    if (colon <= 0) {
      return { ok: false, reason: `unrecognized icacls line: ${entry}` };
    }
    const principal = entry.slice(0, colon).trim();
    principals.push(principal);
    if (principal.toLowerCase() !== expectedLower) {
      return {
        ok: false,
        reason: `file is readable/accessible by another principal (${principal}); expected only ${currentAccount}`,
      };
    }
  }
  if (principals.length === 0) {
    return { ok: false, reason: "no user ACL entry found" };
  }
  return { ok: true, principals };
}

/**
 * Verifies that a secret file is readable only by the current user.
 * - POSIX: mode must have zero group/other bits (0600 or 0400).
 * - Windows: inspects real icacls.exe output and verifies only the current user has access.
 */
export function verifySecretFilePermissions(filePath) {
  const abs = path.resolve(filePath);
  const st = fs.lstatSync(abs);
  if (st.isSymbolicLink()) {
    throw new Error(`refusing symbolic link for secret file: ${abs}`);
  }
  if (!st.isFile()) {
    throw new Error(`secret path is not a regular file: ${abs}`);
  }
  if (process.platform === "win32") {
    const { account } = getWindowsCurrentUser();
    const out = execFileSync(winSystemTool("icacls.exe"), [abs], {
      encoding: "utf8",
      windowsHide: true,
      stdio: ["ignore", "pipe", "pipe"],
    });
    const check = parseAndVerifyWindowsIcacls(out, abs, account);
    if (!check.ok) {
      throw new Error(`secret file permissions check failed for ${abs}: ${check.reason}`);
    }
    return { platform: "win32", principals: check.principals };
  }
  const mode = st.mode & 0o777;
  if ((mode & 0o077) !== 0) {
    throw new Error(
      `secret file ${abs} has overly broad permissions (${mode.toString(8)}); expected 600 (run chmod 600)`,
    );
  }
  return { platform: process.platform, mode: mode.toString(8) };
}

/**
 * Ensures a directory exists with user-only permissions (0700 on POSIX; user-only ACL on Windows).
 */
export function ensurePrivateDir(dirPath) {
  const abs = path.resolve(dirPath);
  fs.mkdirSync(abs, { recursive: true, mode: 0o700 });
  if (process.platform === "win32") {
    lockWindowsAcl(abs, true);
  } else {
    fs.chmodSync(abs, 0o700);
  }
  return abs;
}

/**
 * Writes a secret to filePath so it NEVER exists on disk with broad permissions:
 * 1. Ensures parent dir is user-only.
 * 2. Creates an empty temp file with 0600 (and locks Windows ACL before writing secret bytes).
 * 3. Writes the secret, closes, atomically renames into place.
 * 4. Verifies permissions on the final path (icacls on Windows, stat on POSIX).
 */
export function writeSecretFile(filePath, secret) {
  const abs = path.resolve(filePath);
  const dir = path.dirname(abs);
  ensurePrivateDir(dir);

  const tmp = path.join(dir, `.tmp-${process.pid}-${crypto.randomBytes(8).toString("hex")}`);
  let fd;
  try {
    fd = fs.openSync(tmp, "wx", 0o600);
    fs.closeSync(fd);
    fd = null;

    if (process.platform === "win32") {
      lockWindowsAcl(tmp);
    } else {
      fs.chmodSync(tmp, 0o600);
    }

    fs.writeFileSync(tmp, `${String(secret).trim()}\n`, { encoding: "utf8", mode: 0o600 });
    fs.renameSync(tmp, abs);

    if (process.platform === "win32") {
      lockWindowsAcl(abs);
    } else {
      fs.chmodSync(abs, 0o600);
    }
    return verifySecretFilePermissions(abs);
  } catch (err) {
    if (fd !== null && fd !== undefined) {
      try { fs.closeSync(fd); } catch {}
    }
    try { fs.unlinkSync(tmp); } catch {}
    throw err;
  }
}

/**
 * Reads a key file after verifying it is user-only readable.
 */
export function readSecretFile(filePath) {
  verifySecretFilePermissions(filePath);
  const raw = fs.readFileSync(filePath, "utf8");
  return validateKeyFormat(raw);
}

/**
 * Walks up from dir looking for a .git directory or file.
 * Resolves symlinks on the deepest existing ancestor first so a symlinked
 * path pointing inside a git repository is still detected.
 * Returns the git root path if inside a git repository, otherwise null.
 */
export function findGitRoot(dir) {
  let probe = path.resolve(dir);
  const missingTail = [];
  while (!fs.existsSync(probe)) {
    const parent = path.dirname(probe);
    if (parent === probe) break;
    missingTail.unshift(path.basename(probe));
    probe = parent;
  }
  let realBase = probe;
  try {
    realBase = fs.realpathSync(probe);
  } catch {
    realBase = probe;
  }
  let cur = missingTail.length ? path.join(realBase, ...missingTail) : realBase;
  for (;;) {
    if (fs.existsSync(path.join(cur, ".git"))) {
      return cur;
    }
    const parent = path.dirname(cur);
    if (parent === cur) return null;
    cur = parent;
  }
}

export function defaultDataHome() {
  if (process.env.CHATTERMAX_HOME) {
    return path.resolve(process.env.CHATTERMAX_HOME);
  }
  return path.join(os.homedir(), ".chattermax");
}

export function safeSlug(name, fallback = "agent") {
  const s = String(name || "")
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 48);
  return s || fallback;
}
