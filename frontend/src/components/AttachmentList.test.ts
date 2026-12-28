import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import AttachmentList from './AttachmentList.vue'
import type { Attachment } from '../api'
import { resetGiphyMemoryCache } from '../lib/giphy'

describe('AttachmentList', () => {
  beforeEach(() => resetGiphyMemoryCache())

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

  it('renders uploaded image and GIPHY GIF together and blocks pg-13 as GIF not shown', () => {
    const atts: Attachment[] = [
      {
        id: 'att-pic',
        kind: 'image',
        name: 'photo.png',
        mime: 'image/png',
        size: 12000,
        url: '/api/files/att-pic',
        thumbUrl: '/api/files/att-pic/thumb',
      },
      {
        id: 'att-g1',
        kind: 'gif',
        provider: 'giphy',
        externalId: 'okWave1',
        title: 'Wave',
      },
      {
        id: 'att-g2',
        kind: 'gif',
        provider: 'giphy',
        externalId: 'tooSpicy',
        title: 'PG13',
      },
    ]
    const w = mount(AttachmentList, {
      props: {
        attachments: atts,
        canRemove: true,
        giphyKey: 'fake-key',
        giphyRating: 'g',
        resolvedGifs: {
          okWave1: {
            status: 'ok',
            externalId: 'okWave1',
            title: 'Friendly Wave',
            url: 'https://media0.giphy.com/media/okWave1/giphy.gif',
            rating: 'g',
          },
          tooSpicy: {
            status: 'blocked',
            externalId: 'tooSpicy',
          },
        },
      },
    })
    expect(w.find('img.cm-att-img').attributes('src')).toBe('/api/files/att-pic/thumb')
    expect(w.find('.cm-gif-figure img').attributes('src')).toBe('https://media0.giphy.com/media/okWave1/giphy.gif')
    expect(w.text()).toContain('Powered By GIPHY')
    expect(w.text()).toContain('GIF not shown')
  })

  it('batches multiple GIF ids into one lookup call when resolvedGifs is omitted', async () => {
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({
        data: [
          { id: 'batchA', title: 'One', rating: 'g', images: { original: { url: 'https://media0.giphy.com/media/batchA/giphy.gif' } } },
          { id: 'batchB', title: 'Two', rating: 'g', images: { original: { url: 'https://media1.giphy.com/media/batchB/giphy.gif' } } },
        ],
      }),
    })
    const atts: Attachment[] = [
      { id: 'g-a', kind: 'gif', provider: 'giphy', externalId: 'batchA', title: 'a' },
      { id: 'g-b', kind: 'gif', provider: 'giphy', externalId: 'batchB', title: 'b' },
    ]
    const w = mount(AttachmentList, {
      props: {
        attachments: atts,
        giphyKey: 'fake-key',
        giphyRating: 'g',
        apiBase: 'https://mock-giphy.test',
        fetchImpl: fetchMock as unknown as typeof fetch,
      },
    })
    await new Promise((r) => setTimeout(r, 80))
    await flushPromises()
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(String(fetchMock.mock.calls[0][0])).toContain('ids=batchA%2CbatchB')
    expect(w.findAll('.cm-gif-figure img')).toHaveLength(2)
  })
})
