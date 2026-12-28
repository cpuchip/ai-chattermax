import MarkdownIt from 'markdown-it'

// Chat message renderer. html:false escapes any raw HTML in messages (XSS-safe
// with v-html); linkify auto-links bare URLs; breaks turns newlines into <br>.
const md = new MarkdownIt({ html: false, linkify: true, breaks: true })

// Link rendering: a churchofjesuschrist.org link gets a marker class so the chat
// intercepts the click and opens it in the in-app ScripturePanel (iframe popup);
// every other link opens in a new tab.
const renderToken = (tokens: any, idx: number, options: any, _env: any, self: any) =>
  self.renderToken(tokens, idx, options)
const defaultLinkOpen = md.renderer.rules.link_open || renderToken

md.renderer.rules.link_open = (tokens, idx, options, env, self) => {
  const href = tokens[idx].attrGet('href') || ''
  if (/(^|\/\/)([\w.-]*\.)?churchofjesuschrist\.org\//i.test(href)) {
    tokens[idx].attrSet('class', 'cjc-link')
  } else {
    tokens[idx].attrSet('target', '_blank')
    tokens[idx].attrSet('rel', 'noopener noreferrer')
  }
  return defaultLinkOpen(tokens, idx, options, env, self)
}

// A picture in a message is shown as a link, never loaded: an image tag would make
// every reader's browser call an address the sender picked, which tells its owner who
// is reading and from where. Inside a link only the words are kept.
md.renderer.rules.image = (tokens, idx, options, env, self) => {
  const src = tokens[idx].attrGet('src') || ''
  const words = self.renderInlineAsText(tokens[idx].children || [], options, env)
  const inLink = tokens.slice(0, idx).reduce((n, t) => n + (t.type === 'link_open' ? 1 : t.type === 'link_close' ? -1 : 0), 0) > 0
  const label = md.utils.escapeHtml(words || src || 'picture')
  if (inLink || !/^(https?:)?\/\//i.test(src)) return label
  return `<a href="${md.utils.escapeHtml(src)}" target="_blank" rel="noopener noreferrer">${label}</a>`
}

/** Render a chat message body (markdown) to sanitized HTML. */
export function renderMarkdown(src: string): string {
  return md.render(src || '')
}
