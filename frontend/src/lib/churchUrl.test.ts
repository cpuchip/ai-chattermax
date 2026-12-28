import { describe, it, expect, beforeEach } from 'vitest'
import { renderMarkdown } from './markdown'
import { useScripturePanel } from '../composables/useScripturePanel'

const good = [
  'https://www.churchofjesuschrist.org/study/scriptures/bofm/alma/22?lang=eng',
  'https://churchofjesuschrist.org/study',
]
const bad = [
  'https://evil.example//churchofjesuschrist.org/x',
  'https://evil.example/?u=//churchofjesuschrist.org/',
  'https://churchofjesuschrist.org.evil.example/x',
  'https://notchurchofjesuschrist.org/x',
  'https://churchofjesuschrist.org@evil.example/x',
  'https://www.churchofjesuschrist.org:8443/x',
  'http://www.churchofjesuschrist.org/x',
]

describe('the scripture panel opens one site only', () => {
  const { state, openDirect, close } = useScripturePanel()
  beforeEach(() => close())

  it.each(good)('takes %s', (url) => {
    expect(renderMarkdown(`[a](${url})`)).toContain('class="cjc-link"')
    openDirect({ reference: 'a', url })
    expect(state.tabs.length).toBe(1)
  })

  it.each(bad)('leaves %s an ordinary link', (url) => {
    expect(renderMarkdown(`[a](${url})`)).not.toContain('cjc-link')
    expect(renderMarkdown(`[a](${url})`)).toContain('target="_blank"')
    openDirect({ reference: 'a', url })
    expect(state.tabs.length).toBe(0)
    expect(state.visible).toBe(false)
  })
})
