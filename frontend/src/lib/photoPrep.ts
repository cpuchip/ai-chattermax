// Client-side photo preparation before upload.
// Resizes large JPEG photos (and opaque photo-like PNGs) down to a 2048 px long
// edge at JPEG quality 0.85, honoring EXIF orientation and dropping EXIF/GPS
// metadata via canvas re-encoding. Also converts browser-decodable HEIC/HEIF
// images to JPEG. GIFs, documents, PNG screenshots, and already-small images
// are passed through untouched. The server keeps doing full validation and
// metadata stripping regardless.

export const PHOTO_MAX_LONG_SIDE = 2048
export const PHOTO_JPEG_QUALITY = 0.85
export const PHOTO_SKIP_SHRINK_BYTES = 350 * 1024
export const SLOW_UPLOAD_MESSAGE =
  'The connection was too slow for this file. Try it on wifi, or send it smaller.'
export const BROKEN_UPLOAD_MESSAGE =
  'The upload broke off. Try again, on wifi if you can.'

export interface PreparedPhoto {
  file: File
  originalFile: File
  shrunk: boolean
  convertedFromHeic: boolean
  originalSize: number
  finalSize: number
}

export interface DecodedRaster {
  width: number
  height: number
  draw: (ctx: CanvasRenderingContext2D, width: number, height: number) => void
  close: () => void
}

export interface PhotoPrepDeps {
  decode: (file: File) => Promise<DecodedRaster>
  sampleIsScreenshot: (img: DecodedRaster) => boolean
  encodeJpeg: (img: DecodedRaster, width: number, height: number, quality: number) => Promise<Blob | null>
}

const SCREENSHOT_NAME_RE = /(?:^|[\s_-])(screenshot|screen[\s_-]?shot|snip|capture)(?:$|[\s_.-])/i
const HEIC_EXT_RE = /\.(heic|heif)$/i
const JPEG_EXT_RE = /\.(jpe?g)$/i
const PNG_EXT_RE = /\.png$/i
const GIF_EXT_RE = /\.gif$/i

export function isGifFile(file: File): boolean {
  return file.type === 'image/gif' || GIF_EXT_RE.test(file.name)
}

export function isHeicFile(file: File): boolean {
  return (
    file.type === 'image/heic' ||
    file.type === 'image/heif' ||
    HEIC_EXT_RE.test(file.name)
  )
}

export function isJpegFile(file: File): boolean {
  return file.type === 'image/jpeg' || JPEG_EXT_RE.test(file.name)
}

export function isPngFile(file: File): boolean {
  return file.type === 'image/png' || PNG_EXT_RE.test(file.name)
}

export function toJpegFilename(name: string): string {
  const base = name.replace(/\.[a-z0-9]+$/i, '').trim() || 'photo'
  return `${base}.jpg`
}

export function fitLongSide(width: number, height: number, maxLongSide = PHOTO_MAX_LONG_SIDE): { width: number; height: number } {
  const longSide = Math.max(width, height)
  if (longSide <= maxLongSide || longSide <= 0) {
    return { width: Math.max(1, Math.round(width)), height: Math.max(1, Math.round(height)) }
  }
  const scale = maxLongSide / longSide
  return {
    width: Math.max(1, Math.round(width * scale)),
    height: Math.max(1, Math.round(height * scale)),
  }
}

export function uploadErrorMessage(err: unknown): string {
  if (err && typeof err === 'object') {
    const msg = (err as { message?: string }).message ?? ''
    if ((err as { isTimeout?: boolean }).isTimeout && msg.trim()) {
      return msg
    }
    const status = (err as { status?: number }).status
    if (status === 408 || status === 499 || status === 504) {
      return SLOW_UPLOAD_MESSAGE
    }
    const name = (err as { name?: string }).name
    if (name === 'TimeoutError') {
      return SLOW_UPLOAD_MESSAGE
    }
    if (name === 'AbortError') {
      return BROKEN_UPLOAD_MESSAGE
    }
    if (/timed out|timeout/i.test(msg)) {
      return SLOW_UPLOAD_MESSAGE
    }
    if (err instanceof TypeError || /failed to fetch|networkerror|load failed/i.test(msg)) {
      return BROKEN_UPLOAD_MESSAGE
    }
    if (msg.trim()) return msg
  }
  return 'Upload failed.'
}

export function formatShortBytes(bytes: number): string {
  if (bytes >= 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
  if (bytes >= 1024) return `${Math.round(bytes / 1024)} KB`
  return `${bytes} B`
}

async function defaultDecode(file: File): Promise<DecodedRaster> {
  if (typeof createImageBitmap === 'function') {
    try {
      const bm = await createImageBitmap(file, { imageOrientation: 'from-image' })
      return {
        width: bm.width,
        height: bm.height,
        draw: (ctx, w, h) => ctx.drawImage(bm, 0, 0, w, h),
        close: () => bm.close(),
      }
    } catch {
      // Fall through to <img> decoding (also handles some Safari variants).
    }
  }
  const url = URL.createObjectURL(file)
  try {
    const img = await new Promise<HTMLImageElement>((resolve, reject) => {
      const el = new Image()
      el.onload = () => resolve(el)
      el.onerror = () => reject(new Error('decode failed'))
      el.src = url
    })
    return {
      width: img.naturalWidth || img.width,
      height: img.naturalHeight || img.height,
      draw: (ctx, w, h) => ctx.drawImage(img, 0, 0, w, h),
      close: () => URL.revokeObjectURL(url),
    }
  } catch (err) {
    URL.revokeObjectURL(url)
    throw err
  }
}

// Heuristic: PNGs with transparency or a low number of distinct quantized
// colors (typical of screenshots, charts, and UI captures) stay untouched.
function defaultSampleIsScreenshot(img: DecodedRaster): boolean {
  const sampleW = Math.min(128, Math.max(1, img.width))
  const sampleH = Math.min(128, Math.max(1, img.height))
  const canvas = document.createElement('canvas')
  canvas.width = sampleW
  canvas.height = sampleH
  const ctx = canvas.getContext('2d')
  if (!ctx) return true
  img.draw(ctx, sampleW, sampleH)
  let pixels: Uint8ClampedArray
  try {
    pixels = ctx.getImageData(0, 0, sampleW, sampleH).data
  } catch {
    return true
  }
  const buckets = new Set<number>()
  const total = sampleW * sampleH
  for (let i = 0; i < pixels.length; i += 4) {
    if (pixels[i + 3] < 250) return true
    const r = pixels[i] >> 3
    const g = pixels[i + 1] >> 3
    const b = pixels[i + 2] >> 3
    buckets.add((r << 10) | (g << 5) | b)
  }
  return buckets.size / total < 0.18
}

async function defaultEncodeJpeg(
  img: DecodedRaster,
  width: number,
  height: number,
  quality: number,
): Promise<Blob | null> {
  const canvas = document.createElement('canvas')
  canvas.width = width
  canvas.height = height
  const ctx = canvas.getContext('2d')
  if (!ctx) return null
  img.draw(ctx, width, height)
  return await new Promise<Blob | null>((resolve) => {
    canvas.toBlob((blob) => resolve(blob), 'image/jpeg', quality)
  })
}

const DEFAULT_DEPS: PhotoPrepDeps = {
  decode: defaultDecode,
  sampleIsScreenshot: defaultSampleIsScreenshot,
  encodeJpeg: defaultEncodeJpeg,
}

function unchanged(file: File): PreparedPhoto {
  return {
    file,
    originalFile: file,
    shrunk: false,
    convertedFromHeic: false,
    originalSize: file.size,
    finalSize: file.size,
  }
}

export async function preparePhotoForUpload(
  file: File,
  deps: PhotoPrepDeps = DEFAULT_DEPS,
): Promise<PreparedPhoto> {
  if (isGifFile(file)) return unchanged(file)
  const heic = isHeicFile(file)
  const jpeg = isJpegFile(file)
  const png = isPngFile(file)
  if (!heic && !jpeg && !png) return unchanged(file)
  if (png && SCREENSHOT_NAME_RE.test(file.name)) return unchanged(file)

  let raster: DecodedRaster
  try {
    raster = await deps.decode(file)
  } catch {
    // Browser cannot decode (e.g., HEIC on desktop Chrome): send original so the server explains cleanly.
    return unchanged(file)
  }

  try {
    if (raster.width <= 0 || raster.height <= 0) return unchanged(file)
    const needsResize = Math.max(raster.width, raster.height) > PHOTO_MAX_LONG_SIDE
    if (!heic && !needsResize && file.size <= PHOTO_SKIP_SHRINK_BYTES) {
      return unchanged(file)
    }
    if (png && deps.sampleIsScreenshot(raster)) {
      return unchanged(file)
    }
    const target = fitLongSide(raster.width, raster.height, PHOTO_MAX_LONG_SIDE)
    const blob = await deps.encodeJpeg(raster, target.width, target.height, PHOTO_JPEG_QUALITY)
    if (!blob) return unchanged(file)
    if (!heic && blob.size >= file.size) {
      return unchanged(file)
    }
    const outFile = new File([blob], toJpegFilename(file.name), {
      type: 'image/jpeg',
      lastModified: file.lastModified,
    })
    return {
      file: outFile,
      originalFile: file,
      shrunk: !heic && blob.size < file.size,
      convertedFromHeic: heic,
      originalSize: file.size,
      finalSize: outFile.size,
    }
  } catch {
    return unchanged(file)
  } finally {
    raster.close()
  }
}
