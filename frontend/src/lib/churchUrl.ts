/** True only for an https address whose host really is churchofjesuschrist.org or a part of it. */
export function isChurchUrl(href: string): boolean {
  try {
    const u = new URL(href)
    return u.protocol === 'https:' && !u.username && !u.password && !u.port && /(^|\.)churchofjesuschrist\.org$/i.test(u.hostname)
  } catch {
    return false
  }
}
