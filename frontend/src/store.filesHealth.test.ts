import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { state, actions } from './store'
import { api } from './api'
import RoomView from './components/RoomView.vue'
import * as photoPrep from './lib/photoPrep'

function make503(message: string) {
  return Object.assign(new Error(message), { status: 503 })
}

describe('uploadFiles 503 health check', () => {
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

  it('keeps filesAvailable true when 503 happens but /api/files/health reports available', async () => {
    const busyMsg = 'Many files are arriving right now. Please try again in a minute.'
    vi.spyOn(api, 'uploadFiles').mockRejectedValue(make503(busyMsg))
    const healthSpy = vi.spyOn(api, 'filesHealth').mockResolvedValue({ available: true })

    const file = new File([new Uint8Array(10)], 'busy.jpg', { type: 'image/jpeg' })
    await expect(actions.uploadFiles([file], 'r1')).rejects.toThrow(busyMsg)

    expect(healthSpy).toHaveBeenCalledTimes(1)
    expect(state.filesAvailable).toBe(true)
  })

  it('sets filesAvailable false when 503 happens and /api/files/health reports unavailable', async () => {
    const downMsg = "Files aren't available right now. Messages still work."
    vi.spyOn(api, 'uploadFiles').mockRejectedValue(make503(downMsg))
    const healthSpy = vi.spyOn(api, 'filesHealth').mockResolvedValue({ available: false })

    const file = new File([new Uint8Array(10)], 'down.jpg', { type: 'image/jpeg' })
    await expect(actions.uploadFiles([file], 'r1')).rejects.toThrow(downMsg)

    expect(healthSpy).toHaveBeenCalledTimes(1)
    expect(state.filesAvailable).toBe(false)
  })

  it('sets filesAvailable false when 503 happens and /api/files/health fails', async () => {
    vi.spyOn(api, 'uploadFiles').mockRejectedValue(make503('service unavailable'))
    const healthSpy = vi.spyOn(api, 'filesHealth').mockRejectedValue(new Error('network'))

    const file = new File([new Uint8Array(10)], 'err.jpg', { type: 'image/jpeg' })
    await expect(actions.uploadFiles([file], 'r1')).rejects.toThrow('service unavailable')

    expect(healthSpy).toHaveBeenCalledTimes(1)
    expect(state.filesAvailable).toBe(false)
  })

  it('does not show the unavailable banner or disable + in RoomView on a busy 503', async () => {
    const busyMsg = 'Many files are arriving right now. Please try again in a minute.'
    const file = new File([new Uint8Array(50)], 'busy.jpg', { type: 'image/jpeg' })
    vi.spyOn(photoPrep, 'preparePhotoForUpload').mockResolvedValue({
      file,
      originalFile: file,
      shrunk: false,
      convertedFromHeic: false,
      originalSize: file.size,
      finalSize: file.size,
    })
    vi.spyOn(api, 'uploadFiles').mockRejectedValue(make503(busyMsg))
    vi.spyOn(api, 'filesHealth').mockResolvedValue({ available: true })

    const w = mount(RoomView)
    const input = w.find('input[type="file"]')
    Object.defineProperty(input.element, 'files', { value: [file], configurable: true })
    await input.trigger('change')
    await flushPromises()

    expect(w.text()).toContain(busyMsg)
    expect(w.text()).not.toContain("Files aren’t available right now")
    expect(w.find('button.cm-attach-btn').attributes('disabled')).toBeUndefined()
  })
})
