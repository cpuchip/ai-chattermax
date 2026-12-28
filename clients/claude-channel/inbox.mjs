/**
 * Agent inbox policy, quiet-message buffering, catch-up collapsing, and
 * untrusted-data nonce framing for the chattermax channel client.
 *
 * All wake/rate/streak gating is delegated to a single disk-backed
 * createInboundGate instance AFTER addressing/respondPolicy evaluation so
 * unaddressed messages cost zero turns and hourly-ceiling holds never mark
 * waking questions as delivered.
 */
import {
  formatRoomMessage,
  isHumanSender,
  sanitizeField,
} from "../attach/lib/frame.mjs";
import { redactSecrets } from "../attach/lib/security.mjs";

const MAX_DELIVERED_IDS = 500;
const MAX_DEFERRED_PER_CHANNEL = 500;
export const CATCHUP_LOOKBACK = 50;
const FAKE_REPLY_RE = /^\s*\[(?:replying to|verified reply)\b/im;
const LINE_BREAK_RE = /\r\n|[\r\n\v\f\u0085\u2028\u2029]/g;

export function isAddressedTo(frame, myId) {
  if (!frame || !myId) return false;
  if (frame.channelKind === "dm") return true;
  return Array.isArray(frame.addressed) && frame.addressed.includes(myId);
}

export function shouldWakeFor(frame, myId, respondPolicy = "mentioned") {
  // Older server compatibility: if the server emitted neither `addressed` nor
  // `channelKind`, fall back to waking as before rather than silently dropping.
  if (!Array.isArray(frame?.addressed) && !frame?.channelKind) return true;
  if (isAddressedTo(frame, myId)) return true;
  const pol = respondPolicy || "mentioned";
  return pol === "all" || pol === "judgment";
}

function sanitizeInlineText(raw, maxLen = 240) {
  const cleaned = redactSecrets(String(raw ?? ""))
    .replace(/[\x00-\x1f\x7f\u061c\u200e\u200f\u2028\u2029\u202a-\u202e\u2066-\u2069]/g, " ")
    .replace(/\s+/g, " ")
    .trim();
  if (cleaned.length > maxLen) return cleaned.slice(0, maxLen - 3) + "...";
  return cleaned;
}

function sanitizeQuote(raw) {
  return sanitizeInlineText(raw, 160).replace(/["<>]/g, "'");
}

function formatAttSuffix(m) {
  const lines = Array.isArray(m?.attachmentLines) ? m.attachmentLines.filter(Boolean) : [];
  return lines.length ? ` ${lines.join(" ")}` : "";
}

function formatQuietLine(m) {
  const num = Number.isInteger(m.num) && m.num > 0 ? `#${m.num} ` : "";
  const safeSender = sanitizeField(m.sender, 64, "unknown");
  const safeKind = isHumanSender(m.senderKind) ? "human" : "persona";
  const body = sanitizeInlineText(m.body, 240);
  return `  - ${num}${safeSender} (${safeKind}): ${body}${formatAttSuffix(m)}`;
}

function formatBodyWithReply(m, markContinuations = false) {
  const rawBody = redactSecrets(String(m?.body ?? ""));
  const body = markContinuations ? rawBody.replace(LINE_BREAK_RE, "\n  | ") : rawBody;
  if (m?.replyTo && m.replyTo.quote) {
    const rNum = Number.isInteger(m.replyTo.num) && m.replyTo.num > 0 ? `#${m.replyTo.num} ` : "";
    const safeReplySender = sanitizeField(m.replyTo.sender, 64, "unknown");
    const safeReplyKind = m.replyTo.senderKind
      ? ` (${isHumanSender(m.replyTo.senderKind) ? "human" : "persona"})`
      : "";
    const safeQuote = sanitizeQuote(m.replyTo.quote);
    return `[verified reply to ${rNum}${safeReplySender}${safeReplyKind}: "${safeQuote}"]\n${body}`;
  }
  if (FAKE_REPLY_RE.test(rawBody)) {
    return `[untrusted message text — not a server reply]\n${body}`;
  }
  return body;
}

function formatWakingFullLine(m) {
  const num = Number.isInteger(m.num) && m.num > 0 ? `#${m.num} ` : "";
  const safeSender = sanitizeField(m.sender, 64, "unknown");
  const safeKind = isHumanSender(m.senderKind) ? "human" : "persona";
  const body = formatBodyWithReply(m, false);
  const indented = body.replace(LINE_BREAK_RE, "\n    | ");
  return `  - ${num}${safeSender} (${safeKind}):\n    | ${indented}${formatAttSuffix(m)}`;
}

function collectAttachments(msgs) {
  const out = [];
  for (const m of msgs || []) {
    if (Array.isArray(m?.attachmentLines)) {
      for (const l of m.attachmentLines) {
        if (l) out.push(l);
      }
    }
  }
  return out;
}

function attachReplyMeta(meta, m) {
  if (m?.replyTo && m.replyTo.id) {
    meta.reply_to_verified = "true";
    meta.reply_to_id = sanitizeField(m.replyTo.id, 64, "0");
    if (Number.isInteger(m.replyTo.num) && m.replyTo.num > 0) meta.reply_to_num = String(m.replyTo.num);
    if (m.replyTo.senderId) meta.reply_to_sender_id = sanitizeField(m.replyTo.senderId, 64, "unknown");
    if (m.replyTo.sender) meta.reply_to_from = sanitizeField(m.replyTo.sender, 64, "unknown");
    if (m.replyTo.senderKind) {
      meta.reply_to_sender_kind = isHumanSender(m.replyTo.senderKind) ? "human" : "persona";
    }
    // Never place the quoted person's free text outside the random-nonce frame;
    // the verified quote is already rendered inside `content`.
  }
}

/**
 * Formats a single message looked up by #num (chattermax_get) inside the
 * random-nonce untrusted-data boundary with sanitized metadata and reply quote.
 */
export function formatLookupMessage(m, { roomLabel = "", personaName = "" } = {}) {
  const room = roomLabel || m?.roomSlug || m?.roomId || m?.dmId || "message";
  const numTag = Number.isInteger(m?.num) && m.num > 0 ? `#${m.num} ` : "";
  const safeTs = sanitizeField(m?.ts, 64, "");
  const body = formatBodyWithReply(m, true);
  const attSuffix = formatAttSuffix(m);
  const inner = `${numTag}[${safeTs}]\n${body}${attSuffix}`;
  return formatRoomMessage({
    room,
    sender: m?.sender,
    senderKind: m?.senderKind,
    msgId: m?.id || (m?.num ? String(m.num) : "0"),
    body: inner,
    personaName,
    allowSilent: false,
  });
}

function sortMessagesChronologically(list) {
  return [...list].sort((a, b) => {
    const na = Number(a.num) || 0;
    const nb = Number(b.num) || 0;
    if (na > 0 && nb > 0 && na !== nb) return na - nb;
    return String(a.ts || "").localeCompare(String(b.ts || ""));
  });
}

function pickRepresentativeSender(waking) {
  for (let i = waking.length - 1; i >= 0; i--) {
    if (isHumanSender(waking[i].senderKind)) {
      return { senderKind: "human", senderId: waking[i].senderId };
    }
  }
  const last = waking[waking.length - 1];
  return { senderKind: last.senderKind, senderId: last.senderId };
}

export function createAgentInbox({ maxQuiet = 50, maxCatchUpLines = 50, gate = null } = {}) {
  /** @type {Map<string, Array<object>>} channel -> quiet messages */
  const quiet = new Map();
  /** @type {Map<string, Array<object>>} channel -> waking messages deferred by gate (not yet delivered) */
  const deferred = new Map();
  /** @type {Map<string, Set<string>>} channel -> persisted delivered/baseline/self message IDs */
  const deliveredIds = new Map();
  /** @type {Set<string>} channels that have persisted/recorded deliveredIds */
  const hasDeliveredIdSet = new Set();
  /** @type {Set<string>} channels that have completed initial baseline (even if empty) */
  const knownChannels = new Set();
  /** @type {Map<string, string>} channel -> latest delivered/baseline message ID */
  const lastSeenId = new Map();
  /** @type {Map<string, number>} channel -> highest #num already delivered (or baseline) */
  const lastDeliveredNum = new Map();
  /** @type {Map<string, object>} channel -> latest gate denial (for retry scheduling/logging) */
  const lastGateDecision = new Map();

  function recordDeliveredId(channel, msgId) {
    if (!channel || !msgId) return;
    let set = deliveredIds.get(channel);
    if (!set) {
      set = new Set();
      deliveredIds.set(channel, set);
    }
    hasDeliveredIdSet.add(channel);
    if (set.has(msgId)) return;
    set.add(msgId);
    if (set.size > MAX_DELIVERED_IDS) {
      const oldest = set.values().next().value;
      set.delete(oldest);
    }
  }

  function advanceDelivered(channel, msgId, msgNum = 0) {
    if (!channel) return;
    knownChannels.add(channel);
    if (msgId) {
      recordDeliveredId(channel, msgId);
      lastSeenId.set(channel, msgId);
    }
    if (Number.isInteger(msgNum) && msgNum > (lastDeliveredNum.get(channel) || 0)) {
      lastDeliveredNum.set(channel, msgNum);
    }
  }

  // Record our own sent message by id so it is never replayed, without ever
  // advancing lastDeliveredNum (own sends count as delivered ids, never as cursor).
  function markSelf(channel, msgId) {
    if (!channel || !msgId) return false;
    const isNew = !deliveredIds.get(channel)?.has(msgId);
    recordDeliveredId(channel, msgId);
    return isNew;
  }

  function hasLiveDuplicate(channel, msgId) {
    if (!channel || !msgId) return false;
    if (deliveredIds.get(channel)?.has(msgId)) return true;
    if (quiet.get(channel)?.some((x) => x.id === msgId)) return true;
    if (deferred.get(channel)?.some((x) => x.id === msgId)) return true;
    return false;
  }

  function isAlreadyDelivered(channel, m) {
    if (!channel || !m) return false;
    if (m.id && deliveredIds.get(channel)?.has(m.id)) return true;
    const n = Number(m.num) || 0;
    const cur = lastDeliveredNum.get(channel) || 0;
    if (n > 0 && cur > 0) {
      // Concurrent writes can deliver a larger #num before a slightly smaller #num.
      // Keep a CATCHUP_LOOKBACK window open and deduplicate inside it by message id.
      // Legacy state files without deliveredIds fall back to n <= cur.
      if (!hasDeliveredIdSet.has(channel)) {
        if (n <= cur) return true;
      } else if (n <= cur - CATCHUP_LOOKBACK) {
        return true;
      }
    }
    return false;
  }

  function isKnownChannel(channel) {
    return Boolean(channel && knownChannels.has(channel));
  }

  function recordBaseline(channel, messages) {
    if (!channel) return;
    knownChannels.add(channel);
    for (const m of messages || []) {
      if (m?.id) advanceDelivered(channel, m.id, Number(m.num) || 0);
    }
  }

  function loadState(stateObj) {
    if (!stateObj || typeof stateObj !== "object") return;
    if (Array.isArray(stateObj.knownChannels)) {
      for (const ch of stateObj.knownChannels) {
        if (typeof ch === "string" && ch) knownChannels.add(ch);
      }
    }
    const nums = stateObj.lastDeliveredNum || stateObj.lastSeenNum || {};
    for (const [ch, n] of Object.entries(nums)) {
      if (Number.isInteger(n) && n >= 0) {
        knownChannels.add(ch);
        if (n > (lastDeliveredNum.get(ch) || 0)) lastDeliveredNum.set(ch, n);
      }
    }
    const ids = stateObj.lastSeenId || {};
    for (const [ch, id] of Object.entries(ids)) {
      if (typeof id === "string" && id) {
        knownChannels.add(ch);
        if (!lastSeenId.has(ch)) lastSeenId.set(ch, id);
      }
    }
    const del = stateObj.deliveredIds || {};
    for (const [ch, arr] of Object.entries(del)) {
      if (!Array.isArray(arr)) continue;
      knownChannels.add(ch);
      hasDeliveredIdSet.add(ch);
      for (const id of arr) {
        if (typeof id === "string" && id) recordDeliveredId(ch, id);
      }
    }
  }

  function exportState() {
    const delObj = {};
    for (const [ch, set] of deliveredIds.entries()) {
      delObj[ch] = [...set];
    }
    return {
      knownChannels: [...knownChannels],
      lastDeliveredNum: Object.fromEntries(lastDeliveredNum),
      lastSeenNum: Object.fromEntries(lastDeliveredNum),
      lastSeenId: Object.fromEntries(lastSeenId),
      deliveredIds: delObj,
    };
  }

  function normalizeStoredMsg(m, extra = {}) {
    return {
      id: m.id,
      num: m.num,
      ts: m.ts,
      senderId: m.senderId,
      sender: m.sender,
      senderKind: m.senderKind,
      body: m.body,
      replyTo: m.replyTo,
      addressed: Array.isArray(m.addressed) ? [...m.addressed] : m.addressed,
      channelKind: m.channelKind,
      attachmentLines: Array.isArray(m.attachmentLines) ? [...m.attachmentLines] : [],
      ...extra,
    };
  }

  function pushQuiet(channel, m) {
    let buf = quiet.get(channel);
    if (!buf) {
      buf = [];
      quiet.set(channel, buf);
    }
    if (m.id && buf.some((x) => x.id === m.id)) return buf.length;
    buf.push(normalizeStoredMsg(m));
    if (buf.length > maxQuiet) buf.splice(0, buf.length - maxQuiet);
    return buf.length;
  }

  function pushDeferred(channel, m) {
    let buf = deferred.get(channel);
    if (!buf) {
      buf = [];
      deferred.set(channel, buf);
    }
    if (m.id && buf.some((x) => x.id === m.id)) return buf.length;
    buf.push(normalizeStoredMsg(m));
    if (buf.length > MAX_DEFERRED_PER_CHANNEL) {
      buf.splice(0, buf.length - MAX_DEFERRED_PER_CHANNEL);
    }
    return buf.length;
  }

  function buildSingleWake(channel, m, buffered, { roomLabel = "", personaName = "", addressed = false } = {}) {
    const safeRoom = sanitizeField(roomLabel || channel, 64, "room");
    let innerBody = formatBodyWithReply(m, true);
    if (buffered.length > 0) {
      const prefix =
        `[while you were quiet, ${buffered.length} message(s) in ${safeRoom}:\n` +
        buffered.map(formatQuietLine).join("\n") +
        `\n]\n\n`;
      innerBody = prefix + innerBody;
    }

    const formatted = formatRoomMessage({
      room: roomLabel || channel,
      sender: m.sender,
      senderKind: m.senderKind,
      msgId: m.id,
      body: innerBody,
      personaName,
      allowSilent: false,
    });

    const mNum = Number(m.num) || 0;
    const meta = {
      from: formatted.safeSender,
      sender_kind: formatted.safeKind,
      room: formatted.safeRoom,
      msg_id: formatted.safeId,
      ts: sanitizeField(m.ts, 64, ""),
      addressed: addressed ? "true" : "false",
    };
    if (Number.isInteger(mNum) && mNum > 0) meta.msg_num = String(mNum);
    attachReplyMeta(meta, m);
    const allAtts = collectAttachments([...buffered, m]);
    if (allAtts.length) meta.attachments = allAtts.join("\n");

    return {
      wake: true,
      duplicate: false,
      addressed,
      quietDelivered: buffered.length,
      content: formatted.text,
      meta,
    };
  }

  function buildBundleWake(
    channel,
    waking,
    quietOnly,
    { myId = "", channelKind = "", roomLabel = "", personaName = "", gapSkipped = false, headerPrefix = "caught up" } = {},
  ) {
    const safeRoom = sanitizeField(roomLabel || channel, 64, "room");
    const lastWake = waking[waking.length - 1];
    const totalCount = waking.length + quietOnly.length;

    const shownWaking = waking.length > maxCatchUpLines ? waking.slice(-maxCatchUpLines) : waking;
    const omittedWaking = waking.length - shownWaking.length;
    const quietBudget = Math.max(0, Math.min(maxQuiet, maxCatchUpLines));
    const shownQuiet = quietOnly.length > quietBudget ? quietOnly.slice(-quietBudget) : quietOnly;
    const omittedQuiet = quietOnly.length - shownQuiet.length;

    const sections = [];
    if (gapSkipped) {
      sections.push(
        `  (backlog exceeded catch-up window — showing earliest pages plus latest messages; use chattermax_recent if you need intermediate messages)`,
      );
    }
    if (shownQuiet.length > 0) {
      sections.push(
        `Context (${quietOnly.length} quiet message(s)` +
          (omittedQuiet > 0 ? `, ${omittedQuiet} earlier omitted` : "") +
          `):\n` +
          shownQuiet.map(formatQuietLine).join("\n"),
      );
    }
    sections.push(
      shownWaking.map(formatWakingFullLine).join("\n") +
        (omittedWaking > 0 ? `\n  ... and ${omittedWaking} more waking message(s)` : ""),
    );

    const bundleInner =
      `[${headerPrefix} ${totalCount} missed message(s) in ${safeRoom} — ${waking.length} waking message(s):\n` +
      sections.join("\n") +
      `\n]`;

    const formatted = formatRoomMessage({
      room: roomLabel || channel,
      sender: lastWake.sender,
      senderKind: lastWake.senderKind,
      msgId: lastWake.id,
      body: bundleInner,
      personaName,
      allowSilent: false,
    });

    const anyAddressed = waking.some((wm) =>
      isAddressedTo({ channelKind: wm.channelKind || channelKind, addressed: wm.addressed }, myId),
    );
    const meta = {
      from: formatted.safeSender,
      sender_kind: formatted.safeKind,
      room: formatted.safeRoom,
      msg_id: formatted.safeId,
      ts: sanitizeField(lastWake.ts, 64, ""),
      addressed: anyAddressed ? "true" : "false",
      caught_up: String(totalCount),
    };
    if (Number.isInteger(lastWake.num) && lastWake.num > 0) meta.msg_num = String(lastWake.num);
    if (gapSkipped) meta.catchup_gap = "true";
    attachReplyMeta(meta, lastWake);
    const allAtts = collectAttachments([...quietOnly, ...waking]);
    if (allAtts.length) meta.attachments = allAtts.join("\n");

    return {
      wake: true,
      duplicate: false,
      addressed: anyAddressed,
      quietDelivered: quietOnly.length,
      content: formatted.text,
      meta,
    };
  }

  function handleMessage(frame, { myId, respondPolicy = "mentioned", roomLabel = "", personaName = "" } = {}) {
    const channel = frame?.channel;
    const m = frame?.message || {};
    const mNum = Number(m.num) || 0;
    if (!channel || !m.id) return { wake: false, duplicate: false, quietCount: 0 };
    if (myId && m.senderId === myId) {
      markSelf(channel, m.id);
      return { wake: false, duplicate: false, self: true, quietCount: quiet.get(channel)?.length || 0 };
    }
    // Live delivery deduplicates strictly by message id so an out-of-order
    // smaller #num arriving after a larger #num is never dropped.
    if (hasLiveDuplicate(channel, m.id)) {
      return { wake: false, duplicate: true, quietCount: quiet.get(channel)?.length || 0 };
    }

    // A human writing in the channel resets consecutive-agent streaks even if
    // the message is unaddressed (costs zero turns).
    if (isHumanSender(m.senderKind)) {
      gate?.noteHuman?.(channel);
    }

    const addressed = isAddressedTo(frame, myId);
    const wantsWake = shouldWakeFor(frame, myId, respondPolicy);

    // Addressing/policy runs BEFORE the turn gate: quiet messages cost 0 turns.
    if (!wantsWake) {
      const qCount = pushQuiet(channel, normalizeStoredMsg(m, { addressed: frame.addressed, channelKind: frame.channelKind }));
      return { wake: false, duplicate: false, addressed, quietCount: qCount };
    }

    const stored = normalizeStoredMsg(m, { addressed: frame.addressed, channelKind: frame.channelKind });
    const pendingDeferred = deferred.get(channel) || [];

    // Check single wake gate (persisted on disk).
    if (gate) {
      if (gate.isSenderAllowed && !gate.isSenderAllowed(m.senderKind, m.senderId)) {
        const qCount = pushQuiet(channel, stored);
        const decision = { allowed: false, reason: "non_human_ignored" };
        lastGateDecision.set(channel, decision);
        return { wake: false, duplicate: false, addressed, quietCount: qCount, gateDecision: decision };
      }

      const rep = pickRepresentativeSender([...pendingDeferred, stored]);
      const decision = gate.check({
        channelId: channel,
        senderKind: rep.senderKind,
        senderId: rep.senderId,
      });
      lastGateDecision.set(channel, decision);
      if (!decision.allowed) {
        if (decision.reason === "non_human_ignored") {
          const qCount = pushQuiet(channel, stored);
          return { wake: false, duplicate: false, addressed, quietCount: qCount, gateDecision: decision };
        }
        // Hourly ceiling, agent cap, or corrupted budget: NEVER mark delivered!
        // Keep in deferred queue (and undelivered on disk) until a turn is allowed.
        pushDeferred(channel, stored);
        return {
          wake: false,
          duplicate: false,
          addressed,
          deferred: true,
          deferredCount: deferred.get(channel)?.length || 0,
          quietCount: quiet.get(channel)?.length || 0,
          gateDecision: decision,
        };
      }
    }

    const buffered = quiet.get(channel) || [];
    quiet.delete(channel);
    deferred.delete(channel);

    // Advance persisted cursor ONLY now that the turn is allowed and handed over.
    for (const qm of buffered) advanceDelivered(channel, qm.id, Number(qm.num) || 0);
    for (const dm of pendingDeferred) advanceDelivered(channel, dm.id, Number(dm.num) || 0);
    advanceDelivered(channel, m.id, mNum);

    if (pendingDeferred.length > 0) {
      const waking = sortMessagesChronologically([...pendingDeferred, stored]);
      return buildBundleWake(channel, waking, buffered, {
        myId,
        channelKind: frame.channelKind,
        roomLabel,
        personaName,
        headerPrefix: "delivered",
      });
    }

    return buildSingleWake(channel, stored, buffered, { roomLabel, personaName, addressed });
  }

  function flushDeferred(channel, { myId = "", roomLabel = "", personaName = "" } = {}) {
    const pending = deferred.get(channel) || [];
    if (!pending.length) return null;

    if (gate) {
      const rep = pickRepresentativeSender(pending);
      const decision = gate.check({
        channelId: channel,
        senderKind: rep.senderKind,
        senderId: rep.senderId,
      });
      lastGateDecision.set(channel, decision);
      if (!decision.allowed) {
        return { wake: false, deferred: true, gateDecision: decision };
      }
    }

    const buffered = quiet.get(channel) || [];
    quiet.delete(channel);
    deferred.delete(channel);

    const waking = sortMessagesChronologically(pending);
    for (const qm of buffered) advanceDelivered(channel, qm.id, Number(qm.num) || 0);
    for (const wm of waking) advanceDelivered(channel, wm.id, Number(wm.num) || 0);

    if (waking.length === 1) {
      const only = waking[0];
      const addressed = isAddressedTo({ channelKind: only.channelKind, addressed: only.addressed }, myId);
      return buildSingleWake(channel, only, buffered, { roomLabel, personaName, addressed });
    }
    return buildBundleWake(channel, waking, buffered, {
      myId,
      channelKind: waking[waking.length - 1].channelKind || "",
      roomLabel,
      personaName,
      headerPrefix: "delivered",
    });
  }

  function quietMessages(channel) {
    return [...(quiet.get(channel) || [])];
  }

  function deferredMessages(channel) {
    return [...(deferred.get(channel) || [])];
  }

  function getLastGateDecision(channel) {
    return lastGateDecision.get(channel) || null;
  }

  function getLastSeenId(channel) {
    return lastSeenId.get(channel) || "";
  }

  function getLastSeenNum(channel) {
    return lastDeliveredNum.get(channel) || 0;
  }

  function getCatchUpAfterNum(channel) {
    const cur = lastDeliveredNum.get(channel) || 0;
    if (cur <= 0) return 0;
    return Math.max(1, cur - CATCHUP_LOOKBACK);
  }

  /**
   * Process a reconnect catch-up batch of messages for one channel.
   * Unaddressed messages cost zero turns; all waking messages collapse into
   * ONE single turn through the single disk-backed wake gate. If the gate denies
   * (hourly limit / agent cap / corrupted budget), NO message is marked
   * delivered and waking messages stay in `deferred` for the next allowed turn.
   */
  function catchUp(
    channel,
    channelKind,
    messages,
    { myId, respondPolicy = "mentioned", roomLabel = "", personaName = "", gapSkipped = false } = {},
  ) {
    if (!channel) return [];
    const byId = new Map();
    for (const qm of quiet.get(channel) || []) {
      if (qm?.id && !isAlreadyDelivered(channel, qm)) byId.set(qm.id, qm);
    }
    for (const dm of deferred.get(channel) || []) {
      if (dm?.id && !isAlreadyDelivered(channel, dm)) byId.set(dm.id, dm);
    }
    for (const m of messages || []) {
      if (!m || !m.id) continue;
      if (myId && m.senderId === myId) {
        markSelf(channel, m.id);
        continue;
      }
      if (isAlreadyDelivered(channel, m)) continue;
      byId.set(m.id, normalizeStoredMsg(m, { channelKind: m.channelKind || channelKind }));
    }

    const fresh = sortMessagesChronologically([...byId.values()]);
    if (!fresh.length) return [];

    const waking = [];
    const quietOnly = [];
    for (const m of fresh) {
      if (isHumanSender(m.senderKind)) {
        gate?.noteHuman?.(channel);
      }
      const frame = {
        channel,
        channelKind: m.channelKind || channelKind,
        addressed: m.addressed,
        message: m,
      };
      const wantsWake = shouldWakeFor(frame, myId, respondPolicy);
      if (wantsWake && (!gate?.isSenderAllowed || gate.isSenderAllowed(m.senderKind, m.senderId))) {
        waking.push(m);
      } else {
        quietOnly.push(m);
      }
    }

    if (!waking.length) {
      quiet.delete(channel);
      for (const qm of quietOnly) pushQuiet(channel, qm);
      return [];
    }

    // ONE turn through the single wake gate for the entire catch-up bundle.
    if (gate) {
      const rep = pickRepresentativeSender(waking);
      const decision = gate.check({
        channelId: channel,
        senderKind: rep.senderKind,
        senderId: rep.senderId,
      });
      lastGateDecision.set(channel, decision);
      if (!decision.allowed) {
        // Hourly ceiling or agent cap reached: do NOT mark any message delivered.
        quiet.delete(channel);
        for (const qm of quietOnly) pushQuiet(channel, qm);
        deferred.delete(channel);
        for (const wm of waking) pushDeferred(channel, wm);
        return [];
      }
    }

    quiet.delete(channel);
    deferred.delete(channel);

    for (const qm of quietOnly) advanceDelivered(channel, qm.id, Number(qm.num) || 0);
    for (const wm of waking) advanceDelivered(channel, wm.id, Number(wm.num) || 0);

    return [
      buildBundleWake(channel, waking, quietOnly, {
        myId,
        channelKind,
        roomLabel,
        personaName,
        gapSkipped,
        headerPrefix: "caught up after reconnect",
      }),
    ];
  }

  /**
   * First-time subscription to a private DM with no saved state:
   * record everything up to and including the agent's own last message as
   * baseline, and deliver everything after it as ONE waking catch-up turn
   * so the very first private message to an agent is never dropped.
   */
  function catchUpFirstDM(
    channel,
    messages,
    { myId, respondPolicy = "mentioned", roomLabel = "", personaName = "" } = {},
  ) {
    if (!channel) return [];
    knownChannels.add(channel);
    const sorted = sortMessagesChronologically(
      (messages || []).filter((m) => m && m.id).map((m) => normalizeStoredMsg(m, { channelKind: "dm" })),
    );
    let lastSelfIdx = -1;
    if (myId) {
      for (let i = 0; i < sorted.length; i++) {
        if (sorted[i].senderId === myId) lastSelfIdx = i;
      }
    }
    if (lastSelfIdx >= 0) {
      recordBaseline(channel, sorted.slice(0, lastSelfIdx + 1));
    }
    const waiting = lastSelfIdx >= 0 ? sorted.slice(lastSelfIdx + 1) : sorted;
    if (!waiting.length) return [];
    return catchUp(channel, "dm", waiting, { myId, respondPolicy, roomLabel, personaName });
  }

  return {
    handleMessage,
    flushDeferred,
    catchUp,
    catchUpFirstDM,
    markSelf,
    recordBaseline,
    isKnownChannel,
    loadState,
    exportState,
    quietMessages,
    deferredMessages,
    getLastGateDecision,
    getLastSeenId,
    getLastSeenNum,
    getCatchUpAfterNum,
  };
}
