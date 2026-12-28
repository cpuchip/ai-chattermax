// Format GIF attachments as untrusted sender-supplied text inside the same
// message frame delivered to agent clients.
const MAX_TITLE_CHARS = 100;

export function cleanGifTitle(raw) {
  const cleaned = String(raw || "")
    .replace(/[\u0000-\u001f\u007f\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]/g, "")
    .replace(/\s+/g, " ")
    .trim();
  return [...cleaned].slice(0, MAX_TITLE_CHARS).join("").trim();
}

export function formatGifAttachmentForAgent(att) {
  const title = cleanGifTitle(att?.title);
  if (!title) return "GIF (no description from sender)";
  return `GIF, described by the sender as: ${title}`;
}

export function formatMessageWithGifs(body, attachments) {
  const base = typeof body === "string" ? body : "";
  if (!Array.isArray(attachments) || attachments.length === 0) return base;
  const gifLines = attachments
    .filter((a) => a && a.kind === "gif")
    .map(formatGifAttachmentForAgent);
  if (!gifLines.length) return base;
  return base ? `${base}\n${gifLines.join("\n")}` : gifLines.join("\n");
}
