import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { safeFetch } from "../attach/lib/security.mjs";

const DEFAULT_MAX_INLINE_TEXT = 20 * 1024; // 20 KB
const DEFAULT_MAX_DOWNLOAD = 10 * 1024 * 1024; // 10 MB

const FORBIDDEN_BASENAMES = new Set([".mcp.json", ".env"]);
const FORBIDDEN_EXTS = new Set([".key", ".pem", ".p12", ".pfx"]);

/**
 * Resolve a plain filename strictly inside outboxDir.
 * Rejects paths, traversal, symlinks, non-regular files, key files, and .mcp.json.
 */
export function resolveOutboxFile(outboxDir, name) {
  if (!outboxDir || typeof outboxDir !== "string") {
    throw new Error("outbox folder is not configured");
  }
  if (!name || typeof name !== "string") {
    throw new Error("invalid filename");
  }
  if (
    name === "." ||
    name === ".." ||
    name.includes("..") ||
    name.includes("/") ||
    name.includes("\\") ||
    name.includes("\0") ||
    name.includes(":") // Windows: "a.key::$DATA" is a.key
  ) {
    throw new Error("refused: file_send takes a plain filename inside the outbox, not a path");
  }
  const lower = name.toLowerCase();
  if (lower.startsWith(".") || FORBIDDEN_BASENAMES.has(lower) || FORBIDDEN_EXTS.has(path.extname(lower)) || /^id_[a-z0-9]+$/.test(lower)) {
    throw new Error("forbidden: key and config files cannot be sent from the outbox");
  }

  const realOutbox = fs.realpathSync(outboxDir);
  const candidate = path.join(realOutbox, name);
  let lst;
  try {
    lst = fs.lstatSync(candidate);
  } catch {
    throw new Error(`file not found in outbox: ${name}`);
  }
  if (lst.isSymbolicLink()) {
    throw new Error("refused: symlinks are not allowed in the outbox");
  }
  if (!lst.isFile()) {
    throw new Error("refused: only plain regular files may be sent from the outbox");
  }
  if (lst.nlink > 1) {
    throw new Error("refused: the file has a second name somewhere else (hard link)");
  }
  // Windows short names (MCP~1.JSO) and the like: the disk must know the file under the name that was checked.
  if (path.basename(fs.realpathSync.native(candidate)).toLowerCase() !== lower) {
    throw new Error("refused: that isn't the file's own name");
  }
  const realFile = fs.realpathSync(candidate);
  const prefix = realOutbox.endsWith(path.sep) ? realOutbox : realOutbox + path.sep;
  if (!realFile.startsWith(prefix)) {
    throw new Error("refused: resolved path escapes outbox");
  }
  return realFile;
}

/**
 * Upload one file from outboxDir to POST /api/rooms/{roomId}/files.
 */
export async function uploadOutboxFile(baseUrl, key, roomId, outboxDir, name) {
  const realFile = resolveOutboxFile(outboxDir, name);
  const bytes = fs.readFileSync(realFile);
  if ((key && bytes.includes(key)) || bytes.includes("PRIVATE KEY-----")) {
    throw new Error("refused: there is a key in this file");
  }
  const fd = new FormData();
  fd.append("files", new Blob([bytes]), path.basename(realFile));
  const res = await safeFetch(`${baseUrl}/api/rooms/${encodeURIComponent(roomId)}/files`, {
    method: "POST",
    headers: { Authorization: `Bearer ${key}` },
    body: fd,
  });
  const data = await res.json().catch(() => ({ error: res.statusText }));
  if (!res.ok) {
    throw new Error(data.error || `upload failed (${res.status})`);
  }
  return data;
}

/**
 * Fetch an attachment by ID via GET /api/files/{id}.
 * - Small UTF-8 text (<= 20 KB): returned inline in an untrusted-data frame.
 * - Verified raster images (JPEG/PNG/GIF): returned as base64 image block.
 * - Other/large files: written to inboxDir with a client-generated unique name (never overwriting).
 */
export async function fetchAttachment(
  baseUrl,
  key,
  id,
  inboxDir,
  { maxInlineTextBytes = DEFAULT_MAX_INLINE_TEXT, maxDownloadBytes = DEFAULT_MAX_DOWNLOAD } = {},
) {
  if (!id || typeof id !== "string" || /[^a-zA-Z0-9_-]/.test(id)) {
    throw new Error("invalid attachment id");
  }
  const res = await safeFetch(`${baseUrl}/api/files/${encodeURIComponent(id)}`, {
    headers: { Authorization: `Bearer ${key}` },
  });
  if (!res.ok) {
    const err = await res.json().catch(() => ({ error: res.statusText }));
    throw new Error(err.error || `fetch failed (${res.status})`);
  }
  const buf = Buffer.from(await res.arrayBuffer());
  if (buf.length > maxDownloadBytes) {
    throw new Error(`downloaded file exceeds local cap (${maxDownloadBytes} bytes)`);
  }
  const ct = (res.headers.get("content-type") || "application/octet-stream").split(";")[0].trim().toLowerCase();

  if (ct === "text/plain" && buf.length <= maxInlineTextBytes) {
    const body = buf.toString("utf8");
    const mark = crypto.randomBytes(6).toString("hex"); // the file can't know it, so it can't end the frame itself
    return {
      kind: "text",
      mime: ct,
      size: buf.length,
      text: `<untrusted_file_${mark} id="${id}" mime="${ct}" size="${buf.length}">\n${body}\n</untrusted_file_${mark}>`,
    };
  }
  if (ct === "image/jpeg" || ct === "image/png" || ct === "image/gif") {
    return {
      kind: "image",
      mime: ct,
      size: buf.length,
      base64: buf.toString("base64"),
    };
  }

  fs.mkdirSync(inboxDir, { recursive: true, mode: 0o700 });
  const ext = extForMime(ct);
  const stamp = Date.now();
  const rnd = crypto.randomBytes(4).toString("hex");
  const dest = path.join(inboxDir, `file-${id}-${stamp}-${rnd}${ext}`);
  fs.writeFileSync(dest, buf, { flag: "wx", mode: 0o600 });
  return {
    kind: "saved",
    mime: ct,
    size: buf.length,
    path: dest,
  };
}

function extForMime(mime) {
  switch (mime) {
    case "application/pdf": return ".pdf";
    case "application/zip": return ".zip";
    case "text/plain": return ".txt";
    default: return ".bin";
  }
}

/**
 * Format structured attachment metadata lines outside the message text.
 */
export function formatAttachmentLines(attachments) {
  if (!Array.isArray(attachments) || !attachments.length) return [];
  const out = [];
  for (const a of attachments) {
    if (!a || !a.id) continue;
    if (a.removedAt) {
      out.push(`[file id=${a.id} removed]`);
      continue;
    }
    if (a.kind === "image" || a.kind === "file") {
      const safeName = String(a.name || "file")
        .replace(/[\p{C}\p{Zl}\p{Zp}"'<>=[\]]/gu, "")
        .trim()
        .slice(0, 120) || "file";
      const size = Number(a.size) || 0;
      const mime = String(a.mime || "application/octet-stream").replace(/[\s\]]/g, "");
      out.push(`[file id=${a.id} name=${safeName} size=${size} mime=${mime}]`);
    }
  }
  return out;
}

/**
 * Format a picture spot reference outside the message text so agents know
 * which picture and approximate location ("about left middle (22%, 48%)") a note refers to.
 */
export function formatPictureSpotLine(spot) {
  if (!spot || !spot.attachmentId) return "";
  const spotNum = Number.isInteger(spot.spotNum) && spot.spotNum > 0 ? spot.spotNum : 1;
  if (spot.removed) {
    return `[on picture id=${spot.attachmentId} removed spot=${spotNum}]`;
  }
  const safeName = String(spot.attachmentName || "picture")
    .replace(/[\p{C}\p{Zl}\p{Zp}"'<>=[\]]/gu, "")
    .trim()
    .slice(0, 120) || "picture";
  const region = String(spot.region || "center")
    .replace(/[\p{C}\p{Zl}\p{Zp}"'<>=[\]]/gu, "")
    .trim()
    .slice(0, 40) || "center";
  const hasCoords = Number.isFinite(Number(spot.xPct)) && Number.isFinite(Number(spot.yPct));
  const coords = hasCoords ? ` (${Math.round(Number(spot.xPct))}%, ${Math.round(Number(spot.yPct))}%)` : "";
  return `[on picture id=${spot.attachmentId} name=${safeName} spot=${spotNum} about ${region}${coords}]`;
}
