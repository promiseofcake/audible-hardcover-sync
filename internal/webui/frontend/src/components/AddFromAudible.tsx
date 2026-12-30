import { useCallback, useEffect, useRef, useState } from 'react'
import type { ImportItem } from '../types'
import { cancelImport, fetchQueuedImport, hardcoverBookUrl, importFromAudible } from '../api'
import { Button } from './ui'

interface AddFromAudibleProps {
  asin: string
  // The Hardcover book to add the audiobook edition to. Without it,
  // Hardcover finds the book or creates it.
  hardcoverBookId?: number
  label: string
  // Called once when this book's import finishes and the audiobook is on
  // Hardcover.
  onAdded: (result: ImportItem) => void
  // Bumped by the page when it queued imports itself (Add all missing), so
  // this row picks up its place in the queue.
  refreshKey?: number
}

const pollMs = 4000

// AddFromAudible queues Hardcover's own Audible import for one book, which
// adds the audiobook edition, with Audible's narrator, length and cover, to
// Hardcover's shared catalog. It only runs when the user presses it. The
// queue is saved on the server and runs one import at a time, so the row
// shows where the book stands, also after a reload.
export default function AddFromAudible({ asin, hardcoverBookId, label, onAdded, refreshKey = 0 }: AddFromAudibleProps) {
  const [busy, setBusy] = useState(false)
  const [item, setItem] = useState<ImportItem | null>(null)
  const [error, setError] = useState<string | null>(null)
  // Only an import this row saw waiting or running reports onAdded, so an
  // old finished entry doesn't fire it again on a reload.
  const watching = useRef(false)
  // Bumped by each press, so a slower read from before it doesn't undo it.
  const pressed = useRef(0)
  const onAddedRef = useRef(onAdded)
  useEffect(() => {
    onAddedRef.current = onAdded
  }, [onAdded])

  const follow = useCallback((next: ImportItem | null) => {
    setItem(next)
    if (next === null) return
    if (next.status === 'queued' || next.status === 'running') {
      watching.current = true
    } else if (watching.current) {
      watching.current = false
      if (next.status === 'done') onAddedRef.current(next)
    }
  }, [])

  useEffect(() => {
    let cancelled = false
    const at = pressed.current
    fetchQueuedImport(asin)
      .then((it) => {
        if (!cancelled && at === pressed.current) follow(it)
      })
      .catch(() => {})
    return () => {
      cancelled = true
    }
  }, [asin, refreshKey, follow])

  const active = item?.status === 'queued' || item?.status === 'running'
  useEffect(() => {
    if (!active) return
    const timer = setInterval(() => {
      const at = pressed.current
      fetchQueuedImport(asin)
        .then((it) => {
          if (at === pressed.current) follow(it)
        })
        .catch(() => {})
    }, pollMs)
    return () => clearInterval(timer)
  }, [active, asin, follow])

  const add = async () => {
    pressed.current++
    setBusy(true)
    setError(null)
    try {
      follow(await importFromAudible(asin, hardcoverBookId))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const cancel = async () => {
    pressed.current++
    setBusy(true)
    setError(null)
    try {
      await cancelImport(asin)
      watching.current = false
      setItem(null)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      fetchQueuedImport(asin)
        .then(follow)
        .catch(() => {})
    } finally {
      setBusy(false)
    }
  }

  let waiting = 'Waiting to be added from Audible'
  if (item?.position) waiting += ` (#${item.position} in line)`
  if (item?.message) waiting = item.message

  return (
    <div className="flex flex-col gap-2 items-start">
      {item?.status === 'queued' && (
        <>
          <p className="text-sm text-muted" role="status">
            {waiting}.
          </p>
          <Button kind="secondary" busy={busy} onClick={cancel}>
            Don't add
          </Button>
        </>
      )}
      {item?.status === 'running' && (
        <p className="text-sm text-muted" role="status">
          {item.message ? `Adding it from Audible. ${item.message}.` : 'Adding it from Audible…'}
        </p>
      )}
      {item?.status === 'done' && (
        <p className="text-sm text-pine" role="status">
          {item.linked === false ? "Added to Hardcover, but Hardcover didn't link it to the Audible book." : 'Added to Hardcover.'}
        </p>
      )}
      {!active && item?.status !== 'done' && (
        <Button kind="secondary" busy={busy} onClick={add}>
          {item?.status === 'elsewhere' ? 'Check again' : item?.status === 'failed' ? 'Try again' : label}
        </Button>
      )}
      {item?.status === 'elsewhere' && (
        <div role="alert" className="text-sm rounded-lg px-3 py-2 bg-burgundy-soft text-burgundy flex flex-col gap-1">
          <p>{item.message}</p>
          {item.slug && (
            <a className="underline" href={hardcoverBookUrl(item.slug)} target="_blank" rel="noreferrer">
              Open the book it landed on ↗
            </a>
          )}
        </div>
      )}
      {item?.status === 'failed' && item.message && (
        <p role="alert" className="text-sm rounded-lg px-3 py-2 bg-burgundy-soft text-burgundy">
          {item.message}
        </p>
      )}
      {error !== null && (
        <p role="alert" className="text-sm rounded-lg px-3 py-2 bg-burgundy-soft text-burgundy">
          {error}
        </p>
      )}
    </div>
  )
}
