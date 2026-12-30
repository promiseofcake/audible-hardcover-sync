import type { EditionFix } from '../types'
import { editionFixBody } from '../api'

export function plural(n: number, one: string, many: string): string {
  return `${n.toLocaleString()} ${n === 1 ? one : many}`
}

// MAX_BODY_BYTES keeps one confirm well inside the 256 KiB the server
// accepts, whatever the count limit.
export const MAX_BODY_BYTES = 200_000

// firstBatch is the longest start of books that one confirm can carry:
// at most limit books, in a request of at most maxBytes.
export function firstBatch(books: EditionFix[], limit: number, includeOwn: boolean, maxBytes = MAX_BODY_BYTES): EditionFix[] {
  let n = Math.min(books.length, limit)
  while (n > 0 && editionFixBody(books.slice(0, n), includeOwn).length > maxBytes) {
    n = Math.floor(n * 0.9)
  }
  return books.slice(0, n)
}

// partialLine says what a part-done move left, in plain words.
export function partialLine(b: EditionFix): string {
  const pending = b.pendingReads ?? 0
  if (pending === 0) return 'The move stopped part way.'
  const total = pending + (b.movedReads ?? 0)
  return `The book moved to its audiobook edition, but ${pending} of ${plural(total, 'read', 'reads')} still ${pending === 1 ? 'needs' : 'need'} updating.`
}

