import { useEffect, useState } from 'react'
import type { AudibleImportResult } from '../types'
import { hardcoverBookUrl, importFromAudible } from '../api'
import { Button } from './ui'

interface AddFromAudibleProps {
  asin: string
  // The Hardcover book to add the audiobook edition to. Without it,
  // Hardcover finds the book or creates it.
  hardcoverBookId?: number
  label: string
  // True when the server says an import is already pending, after a reload.
  initiallyPending?: boolean
  onAdded: (result: AudibleImportResult) => void
}

const autoPollMs = 5000
const autoPollLimit = 60

// AddFromAudible runs Hardcover's own Audible import for one book, which
// adds the audiobook edition, with Audible's narrator, length and cover, to
// Hardcover's shared catalog. It only runs when the user presses it.
export default function AddFromAudible({ asin, hardcoverBookId, label, initiallyPending = false, onAdded }: AddFromAudibleProps) {
  const [busy, setBusy] = useState(false)
  // The server keeps a pending import and the book it started with, so
  // Check again needs nothing from here and survives a reload.
  const [pending, setPending] = useState(initiallyPending)
  const [error, setError] = useState<string | null>(null)
  // Where Hardcover put an import that didn't become this audiobook.
  const [elsewhere, setElsewhere] = useState<AudibleImportResult | null>(null)

  const [polls, setPolls] = useState(0)
  // The pending import this page started, so checks collect its outcome.
  const [operationId, setOperationId] = useState<string | undefined>(undefined)

  const run = async (check: boolean) => {
    setBusy(true)
    setError(null)
    try {
      const result = await importFromAudible(asin, hardcoverBookId, check, check ? operationId : undefined)
      if (result.status === 'pending') {
        setPending(true)
        if (result.operationId) setOperationId(result.operationId)
        setPolls((n) => n + 1)
      } else if (result.status === 'elsewhere') {
        setPending(false)
        setElsewhere(result)
      } else {
        setElsewhere(null)
        setPending(false)
        onAdded(result)
      }
    } catch (err) {
      // A failed import or check ends the wait: the server keeps any
      // import that may still be running, so pressing Add again only
      // checks it and never imports twice.
      setPending(false)
      setOperationId(undefined)
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  // While the import is pending, check on it every few seconds for about
  // five minutes, so its outcome shows without pressing Check again.
  useEffect(() => {
    if (!pending || busy || error !== null || polls === 0 || polls > autoPollLimit) return
    const timer = setTimeout(() => run(true), autoPollMs)
    return () => clearTimeout(timer)
    // run is recreated each render; polls drives the next check.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pending, busy, error, polls])

  return (
    <div className="flex flex-col gap-2 items-start">
      {pending ? (
        <>
          <p className="text-sm text-muted" role="status">
            Hardcover is still importing it from Audible. Check again in a minute.
          </p>
          <Button kind="secondary" busy={busy} onClick={() => run(true)}>
            Check again
          </Button>
        </>
      ) : (
        <Button kind="secondary" busy={busy} onClick={() => run(false)}>
          {label}
        </Button>
      )}
      {elsewhere !== null && (
        <div role="alert" className="text-sm rounded-lg px-3 py-2 bg-burgundy-soft text-burgundy flex flex-col gap-1">
          <p>{elsewhere.message}</p>
          {elsewhere.slug && (
            <a className="underline" href={hardcoverBookUrl(elsewhere.slug)} target="_blank" rel="noreferrer">
              Open the book it landed on ↗
            </a>
          )}
        </div>
      )}
      {error !== null && (
        <p role="alert" className="text-sm rounded-lg px-3 py-2 bg-burgundy-soft text-burgundy">
          {error}
        </p>
      )}
    </div>
  )
}
