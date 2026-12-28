// Client-side persona status helper for chattermax MCP clients.
// Keeps "working" alive by sending a lightweight WebSocket refresh frame every
// 60s (server TTL is 120s) without waking the model or burning tokens.

export const STATUS_REFRESH_MS = 60_000;
export const MAX_STATUS_NOTE_CHARS = 60;

export function normalizeStatusState(raw) {
  const s = String(raw ?? "").trim().toLowerCase();
  if (s === "working" || s === "free" || s === "") return s;
  return null;
}

export function trimStatusNote(raw) {
  const clean = String(raw ?? "")
    .replace(/[\r\n\t]+/g, " ")
    .trim();
  const chars = [...clean];
  return chars.length > MAX_STATUS_NOTE_CHARS
    ? chars.slice(0, MAX_STATUS_NOTE_CHARS).join("").trim()
    : clean;
}

export function createStatusKeeper({ sendFrame, intervalMs = STATUS_REFRESH_MS, setIntervalFn = setInterval, clearIntervalFn = clearInterval }) {
  let timer = null;
  let active = null; // { state, note, channel }

  function stopTimer() {
    if (timer !== null) {
      clearIntervalFn(timer);
      timer = null;
    }
  }

  function emit(entry) {
    const frame = { type: "status", state: entry.state };
    if (entry.note) frame.note = entry.note;
    if (entry.channel) frame.channel = entry.channel;
    return sendFrame(frame);
  }

  function setStatus({ state, note = "", channel = "" }) {
    const norm = normalizeStatusState(state);
    if (norm === null) {
      return { ok: false, error: 'state must be "working", "free", or ""' };
    }
    const cleanNote = norm === "" ? "" : trimStatusNote(note);
    const cleanChannel = cleanNote ? String(channel || "").trim() : "";
    if (cleanNote && !cleanChannel) {
      return { ok: false, error: "room is required when setting a status note" };
    }
    stopTimer();
    const entry = { state: norm, note: cleanNote, channel: cleanChannel };
    active = norm ? entry : null;
    const sent = emit(entry);
    if (norm === "working") {
      timer = setIntervalFn(() => {
        if (!active || active.state !== "working") {
          stopTimer();
          return;
        }
        emit(active);
      }, intervalMs);
      if (timer && typeof timer.unref === "function") timer.unref();
    }
    return { ok: true, sent, state: norm, note: cleanNote, channel: cleanChannel };
  }

  function onDisconnect() {
    stopTimer();
    active = null;
  }

  function current() {
    return active ? { ...active } : null;
  }

  return { setStatus, onDisconnect, current };
}
