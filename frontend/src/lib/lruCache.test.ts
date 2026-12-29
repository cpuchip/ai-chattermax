import { describe, it, expect } from 'vitest'
import { LruCache } from './lruCache'

describe('LruCache', () => {
  it('evicts only the single oldest entry at capacity and preserves the rest', () => {
    const cache = new LruCache<string, number>(3)
    cache.set('a', 1)
    cache.set('b', 2)
    cache.set('c', 3)
    expect(cache.size).toBe(3)

    // Inserting a 4th item evicts only 'a', keeping 'b' and 'c'.
    cache.set('d', 4)
    expect(cache.size).toBe(3)
    expect(cache.has('a')).toBe(false)
    expect(cache.get('b')).toBe(2)
    expect(cache.get('c')).toBe(3)
    expect(cache.get('d')).toBe(4)
  })

  it('refreshes recency on get() and set() of an existing key', () => {
    const cache = new LruCache<string, string>(3)
    cache.set('a', '1')
    cache.set('b', '2')
    cache.set('c', '3')

    // Touch 'a' so 'b' becomes the oldest entry.
    expect(cache.get('a')).toBe('1')
    cache.set('d', '4')
    expect(cache.has('b')).toBe(false)
    expect(cache.has('a')).toBe(true)
    expect(cache.has('c')).toBe(true)
    expect(cache.has('d')).toBe(true)

    // Updating 'c' moves it to most recent, so 'a' is evicted next.
    cache.set('c', '3b')
    cache.set('e', '5')
    expect(cache.has('a')).toBe(false)
    expect(cache.get('c')).toBe('3b')
  })
})
