import { useCallback, useEffect, useRef, useState } from 'react'
import type { ImportQueue } from '../types'
import { cancelImports, clearImports, fetchImportQueue, hardcoverBookUrl } from '../api'
import { Button } from './ui'

interface ImportQueuePanelProps {
  // Bumped when imports were queued, to load the queue at once.
  refreshKey?: number
  // Called when the count of finished imports changes, so the page can
  // reload the books they changed.
  onFinished?: () => void
}

const activePollMs = 3000

// ImportQueuePanel shows the saved import queue: how far it has got, what
// is running, and imports that failed or landed on another book. It hides
// when the queue is empty.
export default function ImportQueuePanel({ refreshKey = 0, onFinished }: ImportQueuePanelProps) {
  const [queue, setQueue] = useState<ImportQueue | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const load = useCallback(
    () =>
      fetchImportQueue()
        .then(setQueue)
        .catch(() => {}),
    [],
  )

  useEffect(() => {
    load()
  }, [load, refreshKey])

  const active = (queue?.queued ?? 0) + (queue?.running ?? 0) > 0
  useEffect(() => {
    if (!active) return
    const timer = setInterval(load, activePollMs)
    return () => clearInterval(timer)
  }, [active, load])

  const finished = queue === null ? 0 : queue.done + queue.elsewhere + queue.failed
  const seenFinished = useRef<number | null>(null)
  useEffect(() => {
    if (queue === null) return
    if (seenFinished.current !== null && finished > seenFinished.current) onFinished?.()
    seenFinished.current = finished
  }, [queue, finished, onFinished])

  const act = async (fn: () => Promise<void>) => {
    setBusy(true)
    setError(null)
    try {
      await fn()
      await load()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  if (queue === null || queue.items.length === 0) return null
  const total = queue.items.length
  const running = queue.items.find((it) => it.status === 'running')
  const problems = queue.items.filter((it) => it.status === 'failed' || it.status === 'elsewhere')

  return (
    <section className="bg-panel border border-line rounded-xl p-4 sm:p-5 mb-8" aria-label="Imports from Audible">
      <div className="flex items-baseline justify-between gap-3 flex-wrap mb-3">
        <h2 className="font-serif font-semibold text-lg">
          {active ? `Adding from Audible: ${finished} of ${total} done` : `Added from Audible: ${queue.done} of ${total}`}
        </h2>
        <div className="flex gap-2">
          {queue.queued > 0 && (
            <Button kind="secondary" busy={busy} onClick={() => act(cancelImports)}>
              Stop the rest
            </Button>
          )}
          {finished > 0 && (
            <Button kind="secondary" busy={busy} onClick={() => act(clearImports)}>
              Clear finished
            </Button>
          )}
        </div>
      </div>
      <div
        className="h-2 rounded-full bg-paper border border-line overflow-hidden mb-3"
        role="progressbar"
        aria-valuemin={0}
        aria-valuemax={total}
        aria-valuenow={finished}
      >
        <div className="h-full bg-pine transition-all" style={{ width: `${(finished / total) * 100}%` }} />
      </div>
      <p className="text-sm text-muted" role="status">
        {running
          ? `Now adding “${running.title || running.asin}”${running.message ? `. ${running.message}` : ''}.`
          : active
            ? `${queue.queued} waiting.`
            : 'Nothing left to add.'}
        {active && running && queue.queued > 0 ? ` ${queue.queued} more waiting.` : ''}
        {' '}One import runs at a time, and the queue carries on if the app restarts.
      </p>
      {problems.length > 0 && (
        <ul className="mt-3 flex flex-col gap-2">
          {problems.map((it) => (
            <li key={it.asin} className="text-sm rounded-lg px-3 py-2 bg-burgundy-soft text-burgundy">
              <span className="font-semibold">{it.title || it.asin}:</span> {it.message}
              {it.status === 'elsewhere' && it.slug && (
                <>
                  {' '}
                  <a className="underline" href={hardcoverBookUrl(it.slug)} target="_blank" rel="noreferrer">
                    Open the book it landed on ↗
                  </a>
                </>
              )}
            </li>
          ))}
        </ul>
      )}
      {error !== null && (
        <p role="alert" className="mt-3 text-sm rounded-lg px-3 py-2 bg-burgundy-soft text-burgundy">
          {error}
        </p>
      )}
    </section>
  )
}
