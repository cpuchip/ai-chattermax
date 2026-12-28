import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";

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
    name.includes("\0")
  ) {
    throw new Error("refused: file_send takes a plain filename inside the outbox, not a path");
  }
  const lower = name.toLowerCase();
  if (FORBIDDEN_BASENAMES.has(lower) || FORBIDDEN_EXTS.has(path.extname(lower))) {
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
  const fd = new FormData();
  fd.append("files", new Blob([bytes]), path.basename(realFile));
  const res = await fetch(`${baseUrl}/api/rooms/${encodeURIComponent(roomId)}/files`, {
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
  const res = await fetch(`${baseUrl}/api/files/${encodeURIComponent(id)}`, {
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
    return {
      kind: "text",
      mime: ct,
      size: buf.length,
      text: `<untrusted_file id="${id}" mime="${ct}" size="${buf.length}">\n${body}\n</untrusted_file>`,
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
        .replace(/[\u0000-\u001f\u007f\u200e\u200f\u202a-\u202e"'[\]]/g, "")
        .trim()
        .slice(0, 120) || "file";
      const size = Number(a.size) || 0;
      const mime = String(a.mime || "application/octet-stream").replace(/[\s\]]/g, "");
      out.push(`[file id=${a.id} name=${safeName} size=${size} mime=${mime}]`);
    }
  }
  return out;
}
