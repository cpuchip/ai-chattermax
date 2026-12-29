// Only accept profile picture URLs served by this server's managed avatar route
// (/api/avatars/av_<32hex>.(jpg|png)). Any external URL (including Google
// profile URLs or third-party agent avatar URLs) returns '' so the browser
// never makes requests to outside hosts and falls back to the sender's letter.
export const MANAGED_AVATAR_RE = /^\/api\/avatars\/av_[0-9a-f]{32}\.(?:jpg|png)$/

export function safeAvatarUrl(url?: string | null): string {
  if (typeof url !== 'string') return ''
  const trimmed = url.trim()
  return MANAGED_AVATAR_RE.test(trimmed) ? trimmed : ''
}
