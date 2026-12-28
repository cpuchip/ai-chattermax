import { describe, it, expect, vi } from 'vitest'
import {
  BROKEN_UPLOAD_MESSAGE,
  PHOTO_MAX_LONG_SIDE,
  SLOW_UPLOAD_MESSAGE,
  fitLongSide,
  preparePhotoForUpload,
  toJpegFilename,
  uploadErrorMessage,
  type DecodedRaster,
  type PhotoPrepDeps,
} from './photoPrep'

function fakeRaster(width: number, height: number): DecodedRaster {
  return { width, height, draw: () => {}, close: vi.fn() }
}

function makeDeps(opts: {
  width?: number
  height?: number
  outSize?: number
  isScreenshot?: boolean
  decodeFails?: boolean
} = {}): PhotoPrepDeps {
  return {
    decode: vi.fn(async () => {
      if (opts.decodeFails) throw new Error('cannot decode')
      return fakeRaster(opts.width ?? 4000, opts.height ?? 3000)
    }),
    sampleIsScreenshot: vi.fn(() => opts.isScreenshot ?? false),
    encodeJpeg: vi.fn(async () => new Blob([new Uint8Array(opts.outSize ?? 400_000)], { type: 'image/jpeg' })),
  }
}

describe('photoPrep', () => {
  it('fits long side to 2048 px without upscaling', () => {
    expect(fitLongSide(4000, 3000, PHOTO_MAX_LONG_SIDE)).toEqual({ width: 2048, height: 1536 })
    expect(fitLongSide(1500, 3000, PHOTO_MAX_LONG_SIDE)).toEqual({ width: 1024, height: 2048 })
    expect(fitLongSide(800, 600, PHOTO_MAX_LONG_SIDE)).toEqual({ width: 800, height: 600 })
    expect(toJpegFilename('IMG_1234.HEIC')).toBe('IMG_1234.jpg')
  })

  it('leaves GIFs, documents, small JPEGs, and PNG screenshots untouched', async () => {
    const deps = makeDeps({ width: 1200, height: 900, outSize: 100_000 })

    const gif = new File([new Uint8Array(2_000_000)], 'dance.gif', { type: 'image/gif' })
    expect((await preparePhotoForUpload(gif, deps)).file).toBe(gif)

    const pdf = new File([new Uint8Array(2_000_000)], 'notes.pdf', { type: 'application/pdf' })
    expect((await preparePhotoForUpload(pdf, deps)).file).toBe(pdf)
    expect(deps.decode).not.toHaveBeenCalled()

    const smallJpg = new File([new Uint8Array(200_000)], 'small.jpg', { type: 'image/jpeg' })
    expect((await preparePhotoForUpload(smallJpg, deps)).file).toBe(smallJpg)

    const namedShot = new File([new Uint8Array(2_000_000)], 'Screenshot_2026.png', { type: 'image/png' })
    expect((await preparePhotoForUpload(namedShot, deps)).file).toBe(namedShot)

    const flatPng = new File([new Uint8Array(2_000_000)], 'chart.png', { type: 'image/png' })
    const shotDeps = makeDeps({ width: 2400, height: 1400, isScreenshot: true, outSize: 300_000 })
    expect((await preparePhotoForUpload(flatPng, shotDeps)).file).toBe(flatPng)
  })

  it('shrinks large JPEG and opaque photo PNG to 2048 px JPEG when smaller, keeps original if larger', async () => {
    const bigJpg = new File([new Uint8Array(4_000_000)], 'trip.jpg', { type: 'image/jpeg' })
    const deps = makeDeps({ width: 4032, height: 3024, outSize: 550_000 })
    const res = await preparePhotoForUpload(bigJpg, deps)
    expect(res.shrunk).toBe(true)
    expect(res.originalFile).toBe(bigJpg)
    expect(res.file.type).toBe('image/jpeg')
    expect(res.file.size).toBe(550_000)
    expect(deps.encodeJpeg).toHaveBeenCalledWith(expect.anything(), 2048, 1536, 0.85)

    const photoPng = new File([new Uint8Array(3_000_000)], 'DSC_001.png', { type: 'image/png' })
    const pngRes = await preparePhotoForUpload(photoPng, makeDeps({ width: 3000, height: 2000, isScreenshot: false, outSize: 480_000 }))
    expect(pngRes.shrunk).toBe(true)
    expect(pngRes.file.name).toBe('DSC_001.jpg')

    const alreadyTight = new File([new Uint8Array(400_000)], 'tight.jpg', { type: 'image/jpeg' })
    const biggerOut = await preparePhotoForUpload(alreadyTight, makeDeps({ width: 1600, height: 1200, outSize: 500_000 }))
    expect(biggerOut.shrunk).toBe(false)
    expect(biggerOut.file).toBe(alreadyTight)
  })

  it('converts HEIC to JPEG when browser can decode, otherwise passes original through', async () => {
    const heic = new File([new Uint8Array(2_500_000)], 'IMG_0099.HEIC', { type: 'image/heic' })
    const ok = await preparePhotoForUpload(heic, makeDeps({ width: 4032, height: 3024, outSize: 620_000 }))
    expect(ok.convertedFromHeic).toBe(true)
    expect(ok.file.type).toBe('image/jpeg')
    expect(ok.file.name).toBe('IMG_0099.jpg')

    const fallback = await preparePhotoForUpload(heic, makeDeps({ decodeFails: true }))
    expect(fallback.convertedFromHeic).toBe(false)
    expect(fallback.file).toBe(heic)
  })

  it('distinguishes slow timeouts from broken/offline uploads', () => {
    expect(uploadErrorMessage(Object.assign(new Error('cutoff'), { status: 499 }))).toBe(SLOW_UPLOAD_MESSAGE)
    expect(uploadErrorMessage(Object.assign(new Error('timeout'), { status: 408 }))).toBe(SLOW_UPLOAD_MESSAGE)
    expect(uploadErrorMessage(Object.assign(new Error('gw'), { status: 504 }))).toBe(SLOW_UPLOAD_MESSAGE)
    expect(uploadErrorMessage(new TypeError('Failed to fetch'))).toBe(BROKEN_UPLOAD_MESSAGE)
    expect(uploadErrorMessage(Object.assign(new Error('aborted'), { name: 'AbortError' }))).toBe(BROKEN_UPLOAD_MESSAGE)
    expect(uploadErrorMessage(new Error('File is too big (max 10 MB).'))).toBe('File is too big (max 10 MB).')
  })
})
