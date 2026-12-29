import MarkdownIt from 'markdown-it'
import type { Message } from '../api'
import { isChurchUrl } from './churchUrl'

export interface MentionRenderOptions {
  callsMe?: boolean
  meName?: string
}

// Single client predicate for whether a message calls the signed-in user.
// Driven strictly by the server's mention resolution (callsMe on history/HTTP
// and live frames, or a kind='mention' alert id) so the bell and the highlight
// never contradict each other. Own messages never match.
export function messageCallsMe(
  m: Pick<Message, 'id' | 'senderId' | 'senderKind' | 'deletedAt' | 'systemNotice' | 'callsMe'> | null | undefined,
  meId: string,
  mentionMsgIds?: ReadonlySet<string>,
): boolean {
  if (!m || !meId || m.deletedAt || m.systemNotice || m.senderKind === 'system') return false
  if (m.senderId === meId) return false
  if (m.callsMe) return true
  if (mentionMsgIds?.has(m.id)) return true
  return false
}

const MENTION_TOKEN_RE = /(^|[^\p{L}\p{N}_.-])@([\p{L}\p{N}_.-]+)/gu

function buildMeTargets(meName?: string): Set<string> {
  const out = new Set<string>()
  const dn = (meName ?? '').trim().toLowerCase()
  if (!dn) return out
  out.add(dn)
  const nospace = dn.replace(/\s+/g, '')
  if (nospace) out.add(nospace)
  const first = dn.split(/\s+/)[0]
  if (first) out.add(first)
  return out
}

// Highlight @mentions in raw text and return XSS-safe HTML.
// Gold (.cm-mention-me) is ONLY applied when the server marked callsMe=true
// AND the token matches the current user's name. Other @names get a subtle
// non-gold .cm-mention class; emails like a@b.com are untouched.
function highlightMentionsInText(raw: string, opts?: MentionRenderOptions): string {
  if (!raw || !raw.includes('@')) return md.utils.escapeHtml(raw)
  const callsMe = Boolean(opts?.callsMe)
  const meTargets = callsMe ? buildMeTargets(opts?.meName) : null
  let out = ''
  let lastIdx = 0
  MENTION_TOKEN_RE.lastIndex = 0
  let match: RegExpExecArray | null
  while ((match = MENTION_TOKEN_RE.exec(raw)) !== null) {
    const fullStart = match.index
    const prefix = match[1]
    const handle = match[2]
    const tokenStart = fullStart + prefix.length
    if (tokenStart > lastIdx) {
      out += md.utils.escapeHtml(raw.slice(lastIdx, tokenStart))
    }
    let matchedMeCore = ''
    if (meTargets && meTargets.size > 0) {
      const lower = handle.toLowerCase()
      for (let t = lower; t.length > 0; ) {
        if (meTargets.has(t)) {
          matchedMeCore = handle.slice(0, t.length)
          break
        }
        const lastCh = t[t.length - 1]
        if (lastCh !== '.' && lastCh !== '-' && lastCh !== '_') break
        t = t.slice(0, -1)
      }
    }
    if (matchedMeCore) {
      const tail = handle.slice(matchedMeCore.length)
      out += `<span class="cm-mention cm-mention-me">@${md.utils.escapeHtml(matchedMeCore)}</span>${md.utils.escapeHtml(tail)}`
    } else {
      // Trim trailing sentence dots (e.g. "@Bob.") so punctuation stays outside the mention span.
      let core = handle
      while (core.length > 1 && core.endsWith('.')) core = core.slice(0, -1)
      const tail = handle.slice(core.length)
      out += `<span class="cm-mention">@${md.utils.escapeHtml(core)}</span>${md.utils.escapeHtml(tail)}`
    }
    lastIdx = fullStart + match[0].length
  }
  if (lastIdx < raw.length) {
    out += md.utils.escapeHtml(raw.slice(lastIdx))
  }
  return out
}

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
  if (isChurchUrl(href)) {
    tokens[idx].attrSet('class', 'cjc-link')
  } else {
    tokens[idx].attrSet('target', '_blank')
    tokens[idx].attrSet('rel', 'noopener noreferrer')
  }
  return defaultLinkOpen(tokens, idx, options, env, self)
}

// Highlight @mentions in plain text tokens outside links (code_inline, fence,
// and code_block have separate rules and are never touched here). Check for "@"
// first so text without mentions avoids scanning earlier tokens.
md.renderer.rules.text = (tokens, idx, _options, env) => {
  const raw = tokens[idx].content || ''
  if (!raw.includes('@')) return md.utils.escapeHtml(raw)
  let linkDepth = 0
  for (let i = 0; i < idx; i++) {
    const t = tokens[i].type
    if (t === 'link_open') linkDepth++
    else if (t === 'link_close') linkDepth--
  }
  if (linkDepth > 0) return md.utils.escapeHtml(raw)
  return highlightMentionsInText(raw, env as MentionRenderOptions | undefined)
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

// Wrap code blocks with a header bar and a thumb-sized Copy button so code
// stays unobscured on narrow phones and copying grabs exact raw code text.
function renderCodeBlock(rawCode: string, rawInfo = ''): string {
  const safeLang = (rawInfo.trim().split(/\s+/)[0] || '').replace(/[^A-Za-z0-9_+.#-]/g, '').slice(0, 24)
  const langHtml = safeLang ? `<span class="cm-codeblock-lang">${md.utils.escapeHtml(safeLang)}</span>` : '<span class="cm-codeblock-lang"></span>'
  return (
    `<div class="cm-codeblock">` +
    `<div class="cm-codeblock-bar">${langHtml}<button type="button" class="cm-code-copy" aria-label="Copy code">Copy</button></div>` +
    `<pre><code>${md.utils.escapeHtml(rawCode)}</code></pre>` +
    `</div>\n`
  )
}

md.renderer.rules.fence = (tokens, idx) => renderCodeBlock(tokens[idx].content, tokens[idx].info)
md.renderer.rules.code_block = (tokens, idx) => renderCodeBlock(tokens[idx].content)

/** Render a chat message body (markdown) to sanitized HTML with @mention styling. */
export function renderMarkdown(src: string, opts?: MentionRenderOptions): string {
  return md.render(src || '', opts ?? {})
}

/** Render plain pre-wrapped thread text to sanitized HTML with @mention styling. */
export function renderThreadMentions(src: string, opts?: MentionRenderOptions): string {
  return highlightMentionsInText(src || '', opts)
}
