import type { ImportItem, ImportQueue } from './types'

// queueOf builds an import queue answer from its items, with the counts.
export function queueOf(items: ImportItem[]): ImportQueue {
  const n = (s: ImportItem['status']) => items.filter((it) => it.status === s).length
  return {
    items,
    queued: n('queued'),
    checking: n('checking'),
    running: n('running'),
    done: n('done'),
    elsewhere: n('elsewhere'),
    failed: n('failed'),
  }
}
