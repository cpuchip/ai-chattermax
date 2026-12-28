// Client-side persona status helper for chattermax MCP clients.
// Keeps "working" alive by sending a lightweight WebSocket refresh frame every
// 60s (server TTL is 120s) without waking the model, up to 30 minutes since
// the model's last chattermax tool call, then clears itself automatically.
// Respects the server's 5-second status rate limit by holding non-clear
// changes inside the 5s window and sending the latest one once 5s elapse;
// explicit clears always go immediately and discard any held change.

export const STATUS_REFRESH_MS = 60_000;
export const STATUS_MAX_IDLE_MS = 30 * 60_000;
export const STATUS_MIN_INTERVAL_MS = 5_050;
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
  isConnected = null,
  nowFn = () => Date.now(),
  intervalMs = STATUS_REFRESH_MS,
  maxIdleMs = STATUS_MAX_IDLE_MS,
  minIntervalMs = STATUS_MIN_INTERVAL_MS,
  setIntervalFn = setInterval,
  clearIntervalFn = clearInterval,
  setTimeoutFn = setTimeout,
  clearTimeoutFn = clearTimeout,
}) {
  let refreshTimer = null;
  let pendingTimer = null;
  let pendingEntry = null;
  let active = null; // { state, note, channel }
  let lastActivityMs = 0;
  let lastNonClearSentMs = -Infinity;

  function stopRefreshTimer() {
    if (refreshTimer !== null) {
      clearIntervalFn(refreshTimer);
      refreshTimer = null;
    }
  }

  function stopPendingTimer() {
    if (pendingTimer !== null) {
      clearTimeoutFn(pendingTimer);
      pendingTimer = null;
    }
    pendingEntry = null;
  }

  function emit(entry) {
    const frame = { type: "status", state: entry.state };
    if (entry.note) frame.note = entry.note;
    if (entry.channel) frame.channel = entry.channel;
    return Boolean(sendFrame(frame));
  }

  function startWorkingRefresh() {
    stopRefreshTimer();
    refreshTimer = setIntervalFn(() => {
      if (!active || active.state !== "working") {
        stopRefreshTimer();
        return;
      }
      if (nowFn() - lastActivityMs >= maxIdleMs) {
        stopRefreshTimer();
        stopPendingTimer();
        active = null;
        emit({ state: "", note: "", channel: "" });
        return;
      }
      if (emit(active)) {
        lastNonClearSentMs = nowFn();
      }
    }, intervalMs);
    if (refreshTimer && typeof refreshTimer.unref === "function") refreshTimer.unref();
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
    const entry = { state: norm, note: cleanNote, channel: cleanChannel };

    // Explicit clear always goes out immediately and discards any held change.
    if (norm === "") {
      stopRefreshTimer();
      stopPendingTimer();
      const sent = emit(entry);
      active = null;
      return { ok: true, sent, state: "", note: "", channel: "" };
    }

    if (isConnected && !isConnected()) {
      stopRefreshTimer();
      stopPendingTimer();
      active = null;
      return { ok: true, sent: false, state: norm, note: cleanNote, channel: cleanChannel };
    }

    const now = nowFn();
    const elapsed = now - lastNonClearSentMs;
    if (elapsed < minIntervalMs) {
      // Inside the server's 5s rate-limit window: hold the latest change and
      // send it once the 5s are over. If leaving "working" for "free", clear
      // "working" immediately so the page never lingers as busy.
      const wasWorking = active?.state === "working";
      stopRefreshTimer();
      if (wasWorking && norm === "free") {
        const cleared = emit({ state: "", note: "", channel: "" });
        if (!cleared) {
          stopPendingTimer();
          active = null;
          return { ok: true, sent: false, state: norm, note: cleanNote, channel: cleanChannel };
        }
      }
      if (pendingTimer !== null) {
        clearTimeoutFn(pendingTimer);
        pendingTimer = null;
      }
      pendingEntry = entry;
      active = entry;
      lastActivityMs = now;
      const delay = Math.max(1, minIntervalMs - elapsed);
      pendingTimer = setTimeoutFn(() => {
        pendingTimer = null;
        const toSend = pendingEntry;
        pendingEntry = null;
        if (!toSend) return;
        const ok = emit(toSend);
        if (!ok) {
          active = null;
          stopRefreshTimer();
          return;
        }
        lastNonClearSentMs = nowFn();
        active = toSend;
        if (toSend.state === "working") {
          startWorkingRefresh();
        }
      }, delay);
      if (pendingTimer && typeof pendingTimer.unref === "function") pendingTimer.unref();
      return { ok: true, sent: true, deferred: true, state: norm, note: cleanNote, channel: cleanChannel };
    }

    stopRefreshTimer();
    stopPendingTimer();
    const sent = emit(entry);
    if (!sent) {
      active = null;
      return { ok: true, sent: false, state: norm, note: cleanNote, channel: cleanChannel };
    }
    lastNonClearSentMs = now;
    active = entry;
    lastActivityMs = now;
    if (norm === "working") {
      startWorkingRefresh();
    }
    return { ok: true, sent: true, state: norm, note: cleanNote, channel: cleanChannel };
  }

  function clearIfFree() {
    if (!active || active.state !== "free") return false;
    stopRefreshTimer();
    stopPendingTimer();
    active = null;
    emit({ state: "", note: "", channel: "" });
    return true;
  }

  function onDisconnect() {
    stopRefreshTimer();
    stopPendingTimer();
    active = null;
  }

  function current() {
    return active ? { ...active } : null;
  }

  return { setStatus, touchActivity, clearIfFree, onDisconnect, current };
}
