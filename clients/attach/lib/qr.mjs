/**
 * Minimal zero-dependency QR Code encoder (ISO/IEC 18004, Byte mode, ECC Level L,
 * Versions 1..6, up to 134 UTF-8 bytes) with compact Unicode half-block rendering
 * for terminals.
 */

// GF(256) with primitive polynomial 0x11d (x^8 + x^4 + x^3 + x^2 + 1).
const GF_EXP = new Uint8Array(512);
const GF_LOG = new Uint8Array(256);
(() => {
  let x = 1;
  for (let i = 0; i < 255; i++) {
    GF_EXP[i] = x;
    GF_LOG[x] = i;
    x <<= 1;
    if (x & 0x100) x ^= 0x11d;
  }
  for (let i = 255; i < 512; i++) GF_EXP[i] = GF_EXP[i - 255];
})();

function gfMul(a, b) {
  if (a === 0 || b === 0) return 0;
  return GF_EXP[GF_LOG[a] + GF_LOG[b]];
}

function rsGeneratorPoly(ecLen) {
  let poly = [1];
  for (let i = 0; i < ecLen; i++) {
    const next = new Array(poly.length + 1).fill(0);
    const factor = GF_EXP[i];
    for (let j = 0; j < poly.length; j++) {
      next[j] ^= poly[j];
      next[j + 1] ^= gfMul(poly[j], factor);
    }
    poly = next;
  }
  return poly;
}

export function rsComputeRemainder(data, ecLen) {
  const gen = rsGeneratorPoly(ecLen);
  const rem = new Uint8Array(ecLen);
  for (const byte of data) {
    const factor = byte ^ rem[0];
    for (let i = 0; i < ecLen - 1; i++) rem[i] = rem[i + 1];
    rem[ecLen - 1] = 0;
    if (factor !== 0) {
      for (let i = 0; i < ecLen; i++) {
        rem[i] ^= gfMul(gen[i + 1], factor);
      }
    }
  }
  return rem;
}

// Level L specs for Versions 1..6 (byte mode max payload = totalData - 2).
const VERSION_SPECS = [
  null,
  { ver: 1, size: 21, totalData: 19, ecPerBlock: 7, blocks: 1, align: [] },
  { ver: 2, size: 25, totalData: 34, ecPerBlock: 10, blocks: 1, align: [6, 18] },
  { ver: 3, size: 29, totalData: 55, ecPerBlock: 15, blocks: 1, align: [6, 22] },
  { ver: 4, size: 33, totalData: 80, ecPerBlock: 20, blocks: 1, align: [6, 26] },
  { ver: 5, size: 37, totalData: 108, ecPerBlock: 26, blocks: 1, align: [6, 30] },
  { ver: 6, size: 41, totalData: 136, ecPerBlock: 18, blocks: 2, align: [6, 34] },
];

function pickVersion(byteLen) {
  for (let v = 1; v < VERSION_SPECS.length; v++) {
    // Byte mode header: 4-bit mode (0100) + 8-bit length + 8*byteLen + up to 4-bit terminator.
    const neededBytes = Math.ceil((4 + 8 + byteLen * 8) / 8);
    if (neededBytes <= VERSION_SPECS[v].totalData) return VERSION_SPECS[v];
  }
  throw new Error(`QR payload too long (${byteLen} bytes; max 134)`);
}

function encodeCodewords(bytes, spec) {
  const bits = [];
  const pushBits = (val, len) => {
    for (let i = len - 1; i >= 0; i--) bits.push((val >>> i) & 1);
  };
  // Mode indicator 0100 (Byte), 8-bit character count (valid for V1..V9).
  pushBits(0b0100, 4);
  pushBits(bytes.length, 8);
  for (const b of bytes) pushBits(b, 8);

  const capBits = spec.totalData * 8;
  const term = Math.min(4, capBits - bits.length);
  pushBits(0, term);
  while (bits.length % 8 !== 0) bits.push(0);

  const data = [];
  for (let i = 0; i < bits.length; i += 8) {
    let v = 0;
    for (let j = 0; j < 8; j++) v = (v << 1) | bits[i + j];
    data.push(v);
  }
  const pads = [0xec, 0x11];
  let p = 0;
  while (data.length < spec.totalData) {
    data.push(pads[p++ & 1]);
  }

  // Split into equal blocks (all V1..V6 Level L blocks are equal-sized).
  const blockDataLen = spec.totalData / spec.blocks;
  const dataBlocks = [];
  const ecBlocks = [];
  for (let b = 0; b < spec.blocks; b++) {
    const slice = data.slice(b * blockDataLen, (b + 1) * blockDataLen);
    dataBlocks.push(slice);
    ecBlocks.push(rsComputeRemainder(slice, spec.ecPerBlock));
  }

  const out = [];
  for (let i = 0; i < blockDataLen; i++) {
    for (let b = 0; b < spec.blocks; b++) out.push(dataBlocks[b][i]);
  }
  for (let i = 0; i < spec.ecPerBlock; i++) {
    for (let b = 0; b < spec.blocks; b++) out.push(ecBlocks[b][i]);
  }
  return out;
}

// BCH(15, 5) format bits for Level L (01) + 3-bit mask, masked with 0x5412.
function formatBitsLevelL(mask) {
  const data = (0b01 << 3) | (mask & 0b111);
  let rem = data << 10;
  const poly = 0x537;
  for (let i = 14; i >= 10; i--) {
    if ((rem >>> i) & 1) rem ^= poly << (i - 10);
  }
  return ((data << 10) | rem) ^ 0x5412;
}

function buildBaseMatrix(spec) {
  const n = spec.size;
  const mod = Array.from({ length: n }, () => new Uint8Array(n));
  const func = Array.from({ length: n }, () => new Uint8Array(n));

  const setFunc = (r, c, dark) => {
    if (r < 0 || c < 0 || r >= n || c >= n) return;
    mod[r][c] = dark ? 1 : 0;
    func[r][c] = 1;
  };

  // Finder patterns + 1-module white separator.
  const drawFinder = (r0, c0) => {
    for (let dr = -1; dr <= 7; dr++) {
      for (let dc = -1; dc <= 7; dc++) {
        const r = r0 + dr;
        const c = c0 + dc;
        if (r < 0 || c < 0 || r >= n || c >= n) continue;
        const inOuter = dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6;
        const onBorder = dr === 0 || dr === 6 || dc === 0 || dc === 6;
        const inCore = dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4;
        setFunc(r, c, inOuter && (onBorder || inCore));
      }
    }
  };
  drawFinder(0, 0);
  drawFinder(0, n - 7);
  drawFinder(n - 7, 0);

  // Alignment patterns (V2..V6).
  for (const ar of spec.align) {
    for (const ac of spec.align) {
      if (func[ar][ac]) continue;
      for (let dr = -2; dr <= 2; dr++) {
        for (let dc = -2; dc <= 2; dc++) {
          const dark = Math.max(Math.abs(dr), Math.abs(dc)) !== 1;
          setFunc(ar + dr, ac + dc, dark);
        }
      }
    }
  }

  // Timing patterns.
  for (let i = 8; i < n - 8; i++) {
    if (!func[6][i]) setFunc(6, i, i % 2 === 0);
    if (!func[i][6]) setFunc(i, 6, i % 2 === 0);
  }

  // Reserve format info strips + fixed dark module.
  for (let i = 0; i <= 8; i++) {
    if (!func[8][i]) setFunc(8, i, false);
    if (!func[i][8]) setFunc(i, 8, false);
  }
  for (let i = n - 8; i < n; i++) {
    if (!func[8][i]) setFunc(8, i, false);
    if (!func[i][8]) setFunc(i, 8, false);
  }
  setFunc(n - 8, 8, true);

  return { mod, func };
}

function placeData(mod, func, codewords) {
  const n = mod.length;
  let bitIdx = 0;
  const totalBits = codewords.length * 8;
  let upward = true;

  for (let col = n - 1; col >= 1; col -= 2) {
    if (col === 6) col--; // skip vertical timing column
    for (let step = 0; step < n; step++) {
      const row = upward ? n - 1 - step : step;
      for (let dx = 0; dx < 2; dx++) {
        const c = col - dx;
        if (func[row][c]) continue;
        let bit = 0;
        if (bitIdx < totalBits) {
          bit = (codewords[bitIdx >>> 3] >>> (7 - (bitIdx & 7))) & 1;
          bitIdx++;
        }
        mod[row][c] = bit;
      }
    }
    upward = !upward;
  }
}

function maskCond(mask, r, c) {
  switch (mask) {
    case 0: return (r + c) % 2 === 0;
    case 1: return r % 2 === 0;
    case 2: return c % 3 === 0;
    case 3: return (r + c) % 3 === 0;
    case 4: return (Math.floor(r / 2) + Math.floor(c / 3)) % 2 === 0;
    case 5: return ((r * c) % 2) + ((r * c) % 3) === 0;
    case 6: return (((r * c) % 2) + ((r * c) % 3)) % 2 === 0;
    case 7: return (((r + c) % 2) + ((r * c) % 3)) % 2 === 0;
    default: return false;
  }
}

function applyMaskAndFormat(baseMod, func, mask) {
  const n = baseMod.length;
  const m = baseMod.map((row) => Uint8Array.from(row));
  for (let r = 0; r < n; r++) {
    for (let c = 0; c < n; c++) {
      if (!func[r][c] && maskCond(mask, r, c)) {
        m[r][c] ^= 1;
      }
    }
  }
  const bits = formatBitsLevelL(mask);
  const b = (i) => (bits >>> i) & 1;
  // Around top-left finder: bit 14 at (8,0) .. bit 0 at (0,8).
  const tlCoords = [
    [8, 0], [8, 1], [8, 2], [8, 3], [8, 4], [8, 5], [8, 7], [8, 8],
    [7, 8], [5, 8], [4, 8], [3, 8], [2, 8], [1, 8], [0, 8],
  ];
  for (let i = 0; i < 15; i++) {
    const [r, c] = tlCoords[i];
    m[r][c] = b(14 - i);
  }
  // Bottom-left vertical (bits 14..8) + top-right horizontal (bits 7..0).
  for (let i = 0; i < 7; i++) m[n - 1 - i][8] = b(14 - i);
  for (let i = 0; i < 8; i++) m[8][n - 8 + i] = b(7 - i);
  return m;
}

function penaltyScore(m) {
  const n = m.length;
  let score = 0;
  // Rule 1: runs of 5+ same color in rows and columns.
  for (let r = 0; r < n; r++) {
    let run = 1;
    for (let c = 1; c < n; c++) {
      if (m[r][c] === m[r][c - 1]) {
        run++;
        if (run === 5) score += 3;
        else if (run > 5) score += 1;
      } else {
        run = 1;
      }
    }
  }
  for (let c = 0; c < n; c++) {
    let run = 1;
    for (let r = 1; r < n; r++) {
      if (m[r][c] === m[r - 1][c]) {
        run++;
        if (run === 5) score += 3;
        else if (run > 5) score += 1;
      } else {
        run = 1;
      }
    }
  }
  // Rule 2: 2x2 blocks of same color.
  for (let r = 0; r < n - 1; r++) {
    for (let c = 0; c < n - 1; c++) {
      const v = m[r][c];
      if (v === m[r][c + 1] && v === m[r + 1][c] && v === m[r + 1][c + 1]) score += 3;
    }
  }
  // Rule 4: dark module balance.
  let dark = 0;
  for (let r = 0; r < n; r++) {
    for (let c = 0; c < n; c++) dark += m[r][c];
  }
  const pct = (dark * 100) / (n * n);
  score += Math.floor(Math.abs(pct - 50) / 5) * 10;
  return score;
}

/**
 * Encodes text into a QR boolean/0-1 matrix (size x size).
 */
export function encodeQrMatrix(text) {
  const bytes = Buffer.from(String(text), "utf8");
  const spec = pickVersion(bytes.length);
  const codewords = encodeCodewords(bytes, spec);
  const { mod, func } = buildBaseMatrix(spec);
  placeData(mod, func, codewords);

  let best = null;
  let bestScore = Infinity;
  for (let mask = 0; mask < 8; mask++) {
    const cand = applyMaskAndFormat(mod, func, mask);
    const s = penaltyScore(cand);
    if (s < bestScore) {
      bestScore = s;
      best = cand;
    }
  }
  return best;
}

/**
 * Renders a QR matrix into compact terminal lines using Unicode half-blocks.
 * When ansi is true, wraps every line in fixed bright-white-on-black ANSI
 * colors (\x1b[97;40m ... \x1b[0m) so the QR code scans cleanly in both dark
 * and white terminal windows (including macOS default white Terminal).
 */
export function renderQrUnicode(text, { quiet = 2, invert = true, ansi = false } = {}) {
  const mat = encodeQrMatrix(text);
  const n = mat.length;
  const total = n + quiet * 2;
  const at = (r, c) => {
    const mr = r - quiet;
    const mc = c - quiet;
    const dark = mr >= 0 && mc >= 0 && mr < n && mc < n ? mat[mr][mc] === 1 : false;
    // Filled blocks represent light pixels (white); spaces represent dark modules (black).
    return invert ? !dark : dark;
  };
  const lines = [];
  for (let r = 0; r < total; r += 2) {
    let line = "";
    for (let c = 0; c < total; c++) {
      const top = at(r, c);
      const bot = r + 1 < total ? at(r + 1, c) : invert;
      if (top && bot) line += "█";
      else if (top && !bot) line += "▀";
      else if (!top && bot) line += "▄";
      else line += " ";
    }
    lines.push(ansi ? `\x1b[97;40m${line}\x1b[0m` : line);
  }
  return lines.join("\n");
}
