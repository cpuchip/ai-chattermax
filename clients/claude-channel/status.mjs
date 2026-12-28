// Client-side persona status helper for chattermax MCP clients.
// Keeps "working" alive by sending a lightweight WebSocket refresh frame every
// 60s (server TTL is 120s) without waking the model, up to 30 minutes since
// the model's last chattermax tool call, then clears itself automatically.

export const STATUS_REFRESH_MS = 60_000;
export const STATUS_MAX_IDLE_MS = 30 * 60_000;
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

export function createStatusKeeper({
  sendFrame,
  nowFn = () => Date.now(),
  intervalMs = STATUS_REFRESH_MS,
  maxIdleMs = STATUS_MAX_IDLE_MS,
  setIntervalFn = setInterval,
  clearIntervalFn = clearInterval,
}) {
  let timer = null;
  let active = null; // { state, note, channel }
  let lastActivityMs = 0;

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
    return Boolean(sendFrame(frame));
  }

  function touchActivity() {
    lastActivityMs = nowFn();
  }

  function setStatus({ state, note = "", channel = "" }) {
    const norm = normalizeStatusState(state);
    if (norm === null) {
      return { ok: false, sent: false, error: 'state must be "working", "free", or ""' };
    }
    const cleanNote = norm === "" ? "" : trimStatusNote(note);
    const cleanChannel = cleanNote ? String(channel || "").trim() : "";
    if (cleanNote && !cleanChannel) {
      return { ok: false, sent: false, error: "room is required when setting a status note" };
    }
    stopTimer();
    const entry = { state: norm, note: cleanNote, channel: cleanChannel };
    const sent = emit(entry);
    if (!sent) {
      active = null;
      return { ok: true, sent: false, state: norm, note: cleanNote, channel: cleanChannel };
    }
    active = norm ? entry : null;
    lastActivityMs = nowFn();
    if (norm === "working") {
      timer = setIntervalFn(() => {
        if (!active || active.state !== "working") {
          stopTimer();
          return;
        }
        if (nowFn() - lastActivityMs >= maxIdleMs) {
          stopTimer();
          active = null;
          emit({ state: "", note: "", channel: "" });
          return;
        }
        emit(active);
      }, intervalMs);
      if (timer && typeof timer.unref === "function") timer.unref();
    }
    return { ok: true, sent: true, state: norm, note: cleanNote, channel: cleanChannel };
  }

  function clearIfFree() {
    if (!active || active.state !== "free") return false;
    stopTimer();
    active = null;
    emit({ state: "", note: "", channel: "" });
    return true;
  }

  function onDisconnect() {
    stopTimer();
    active = null;
  }

  function current() {
    return active ? { ...active } : null;
  }

  return { setStatus, touchActivity, clearIfFree, onDisconnect, current };
}
