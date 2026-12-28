import { describe, it, expect } from 'vitest'
import { renderMarkdown } from './markdown'

describe('pictures in a message', () => {
  const dom = (src: string) => {
    const d = document.createElement('div')
    d.innerHTML = renderMarkdown(src)
    return d
  }

  it('never loads a remote picture, whichever way it is written', () => {
    for (const src of [
      '![cat](https://pics.example/cat.png)',
      '![cat][1]\n\n[1]: https://pics.example/cat.png',
      '[![cat](https://pics.example/cat.png)](https://example.com)',
      '- ![cat](//pics.example/cat.png "title")',
      '![x](data:image/png;base64,AAAA)',
      '![x](/api/me)',
      '<img src="https://pics.example/cat.png">',
    ]) {
      expect(dom(src).querySelectorAll('img').length, src).toBe(0)
    }
  })

  it('shows the picture as a link with its words', () => {
    const a = dom('![my cat](https://pics.example/cat.png?a=1&b=2)').querySelector('a')!
    expect(a.getAttribute('href')).toBe('https://pics.example/cat.png?a=1&b=2')
    expect(a.textContent).toBe('my cat')
    expect(a.getAttribute('target')).toBe('_blank')
    expect(a.getAttribute('rel')).toBe('noopener noreferrer')
  })

  it('shows the address when the picture has no words', () => {
    expect(dom('![](https://pics.example/cat.png)').querySelector('a')!.textContent).toBe('https://pics.example/cat.png')
  })

  it('keeps the outer link when a picture stands inside one', () => {
    const links = dom('[![my cat](https://pics.example/cat.png)](https://example.com)').querySelectorAll('a')
    expect(links.length).toBe(1)
    expect(links[0].getAttribute('href')).toBe('https://example.com')
    expect(links[0].textContent).toBe('my cat')
  })

  it('escapes the words of a picture', () => {
    const d = dom('![<b onclick=x>hi</b>"](https://pics.example/a.png)')
    expect(d.querySelector('b')).toBeNull()
    expect(d.textContent).toContain('<b onclick=x>hi</b>')
  })
})
