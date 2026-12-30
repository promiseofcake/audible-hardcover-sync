import { useState } from 'react'
import type { AudibleImportResult } from '../types'
import { importFromAudible } from '../api'
import { Button } from './ui'

interface AddFromAudibleProps {
  asin: string
  // The Hardcover book to add the audiobook edition to. Without it,
  // Hardcover finds the book or creates it.
  hardcoverBookId?: number
  label: string
  onAdded: (result: AudibleImportResult) => void
}

// AddFromAudible runs Hardcover's own Audible import for one book, which
// adds the audiobook edition, with Audible's narrator, length and cover, to
// Hardcover's shared catalog. It only runs when the user presses it.
export default function AddFromAudible({ asin, hardcoverBookId, label, onAdded }: AddFromAudibleProps) {
  const [busy, setBusy] = useState(false)
  const [pending, setPending] = useState(false)
  // The book the server anchored a pending import to, so Check again
  // checks against the same book.
  const [anchor, setAnchor] = useState<number | undefined>(hardcoverBookId)
  const [error, setError] = useState<string | null>(null)

  const run = async (check: boolean) => {
    setBusy(true)
    setError(null)
    try {
      const result = await importFromAudible(asin, check ? anchor : hardcoverBookId, check)
      if (result.status === 'pending') {
        setAnchor(result.hardcoverBookId || hardcoverBookId)
        setPending(true)
      } else {
        setPending(false)
        onAdded(result)
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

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
      {error !== null && (
        <p role="alert" className="text-sm rounded-lg px-3 py-2 bg-burgundy-soft text-burgundy">
          {error}
        </p>
      )}
    </div>
  )
}
