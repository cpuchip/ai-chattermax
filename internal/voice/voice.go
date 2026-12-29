// Package voice serves pinned, self-hosted browser speech-to-text runtime and
// model assets behind authenticated, checksum-versioned routes.
package voice

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// WorkerCSP grants WebAssembly compilation exclusively inside the dedicated
// voice worker while blocking all outbound network connections outside 'self'.
const WorkerCSP = "default-src 'none'; script-src 'self' 'wasm-unsafe-eval'; connect-src 'self'"

// WorkletCSP locks down the AudioWorklet capture processor module.
const WorkletCSP = "default-src 'none'; script-src 'self'"

type assetSpec struct {
	relPath     string
	contentType string
}

// requiredAssets is the exact allowlist of pinned runtime + model files that
// must be present in VOICE_DIR for browser voice transcription to be enabled.
var requiredAssets = []assetSpec{
	{relPath: "transformers.min.js", contentType: "text/javascript; charset=utf-8"},
	{relPath: "ort-wasm-simd-threaded.jsep.mjs", contentType: "text/javascript; charset=utf-8"},
	{relPath: "ort-wasm-simd-threaded.jsep.wasm", contentType: "application/wasm"},
	{relPath: "m/config.json", contentType: "application/json; charset=utf-8"},
	{relPath: "m/generation_config.json", contentType: "application/json; charset=utf-8"},
	{relPath: "m/preprocessor_config.json", contentType: "application/json; charset=utf-8"},
	{relPath: "m/special_tokens_map.json", contentType: "application/json; charset=utf-8"},
	{relPath: "m/tokenizer_config.json", contentType: "application/json; charset=utf-8"},
	{relPath: "m/tokenizer.json", contentType: "application/json; charset=utf-8"},
	{relPath: "m/onnx/encoder_model_quantized.onnx", contentType: "application/octet-stream"},
	{relPath: "m/onnx/decoder_model_merged_quantized.onnx", contentType: "application/octet-stream"},
}

const workerJS = `import { pipeline, env } from './transformers.min.js'

const basePath = new URL('./', import.meta.url).pathname
env.allowRemoteModels = false
env.allowLocalModels = true
env.localModelPath = basePath
env.useBrowserCache = true
env.backends.onnx.wasm.wasmPaths = basePath
env.backends.onnx.wasm.numThreads = 1

let recognizer = null
let loadPromise = null
let prunedOldCaches = false

async function pruneOldVoiceCaches() {
  if (prunedOldCaches || typeof caches === 'undefined') return
  prunedOldCaches = true
  try {
    const cache = await caches.open('transformers-cache')
    const keys = await cache.keys()
    for (const req of keys) {
      const p = new URL(req.url).pathname
      if (p.startsWith('/api/voice/') && !p.startsWith(basePath)) {
        await cache.delete(req)
      }
    }
  } catch {
    /* private mode or CacheStorage unavailable */
  }
}

async function ensureLoaded() {
  if (recognizer) return recognizer
  if (!loadPromise) {
    const progressByFile = new Map()
    let lastProgressAt = 0
    const onProgress = (info) => {
      if (!info || typeof info !== 'object') return
      const key = String(info.file || info.name || '')
      if (key && typeof info.loaded === 'number') {
        const prev = progressByFile.get(key) || { loaded: 0, total: 0 }
        const total = typeof info.total === 'number' && info.total > 0 ? info.total : prev.total
        progressByFile.set(key, { loaded: Math.max(prev.loaded, info.loaded), total })
      }
      const now = performance.now()
      if (info.status === 'progress' && now - lastProgressAt < 120) return
      lastProgressAt = now
      let loadedBytes = 0
      let totalBytes = 0
      for (const v of progressByFile.values()) {
        loadedBytes += v.loaded
        totalBytes += v.total
      }
      self.postMessage({
        type: 'progress',
        loadedBytes,
        totalBytes,
        status: String(info.status || 'progress'),
      })
    }
    loadPromise = pipeline('automatic-speech-recognition', 'm', {
      device: 'wasm',
      dtype: 'q8',
      progress_callback: onProgress,
    }).then((pipe) => {
      recognizer = pipe
      void pruneOldVoiceCaches()
      return pipe
    }).catch((err) => {
      loadPromise = null
      throw err
    })
  }
  return loadPromise
}

self.onmessage = async (event) => {
  const msg = event.data || {}
  const id = msg.id
  try {
    if (msg.type === 'load') {
      const t0 = performance.now()
      await ensureLoaded()
      self.postMessage({ id, ok: true, type: 'loaded', ms: Math.round(performance.now() - t0) })
      return
    }
    if (msg.type === 'transcribe') {
      const t0 = performance.now()
      const pipe = await ensureLoaded()
      const audio = msg.audio instanceof Float32Array ? msg.audio : new Float32Array(msg.audio || [])
      if (!audio.length) {
        self.postMessage({ id, ok: true, type: 'result', text: '', ms: 0 })
        return
      }
      const out = await pipe(audio)
      const text = typeof out?.text === 'string' ? out.text.trim() : ''
      self.postMessage({ id, ok: true, type: 'result', text, ms: Math.round(performance.now() - t0) })
      return
    }
  } catch (err) {
    self.postMessage({ id, ok: false, error: err instanceof Error ? err.message : String(err) })
  }
}
`

const captureWorkletJS = `class VoiceCaptureProcessor extends AudioWorkletProcessor {
  process(inputs) {
    const channel = inputs && inputs[0] && inputs[0][0]
    if (channel && channel.length) {
      let peak = 0
      for (let i = 0; i < channel.length; i++) {
        const a = Math.abs(channel[i])
        if (a > peak) peak = a
      }
      const copy = channel.slice()
      this.port.postMessage({ samples: copy, frame: currentFrame, peak }, [copy.buffer])
    }
    return true
  }
}
registerProcessor('voice-capture-processor', VoiceCaptureProcessor)
`

type resolvedAsset struct {
	fullPath    string
	gzipPath    string
	contentType string
	rawBytes    int64
	gzipBytes   int64
}

// Handler serves the validated voice runtime, model, worker, and worklet files.
type Handler struct {
	hash          string
	downloadBytes int64
	rawBytes      int64
	assets        map[string]resolvedAsset
}

// Load inspects dir for all pinned voice files. If dir is empty or any required
// file is missing, it returns (nil, nil) so the server starts cleanly with
// voice disabled (e.g. VOICE=0 builds).
func Load(dir string) (*Handler, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, nil
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve voice dir: %w", err)
	}
	info, err := os.Stat(absDir)
	if err != nil || !info.IsDir() {
		return nil, nil
	}

	assets := make(map[string]resolvedAsset, len(requiredAssets))
	hasher := sha256.New()
	_, _ = io.WriteString(hasher, workerJS)
	_, _ = io.WriteString(hasher, captureWorkletJS)

	sorted := append([]assetSpec(nil), requiredAssets...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].relPath < sorted[j].relPath })

	var totalRaw, totalTransfer int64
	for _, spec := range sorted {
		full := filepath.Join(absDir, filepath.FromSlash(spec.relPath))
		st, serr := os.Stat(full)
		if serr != nil || st.IsDir() {
			return nil, nil
		}
		fileHash, herr := sha256File(full)
		if herr != nil {
			return nil, fmt.Errorf("hash voice asset %s: %w", spec.relPath, herr)
		}
		_, _ = fmt.Fprintf(hasher, "%s:%s\n", spec.relPath, fileHash)

		ra := resolvedAsset{
			fullPath:    full,
			contentType: spec.contentType,
			rawBytes:    st.Size(),
		}
		totalRaw += st.Size()
		if gzInfo, gerr := os.Stat(full + ".gz"); gerr == nil && !gzInfo.IsDir() && gzInfo.Size() < st.Size() {
			ra.gzipPath = full + ".gz"
			ra.gzipBytes = gzInfo.Size()
			totalTransfer += gzInfo.Size()
		} else {
			totalTransfer += st.Size()
		}
		assets[spec.relPath] = ra
	}

	sum := hex.EncodeToString(hasher.Sum(nil))[:12]
	return &Handler{
		hash:          sum,
		downloadBytes: totalTransfer,
		rawBytes:      totalRaw,
		assets:        assets,
	}, nil
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Hash returns the deterministic checksum token included in asset URLs.
func (h *Handler) Hash() string {
	if h == nil {
		return ""
	}
	return h.hash
}

// DownloadMB returns the rounded download size in megabytes (transfer size when
// gzipped assets are present, otherwise raw size).
func (h *Handler) DownloadMB() int {
	if h == nil || h.downloadBytes <= 0 {
		return 0
	}
	mb := int(math.Round(float64(h.downloadBytes) / (1024 * 1024)))
	if mb < 1 {
		return 1
	}
	return mb
}

// Register mounts the authenticated voice asset handler onto an already
// auth-protected ServeMux.
func (h *Handler) Register(protected *http.ServeMux) {
	if h == nil {
		return
	}
	protected.HandleFunc("GET /api/voice/{hash}/{path...}", h.ServeAsset)
}

// ServeAsset serves allowlisted voice files, the dedicated CSP-isolated worker,
// and the AudioWorklet capture module.
func (h *Handler) ServeAsset(w http.ResponseWriter, r *http.Request) {
	if h == nil {
		http.NotFound(w, r)
		return
	}
	if r.PathValue("hash") != h.hash {
		http.NotFound(w, r)
		return
	}
	rel := strings.TrimPrefix(r.PathValue("path"), "/")
	if rel == "" || strings.Contains(rel, "..") || strings.Contains(rel, "\\") {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("X-Content-Type-Options", "nosniff")

	switch rel {
	case "worker.js":
		w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Content-Security-Policy", WorkerCSP)
		_, _ = io.WriteString(w, workerJS)
		return
	case "capture-worklet.js":
		w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Content-Security-Policy", WorkletCSP)
		_, _ = io.WriteString(w, captureWorkletJS)
		return
	}

	asset, ok := h.assets[rel]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	w.Header().Set("Content-Type", asset.contentType)
	if asset.gzipPath != "" && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Vary", "Accept-Encoding")
		http.ServeFile(w, r, asset.gzipPath)
		return
	}
	http.ServeFile(w, r, asset.fullPath)
}

func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		tok := strings.TrimSpace(strings.ToLower(part))
		if tok == "gzip" || strings.HasPrefix(tok, "gzip;") {
			if strings.Contains(tok, "q=0") && !strings.Contains(tok, "q=0.") {
				return false
			}
			return true
		}
	}
	return false
}
