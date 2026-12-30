import { useEffect, useRef, useState } from 'react'
import type { ImportItem } from '../types'
import { cancelImport, hardcoverBookUrl, importFromAudible } from '../api'
import { useImportQueueContext } from '../hooks/useImportQueue'
import { Button } from './ui'

interface AddFromAudibleProps {
  asin: string
  // The Hardcover book to add the audiobook edition to. Without it,
  // Hardcover finds the book or creates it.
  hardcoverBookId?: number
  label: string
  // Called once when an import this row saw waiting or running finishes
  // and the audiobook is on Hardcover.
  onAdded: (result: ImportItem) => void
}

function isActive(it: ImportItem | null | undefined): boolean {
  return it?.status === 'queued' || it?.status === 'checking' || it?.status === 'running'
}

// AddFromAudible queues Hardcover's own Audible import for one book, which
// adds the audiobook edition, with Audible's narrator, length and cover, to
// Hardcover's shared catalog. It only runs when the user presses it. The
// queue is saved on the server and runs one import at a time; the row
// shows where the book stands from the page's one read of the queue.
export default function AddFromAudible({ asin, hardcoverBookId, label, onAdded }: AddFromAudibleProps) {
  const queue = useImportQueueContext()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  // What this row's own press answered, until the page's queue read has it.
  const [pressed, setPressed] = useState<ImportItem | null>(null)
  const [dropped, setDropped] = useState(false)

  const fromQueue = queue?.byAsin.get(asin) ?? null
  // Once the page's read has the book, it speaks for the row: an entry
  // cleared from the list later shows the Add button again.
  if (fromQueue !== null && pressed !== null) setPressed(null)
  let item: ImportItem | null = fromQueue ?? pressed
  if (dropped && fromQueue === null) item = null

  // Report an import this row saw waiting or running once it is added.
  const sawActive = useRef(false)
  const onAddedRef = useRef(onAdded)
  useEffect(() => {
    onAddedRef.current = onAdded
  }, [onAdded])
  useEffect(() => {
    if (isActive(item)) {
      sawActive.current = true
    } else if (sawActive.current && item !== null) {
      sawActive.current = false
      if (item.status === 'done') onAddedRef.current(item)
    }
  }, [item])

  const add = async () => {
    setBusy(true)
    setError(null)
    try {
      setPressed(await importFromAudible(asin, hardcoverBookId))
      setDropped(false)
      await queue?.refresh()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const cancel = async () => {
    setBusy(true)
    setError(null)
    try {
      await cancelImport(asin)
      sawActive.current = false
      setPressed(null)
      setDropped(true)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      await queue?.refresh()
      setBusy(false)
    }
  }

  // What the row says about the book's import: a short label in a pill,
  // and a line with the detail.
  let label_: string | null = null
  let detail: string | undefined
  let tone: 'busy' | 'ok' = 'busy'
  switch (item?.status) {
    case 'queued':
      label_ = item.position ? `Waiting to add · #${item.position} in line` : 'Waiting to add'
      detail = item.message
      break
    case 'checking':
      label_ = 'Sent to Hardcover'
      detail = item.message ?? 'Checking again shortly'
      break
    case 'running':
      label_ = 'Adding from Audible'
      detail = item.message
      break
    case 'done':
      label_ = 'Added to Hardcover'
      tone = 'ok'
      if (item.linked === false) detail = "Hardcover didn't link it to the Audible book"
      break
  }

  const wide = label_ !== null || error !== null || item?.status === 'failed' || item?.status === 'elsewhere'

  return (
    // With a status or a message the row takes a line of its own, so the
    // buttons next to it wrap below rather than off a narrow screen.
    <div className={`flex flex-col gap-2 items-start min-w-0 ${wide ? 'basis-full' : ''}`}>
      {label_ !== null && (
        <div role="status" className="flex flex-col gap-1 min-w-0">
          <span
            className={`inline-flex items-center gap-2 self-start rounded-full border px-3 py-1 text-sm font-semibold ${
              tone === 'ok' ? 'border-pine bg-pine-soft text-pine-text' : 'border-line bg-paper text-ink'
            }`}
          >
            <span
              aria-hidden="true"
              className={`size-2 rounded-full ${tone === 'ok' ? 'bg-pine' : 'bg-pine animate-pulse'}`}
            />
            {label_}
          </span>
          {detail && <span className="text-sm text-muted break-words">{detail}.</span>}
        </div>
      )}
      {item?.status === 'queued' && (
        <Button kind="secondary" busy={busy} onClick={cancel}>
          Don't add
        </Button>
      )}
      {!isActive(item) && item?.status !== 'done' && (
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
