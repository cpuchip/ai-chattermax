// Small bounded LRU cache backed by Map insertion order.
// Evicts only the single least-recently-used entry when capacity is exceeded
// instead of clearing the entire cache.
export class LruCache<K, V> {
  private readonly map = new Map<K, V>()

  constructor(private readonly maxEntries: number) {}

  get size(): number {
    return this.map.size
  }

  has(key: K): boolean {
    return this.map.has(key)
  }

  get(key: K): V | undefined {
    if (!this.map.has(key)) return undefined
    const val = this.map.get(key) as V
    this.map.delete(key)
    this.map.set(key, val)
    return val
  }

  set(key: K, value: V): void {
    if (this.map.has(key)) {
      this.map.delete(key)
    } else if (this.map.size >= this.maxEntries) {
      const oldest = this.map.keys().next()
      if (!oldest.done) this.map.delete(oldest.value)
    }
    this.map.set(key, value)
  }

  clear(): void {
    this.map.clear()
  }
}
