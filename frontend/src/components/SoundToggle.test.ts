import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import SettingsView from './SettingsView.vue'
import { state, actions } from '../store'
import { createBrowserVoiceEnv } from '../lib/voiceRecorder'

describe('Sound toggle (per person, persisted across reload)', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
    state.me = { id: 'u-alice', displayName: 'Alice' }
    state.servers = [{ id: 's-1', slug: 's1', name: 'Bridge', ownerUserId: 'u-alice' }]
    state.currentServerId = 's-1'
    state.rooms = [{ id: 'r-1', serverId: 's-1', slug: 'general', name: 'general', visibility: 'public' }]
    state.currentRoomId = 'r-1'
    state.personas = []
    state.registry = [{ userId: 'u-alice', displayName: 'Alice', role: 'owner', personas: [] }]
    state.voiceEnabled = false
    actions.hydrateDrafts()
  })

  it('shows a Sound switch in Settings, persists per person across reload, and silences tones', async () => {
    const origAC = (window as unknown as { AudioContext?: unknown }).AudioContext
    let audioCtxCreated = 0
    class CountingAudioContext {
      state: AudioContextState = 'running'
      currentTime = 0
      destination = {}
      constructor() {
        audioCtxCreated++
      }
      createOscillator() {
        return {
          type: 'sine',
          frequency: { value: 0 },
          connect() {},
          start() {},
          stop() {},
          onended: null as null | (() => void),
        }
      }
      createGain() {
        return {
          gain: { setValueAtTime() {}, exponentialRampToValueAtTime() {} },
          connect() {},
        }
      }
      close() {
        return Promise.resolve()
      }
    }
    ;(window as unknown as { AudioContext: unknown }).AudioContext = CountingAudioContext

    try {
      const w = mount(SettingsView)
      const toggle = w.find('button[data-sounds-off]')
      expect(toggle.exists()).toBe(true)
      expect(toggle.attributes('role')).toBe('switch')
      expect(toggle.attributes('aria-label')).toBe('All sounds')
      expect(toggle.attributes('aria-checked')).toBe('true')

      // Default (sounds on): ready tone creates AudioContext
      createBrowserVoiceEnv().playReadyTone()
      expect(audioCtxCreated).toBe(1)

      // Turn all sounds off for Alice
      await toggle.trigger('click')
      expect(state.soundsOff).toBe(true)
      expect(toggle.attributes('aria-label')).toBe('All sounds')
      expect(toggle.attributes('aria-checked')).toBe('false')

      // While off, ready tone must NOT create AudioContext
      createBrowserVoiceEnv().playReadyTone()
      expect(audioCtxCreated).toBe(1)

      // Simulated reload for Alice: stays off
      actions.hydrateDrafts()
      expect(state.soundsOff).toBe(true)
      createBrowserVoiceEnv().playReadyTone()
      expect(audioCtxCreated).toBe(1)

      // Different person (Bob) on the same browser: starts with sounds ON
      state.me = { id: 'u-bob', displayName: 'Bob' }
      actions.hydrateDrafts()
      expect(state.soundsOff).toBe(false)
      createBrowserVoiceEnv().playReadyTone()
      expect(audioCtxCreated).toBe(2)

      // Switching back to Alice restores her muted preference
      state.me = { id: 'u-alice', displayName: 'Alice' }
      actions.hydrateDrafts()
      expect(state.soundsOff).toBe(true)
      createBrowserVoiceEnv().playReadyTone()
      expect(audioCtxCreated).toBe(2)

      // Turning sounds back on re-enables tones and persists
      await toggle.trigger('click')
      actions.hydrateDrafts()
      expect(state.soundsOff).toBe(false)
      expect(toggle.attributes('aria-label')).toBe('All sounds')
      expect(toggle.attributes('aria-checked')).toBe('true')
      createBrowserVoiceEnv().playReadyTone()
      expect(audioCtxCreated).toBe(3)

      w.unmount()
    } finally {
      ;(window as unknown as { AudioContext?: unknown }).AudioContext = origAC
    }
  })
})
