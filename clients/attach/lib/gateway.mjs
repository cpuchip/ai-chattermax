/**
 * Chattermax HTTP + WebSocket gateway client (zero external dependencies, Node 22+).
 * Enforces HTTPS (except loopback), refuses redirects, redacts secrets from errors,
 * splits long replies by exact UTF-8 JSON frame byte size, retries unconfirmed sends
 * once after reconnect, polls room grants, and reconnects with backoff.
 */
import { DEFAULT_MAX_FRAME_BYTES, splitMessageForGateway } from "./frame.mjs";
import { redactSecrets, safeFetch, validateKeyFormat, validateServerUrl } from "./security.mjs";

export class AuthRefusedError extends Error {
  constructor(message, status = 0) {
    super(redactSecrets(message));
    this.name = "AuthRefusedError";
    this.status = status;
  }
}

/**
 * Fetches persona metadata and granted rooms using Authorization: Bearer <key>.
 * Never follows redirects. Aborts after timeoutMs (default 15 s) so callers never hang.
 */
export async function discoverRooms({ baseUrl, key, timeoutMs = 15_000 }) {
  const { baseUrl: cleanBase } = validateServerUrl(baseUrl);
  const cleanKey = validateKeyFormat(key);
  const fetchOptions = {
    headers: { Authorization: `Bearer ${cleanKey}` },
  };
  if (Number.isFinite(timeoutMs) && timeoutMs > 0) {
    fetchOptions.signal = AbortSignal.timeout(timeoutMs);
  }
  const res = await safeFetch(`${cleanBase}/api/persona/rooms`, fetchOptions);
  if (res.status === 401 || res.status === 403) {
    throw new AuthRefusedError(`server rejected persona key (HTTP ${res.status})`, res.status);
  }
  if (!res.ok) {
    const body = redactSecrets((await res.text()).slice(0, 200));
    throw new Error(`persona/rooms HTTP ${res.status}: ${body}`);
  }
  const data = await res.json();
  return {
    persona: data.persona || {},
    rooms: Array.isArray(data.rooms) ? data.rooms : [],
    alreadyConnected: Boolean(data.alreadyConnected),
  };
}

export function openGatewaySocket(wsUrl, cleanKey, WS = WebSocket) {
  try {
    return new WS(`${wsUrl}/gateway`, {
      headers: { Authorization: `Bearer ${cleanKey}` },
    });
  } catch (err) {
    throw new Error(
      `This Node.js runtime cannot send Authorization headers on WebSocket connections (${redactSecrets(err?.message || "unsupported")}). Upgrade to Node.js 22 or newer so your persona key never appears in a URL.`,
    );
  }
}

/**
 * Verifies a persona key end-to-end: discovers rooms over HTTP and receives a
 * "ready" frame on the WebSocket gateway, then disconnects cleanly.
 */
export async function probeConnection({ baseUrl, key, timeoutMs = 15_000 }) {
  const { baseUrl: cleanBase, wsUrl } = validateServerUrl(baseUrl);
  const cleanKey = validateKeyFormat(key);
  const { persona, rooms, alreadyConnected } = await discoverRooms({
    baseUrl: cleanBase,
    key: cleanKey,
    timeoutMs,
  });

  const session = await new Promise((resolve, reject) => {
    let settled = false;
    const timer = setTimeout(() => {
      if (settled) return;
      settled = true;
      try { ws.close(); } catch {}
      reject(new Error(`gateway did not send ready frame within ${timeoutMs} ms`));
    }, timeoutMs);

    const ws = openGatewaySocket(wsUrl, cleanKey);
    ws.onmessage = (ev) => {
      let f;
      try { f = JSON.parse(ev.data); } catch { return; }
      if (f.type === "ready" && f.session) {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        try { ws.close(); } catch {}
        resolve(f.session);
      }
    };
    ws.onerror = () => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      reject(new Error("gateway WebSocket connection failed"));
    };
    ws.onclose = (ev) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      reject(new Error(`gateway closed before ready (code ${ev.code})`));
    };
  });

  return { persona, rooms, session, alreadyConnected };
}

/**
 * Long-lived multiplexed WebSocket client for persona hosts.
 */
export function createGatewayClient({
  baseUrl,
  key,
  discoverMs = 30_000,
  echoWaitMs = 5_000,
  maxFrameBytes = DEFAULT_MAX_FRAME_BYTES,
  onReady = () => {},
  onMessage = () => {},
  onRoomsChanged = () => {},
  onAuthRefused = () => {},
  onError = () => {},
  log = () => {},
}) {
  const { baseUrl: cleanBase, wsUrl } = validateServerUrl(baseUrl);
  const cleanKey = validateKeyFormat(key);

  let ws = null;
  let me = null;
  let stopped = false;
  let backoff = 500;
  let authFailures = 0;
  const rooms = new Map(); // roomId -> { id, slug, name }
  const subscribed = new Set();
  const unsubscribedAt = new Map(); // roomId -> monotonic seq of last server unsubscribed frame
  let unsubscribeSeq = 0;
  const pendingEcho = [];
  const REFUSED_PEOPLE_ONLY = Symbol("people_only");
  // Unconfirmed or disconnected sends queued for at most one retry after reconnect.
  const retryAfterReconnect = [];
  const MAX_RETRY_QUEUE = 20;

  function subscribeAll() {
    const ids = [...rooms.keys()].filter((id) => !subscribed.has(id));
    if (!ids.length || !ws || ws.readyState !== WebSocket.OPEN) return;
    ws.send(JSON.stringify({ type: "subscribe", channels: ids }));
    for (const id of ids) subscribed.add(id);
  }

  async function refreshRooms() {
    const seqBefore = unsubscribeSeq;
    const { persona, rooms: list } = await discoverRooms({ baseUrl: cleanBase, key: cleanKey });
    let changed = false;
    const seen = new Set();
    for (const r of list) {
      if ((unsubscribedAt.get(r.id) || 0) > seqBefore) continue;
      seen.add(r.id);
      if (!rooms.has(r.id)) changed = true;
      rooms.set(r.id, r);
    }
    for (const id of [...rooms.keys()]) {
      if (!seen.has(id)) {
        rooms.delete(id);
        subscribed.delete(id);
        changed = true;
      }
    }
    if (changed) onRoomsChanged([...rooms.values()], persona);
    return { persona, rooms: [...rooms.values()] };
  }

  function sendTyping(channelId) {
    if (!ws || ws.readyState !== WebSocket.OPEN) return;
    try {
      ws.send(JSON.stringify({ type: "typing", channel: channelId }));
    } catch {}
  }

  function queueRetry(channelId, body) {
    if (retryAfterReconnect.length >= MAX_RETRY_QUEUE) {
      retryAfterReconnect.shift();
    }
    retryAfterReconnect.push({ channelId, body });
  }

  function sendOneChunk(channelId, body, { allowRetry = true } = {}) {
    if (!ws || ws.readyState !== WebSocket.OPEN) {
      if (allowRetry) {
        log(`gateway disconnected while sending to ${channelId}; queued for one retry on reconnect`);
        queueRetry(channelId, body);
      } else {
        log(`gateway still disconnected on retry to ${channelId}; dropping chunk`);
      }
      return Promise.resolve(null);
    }
    return new Promise((resolve) => {
      const timer = setTimeout(() => {
        const idx = pendingEcho.findIndex((p) => p.channel === channelId && p.body === body);
        if (idx >= 0) pendingEcho.splice(idx, 1);
        if (allowRetry) {
          log(`no echo within ${echoWaitMs} ms for message to ${channelId}; queued for one retry on reconnect`);
          queueRetry(channelId, body);
        } else {
          log(`no echo on retry for message to ${channelId}; giving up`);
        }
        resolve(null);
      }, echoWaitMs);
      pendingEcho.push({
        channel: channelId,
        body,
        resolve: (m) => {
          clearTimeout(timer);
          resolve(m);
        },
      });
      try {
        ws.send(JSON.stringify({ type: "message", channel: channelId, body, echo: true }));
      } catch (err) {
        clearTimeout(timer);
        const idx = pendingEcho.findIndex((p) => p.channel === channelId && p.body === body);
        if (idx >= 0) pendingEcho.splice(idx, 1);
        log(`websocket send error: ${redactSecrets(err.message)}`);
        if (allowRetry) queueRetry(channelId, body);
        resolve(null);
      }
    });
  }

  async function sendMessage(channelId, rawBody) {
    const safeBody = redactSecrets(String(rawBody ?? "")).trim();
    if (!safeBody) return [];
    const chunks = splitMessageForGateway(channelId, safeBody, maxFrameBytes);
    const echoes = [];
    for (const chunk of chunks) {
      const m = await sendOneChunk(channelId, chunk, { allowRetry: true });
      if (m === REFUSED_PEOPLE_ONLY) {
        echoes.push(null);
        break;
      }
      echoes.push(m);
    }
    return echoes;
  }

  async function flushRetryQueue() {
    if (!retryAfterReconnect.length) return;
    const pending = retryAfterReconnect.splice(0, retryAfterReconnect.length);
    for (const item of pending) {
      if (stopped || !ws || ws.readyState !== WebSocket.OPEN) break;
      await sendOneChunk(item.channelId, item.body, { allowRetry: false });
    }
  }

  function handleFrame(f) {
    if (!f || typeof f !== "object") return;
    if (f.type === "ready") {
      me = f.session;
      authFailures = 0;
      log(`connected as ${me?.name || "persona"} (${rooms.size} room(s))`);
      subscribeAll();
      onReady(me, [...rooms.values()]);
      flushRetryQueue().catch(() => {});
      return;
    }
    if (f.type === "unsubscribed" && f.channel) {
      unsubscribeSeq += 1;
      unsubscribedAt.set(f.channel, unsubscribeSeq);
      rooms.delete(f.channel);
      subscribed.delete(f.channel);
      log(`unsubscribed from ${f.channel} by server`);
      return;
    }
    if (f.type === "error") {
      const msg = redactSecrets(String(f.message || ""));
      const isFinalRefusal =
        f.code === "people_only" ||
        f.code === "read_only" ||
        f.code === "react_only" ||
        msg === "only people write in this room" ||
        msg === "this agent can only read in this room" ||
        msg === "this agent can only react in this room";
      if (isFinalRefusal) {
        const ch = typeof f.channel === "string" ? f.channel : "";
        if (ch) {
          for (let i = retryAfterReconnect.length - 1; i >= 0; i--) {
            if (retryAfterReconnect[i].channelId === ch) retryAfterReconnect.splice(i, 1);
          }
          const idx = pendingEcho.findIndex((p) => p.channel === ch);
          if (idx >= 0) pendingEcho.splice(idx, 1)[0].resolve(REFUSED_PEOPLE_ONLY);
        } else if (pendingEcho.length > 0) {
          pendingEcho.shift().resolve(REFUSED_PEOPLE_ONLY);
        }
        log(`message refused${ch ? ` in ${ch}` : ""}: ${msg || "only people write in this room"}`);
      } else if (msg) {
        log(`gateway error: ${msg}`);
      }
      onError(f);
      return;
    }
    if (f.type === "message") {
      const m = f.message || {};
      if (me && m.senderId === me.id) {
        const idx = pendingEcho.findIndex((p) => p.channel === f.channel && p.body === m.body);
        if (idx >= 0) pendingEcho.splice(idx, 1)[0].resolve(m);
        return;
      }
      const room = rooms.get(f.channel) || { id: f.channel, slug: f.channel, name: f.channel };
      onMessage({ channel: f.channel, room, message: m, me });
    }
    // history frames never wake the host
  }

  function dial() {
    return new Promise((resolve, reject) => {
      const sock = openGatewaySocket(wsUrl, cleanKey);
      sock.onopen = () => resolve(sock);
      sock.onerror = () => reject(new Error("gateway WebSocket dial failed"));
    });
  }

  async function loop() {
    while (!stopped) {
      let poll = null;
      try {
        await refreshRooms();
        ws = await dial();
        backoff = 500;
        const closed = new Promise((resolve) => {
          ws.onclose = resolve;
          ws.onerror = resolve;
        });
        ws.onmessage = (ev) => {
          let f;
          try { f = JSON.parse(ev.data); } catch { return; }
          try { handleFrame(f); } catch (err) { log(`frame handler error: ${redactSecrets(err.message)}`); }
        };
        poll = setInterval(async () => {
          try {
            await refreshRooms();
            subscribeAll();
          } catch (err) {
            if (err instanceof AuthRefusedError) {
              try { ws?.close(); } catch {}
            }
          }
        }, discoverMs);
        poll.unref();
        await closed;
        clearInterval(poll);
        poll = null;
        subscribed.clear();
        unsubscribedAt.clear();
        if (stopped) break;
        throw new Error("gateway connection closed");
      } catch (err) {
        if (poll) clearInterval(poll);
        if (stopped) break;
        if (err instanceof AuthRefusedError) {
          authFailures++;
          log(`${redactSecrets(err.message)} (${authFailures}/3)`);
          if (authFailures >= 3) {
            stopped = true;
            onAuthRefused(err);
            return;
          }
        } else {
          log(`${redactSecrets(err.message)}; retrying in ${backoff} ms`);
        }
        await new Promise((r) => setTimeout(r, backoff));
        backoff = Math.min(backoff * 2, 15_000);
      }
    }
  }

  function start() {
    stopped = false;
    loop();
  }

  function stop() {
    stopped = true;
    try { ws?.close(); } catch {}
    ws = null;
  }

  return {
    start,
    stop,
    sendMessage,
    sendTyping,
    refreshRooms,
    get me() { return me; },
    get rooms() { return [...rooms.values()]; },
  };
}
