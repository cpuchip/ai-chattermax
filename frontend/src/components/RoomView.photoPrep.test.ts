import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import { state, actions } from '../store'
import * as photoPrep from '../lib/photoPrep'

describe('RoomView per-file upload, shrink label, and slow-upload retry', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    state.me = { id: 'u1', displayName: 'Alice' }
    state.servers = [{ id: 's1', slug: 's1', name: 'Ship', ownerUserId: 'u1' }]
    state.currentServerId = 's1'
    state.rooms = [{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' }]
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.messages = { r1: [] }
    state.filesEnabled = true
    state.filesAvailable = true
    state.giphy = { enabled: false, apiKey: '', rating: 'g' }
  })

  it('uploads each file separately, keeps successes and draft on 499, and retries the failed file', async () => {
    const f1 = new File([new Uint8Array(100)], 'a.jpg', { type: 'image/jpeg' })
    const f2 = new File([new Uint8Array(200)], 'b.jpg', { type: 'image/jpeg' })
    vi.spyOn(photoPrep, 'preparePhotoForUpload').mockImplementation(async (f) => ({
      file: f,
      originalFile: f,
      shrunk: false,
      convertedFromHeic: false,
      originalSize: f.size,
      finalSize: f.size,
    }))
    let bAttempts = 0
    const uploadSpy = vi.spyOn(actions, 'uploadFiles').mockImplementation(async (files) => {
      expect(files).toHaveLength(1)
      if (files[0].name === 'b.jpg' && bAttempts++ === 0) {
        throw Object.assign(new Error('cutoff'), { status: 499 })
      }
      return {
        attachments: [{
          id: files[0].name === 'a.jpg' ? 'att-a' : 'att-b',
          kind: 'image',
          name: files[0].name,
          mime: 'image/jpeg',
          size: files[0].size,
        }],
      }
    })

    const w = mount(RoomView)
    await w.find('textarea.cm-input').setValue('Check out these photos')
    const input = w.find('input[type="file"]')
    Object.defineProperty(input.element, 'files', { value: [f1, f2], configurable: true })
    await input.trigger('change')
    await flushPromises()

    expect(uploadSpy).toHaveBeenCalledTimes(2)
    expect((w.find('textarea.cm-input').element as HTMLTextAreaElement).value).toBe('Check out these photos')
    expect(w.text()).toContain('a.jpg')
    expect(w.text()).toContain(photoPrep.SLOW_UPLOAD_MESSAGE)

    await w.find('button.cm-att-act').trigger('click')
    await flushPromises()
    expect(uploadSpy).toHaveBeenCalledTimes(3)
    expect(w.text()).toContain('b.jpg')
    expect(w.text()).not.toContain(photoPrep.SLOW_UPLOAD_MESSAGE)
  })

  it('shows sent smaller and Send original for shrunk photos and replaces with original on click', async () => {
    const bigOrig = new File([new Uint8Array(40_000)], 'huge.jpg', { type: 'image/jpeg' })
    const smallCopy = new File([new Uint8Array(5_000)], 'huge.jpg', { type: 'image/jpeg' })
    vi.spyOn(photoPrep, 'preparePhotoForUpload').mockResolvedValue({
      file: smallCopy,
      originalFile: bigOrig,
      shrunk: true,
      convertedFromHeic: false,
      originalSize: bigOrig.size,
      finalSize: smallCopy.size,
    })
    const removeSpy = vi.spyOn(actions, 'removeFile').mockResolvedValue(undefined)
    const uploadSpy = vi.spyOn(actions, 'uploadFiles').mockImplementation(async (files) => ({
      attachments: [{
        id: files[0].size > 10_000 ? 'att-orig' : 'att-small',
        kind: 'image',
        name: files[0].name,
        mime: 'image/jpeg',
        size: files[0].size,
      }],
    }))

    const w = mount(RoomView)
    const input = w.find('input[type="file"]')
    Object.defineProperty(input.element, 'files', { value: [bigOrig], configurable: true })
    await input.trigger('change')
    await flushPromises()

    expect(uploadSpy).toHaveBeenLastCalledWith([smallCopy])
    expect(w.find('.cm-att-tag').text()).toBe('sent smaller')
    expect(w.find('button.cm-att-orig').text()).toBe('Send original')

    await w.find('button.cm-att-orig').trigger('click')
    await flushPromises()
    expect(uploadSpy).toHaveBeenLastCalledWith([bigOrig])
    expect(removeSpy).toHaveBeenCalledWith('att-small')
    expect(w.find('.cm-att-tag').exists()).toBe(false)
    expect(w.find('button.cm-att-orig').exists()).toBe(false)
  })

  it('waits and retries quietly on HTTP 429 without showing an error banner', async () => {
    vi.useFakeTimers()
    try {
      const f = new File([new Uint8Array(100)], 'second-tab.jpg', { type: 'image/jpeg' })
      vi.spyOn(photoPrep, 'preparePhotoForUpload').mockResolvedValue({
        file: f,
        originalFile: f,
        shrunk: false,
        convertedFromHeic: false,
        originalSize: f.size,
        finalSize: f.size,
      })
      let calls = 0
      const uploadSpy = vi.spyOn(actions, 'uploadFiles').mockImplementation(async () => {
        calls++
        if (calls === 1) {
          throw Object.assign(new Error('You already have 3 uploads running.'), { status: 429 })
        }
        return {
          attachments: [{ id: 'att-ok', kind: 'image', name: 'second-tab.jpg', mime: 'image/jpeg', size: f.size }],
        }
      })

      const w = mount(RoomView)
      const input = w.find('input[type="file"]')
      Object.defineProperty(input.element, 'files', { value: [f], configurable: true })
      await input.trigger('change')
      await vi.advanceTimersByTimeAsync(2100)
      await flushPromises()

      expect(uploadSpy).toHaveBeenCalledTimes(2)
      expect(w.text()).toContain('second-tab.jpg')
      expect(w.find('.cm-att-banner.err').exists()).toBe(false)
    } finally {
      vi.useRealTimers()
    }
  })

  it('does not retry hourly quota HTTP 429 errors', async () => {
    const f = new File([new Uint8Array(100)], 'quota.jpg', { type: 'image/jpeg' })
    vi.spyOn(photoPrep, 'preparePhotoForUpload').mockResolvedValue({
      file: f,
      originalFile: f,
      shrunk: false,
      convertedFromHeic: false,
      originalSize: f.size,
      finalSize: f.size,
    })
    const uploadSpy = vi.spyOn(actions, 'uploadFiles').mockRejectedValue(
      Object.assign(new Error('You can upload 20 files per hour. Please wait a bit.'), { status: 429 }),
    )

    const w = mount(RoomView)
    const input = w.find('input[type="file"]')
    Object.defineProperty(input.element, 'files', { value: [f], configurable: true })
    await input.trigger('change')
    await flushPromises()

    expect(uploadSpy).toHaveBeenCalledTimes(1)
    expect(w.text()).toContain('You can upload 20 files per hour.')
  })
})
