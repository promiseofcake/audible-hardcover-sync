import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react'
import type { ImportItem, ImportQueue } from '../types'
import { fetchImportQueue } from '../api'

export interface ImportQueueState {
  queue: ImportQueue | null
  byAsin: Map<string, ImportItem>
  // True when the last read failed; queue keeps the last one that worked.
  stale: boolean
  refresh: () => Promise<void>
}

export const activePollMs = 3000

export function queueActive(q: ImportQueue | null): boolean {
  return q !== null && q.queued + q.checking + q.running > 0
}

// useImportQueue reads the whole import queue for a page: once, again on
// refresh, and every few seconds while imports are waiting or running and
// the page is visible. Every part of the page shares this one read.
export function useImportQueue(): ImportQueueState {
  const [queue, setQueue] = useState<ImportQueue | null>(null)
  const [stale, setStale] = useState(false)
  // Each read gets a number, so a slow answer never replaces a newer one.
  const seq = useRef(0)

  const refresh = useCallback(() => {
    const mine = ++seq.current
    return fetchImportQueue()
      .then((q) => {
        if (mine !== seq.current) return
        setQueue(q)
        setStale(false)
      })
      .catch(() => {
        if (mine === seq.current) setStale(true)
      })
  }, [])

  useEffect(() => {
    refresh()
  }, [refresh])

  const active = queueActive(queue)
  useEffect(() => {
    if (!active && !stale) return
    let timer: number | undefined
    const start = () => {
      if (timer === undefined && !document.hidden) timer = window.setInterval(refresh, activePollMs)
    }
    const stop = () => {
      if (timer !== undefined) window.clearInterval(timer)
      timer = undefined
    }
    const onVisible = () => {
      if (document.hidden) {
        stop()
      } else {
        refresh()
        start()
      }
    }
    start()
    document.addEventListener('visibilitychange', onVisible)
    return () => {
      stop()
      document.removeEventListener('visibilitychange', onVisible)
    }
  }, [active, stale, refresh])

  const byAsin = useMemo(() => new Map((queue?.items ?? []).map((it) => [it.asin, it])), [queue])
  return { queue, byAsin, stale, refresh }
}

export const ImportQueueContext = createContext<ImportQueueState | null>(null)

export function useImportQueueContext(): ImportQueueState | null {
  return useContext(ImportQueueContext)
}
