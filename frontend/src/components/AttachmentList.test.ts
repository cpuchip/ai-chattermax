import { describe, it, expect } from 'vitest'
import { mount } from '@vue/test-utils'
import AttachmentList from './AttachmentList.vue'
import type { Attachment } from '../api'

describe('AttachmentList', () => {
  it('renders cleaned image thumbnail with Location removed badge and opens lightbox on tap', async () => {
    const atts: Attachment[] = [{
      id: 'att-1',
      kind: 'image',
      name: 'bench-sketch.jpg',
      mime: 'image/jpeg',
      size: 284000,
      url: '/api/files/att-1',
      thumbUrl: '/api/files/att-1/thumb',
      width: 1200,
      height: 800,
    }]
    const w = mount(AttachmentList, { props: { attachments: atts, canRemove: true } })
    const img = w.find('img.cm-att-img')
    expect(img.exists()).toBe(true)
    expect(img.attributes('src')).toBe('/api/files/att-1/thumb')
    expect(w.text()).toContain('Location removed')

    await w.find('button.cm-att-open').trigger('click')
    const lb = w.find('.cm-lightbox img')
    expect(lb.exists()).toBe(true)
    expect(lb.attributes('src')).toBe('/api/files/att-1')
  })

  it('plays animated GIF directly using full url', () => {
    const atts: Attachment[] = [{
      id: 'att-gif',
      kind: 'image',
      name: 'wave.gif',
      mime: 'image/gif',
      size: 42000,
      url: '/api/files/att-gif',
    }]
    const w = mount(AttachmentList, { props: { attachments: atts, canRemove: false } })
    expect(w.find('img.cm-att-img').attributes('src')).toBe('/api/files/att-gif')
    expect(w.find('button.cm-att-rm').exists()).toBe(false)
  })

  it('renders File removed when removedAt is set and hides download url', () => {
    const atts: Attachment[] = [{
      id: 'att-2',
      kind: 'file',
      removedAt: '2026-12-27T19:00:00Z',
    }]
    const w = mount(AttachmentList, { props: { attachments: atts, canRemove: true } })
    expect(w.text()).toContain('File removed')
    expect(w.find('a').exists()).toBe(false)
    expect(w.find('img').exists()).toBe(false)
  })

  it('emits remove when Remove button is clicked by sender/owner', async () => {
    const atts: Attachment[] = [{
      id: 'att-3',
      kind: 'file',
      name: 'checklist.pdf',
      mime: 'application/pdf',
      size: 412000,
      url: '/api/files/att-3',
    }]
    const w = mount(AttachmentList, { props: { attachments: atts, canRemove: true } })
    expect(w.text()).toContain('checklist.pdf')
    await w.find('button.cm-att-rm').trigger('click')
    expect(w.emitted('remove')?.[0]).toEqual(['att-3'])
  })
})
