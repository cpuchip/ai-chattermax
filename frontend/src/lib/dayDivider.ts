// Local-time calendar day dividers for message feeds.

export function localDayKey(ts: string): string {
  const d = new Date(ts)
  if (Number.isNaN(d.getTime())) return ''
  return `${d.getFullYear()}-${d.getMonth()}-${d.getDate()}`
}

export function formatDayDividerLabel(ts: string, now = new Date()): string {
  const d = new Date(ts)
  if (Number.isNaN(d.getTime())) return ''
  const startOf = (x: Date) => new Date(x.getFullYear(), x.getMonth(), x.getDate()).getTime()
  const diffDays = Math.round((startOf(now) - startOf(d)) / 86_400_000)
  if (diffDays === 0) return 'Today'
  if (diffDays === 1) return 'Yesterday'
  const opts: Intl.DateTimeFormatOptions =
    d.getFullYear() === now.getFullYear()
      ? { weekday: 'short', month: 'short', day: 'numeric' }
      : { month: 'short', day: 'numeric', year: 'numeric' }
  return d.toLocaleDateString([], opts)
}

export function dayLabelForMessage(
  ts: string,
  prevTs: string | undefined,
  now = new Date(),
): string {
  const key = localDayKey(ts)
  if (!key) return ''
  if (!prevTs) {
    const todayKey = `${now.getFullYear()}-${now.getMonth()}-${now.getDate()}`
    return key === todayKey ? '' : formatDayDividerLabel(ts, now)
  }
  const prevKey = localDayKey(prevTs)
  if (!prevKey || key === prevKey) return ''
  return formatDayDividerLabel(ts, now)
}
