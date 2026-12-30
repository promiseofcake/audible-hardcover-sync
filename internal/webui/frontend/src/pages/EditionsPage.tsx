import { useCallback, useEffect, useState } from 'react'
import type { ImportItem, MissingEdition } from '../types'
import { addAllMissing, dismissMissingEdition, fetchMissingEditions, hardcoverBookUrl } from '../api'
import CoverThumb from '../components/CoverThumb'
import AddFromAudible from '../components/AddFromAudible'
import Toast from '../components/Toast'
import { Button, Notice } from '../components/ui'

interface EditionsPageProps {
  // Bumped by the page when imports finished, to reload the list.
  reloadKey?: number
  // Called after Add all missing queued imports.
  onQueued?: () => void
}

// EditionsPage lists synced books whose audiobook edition Hardcover is
// missing, or hasn't linked to the Audible book, and offers Hardcover's
// Audible import to fill it in, one book or all of them.
export default function EditionsPage({ reloadKey = 0, onQueued }: EditionsPageProps) {
  const [books, setBooks] = useState<MissingEdition[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [toast, setToast] = useState<string | null>(null)
  const hideToast = useCallback(() => setToast(null), [])

  const reload = useCallback(
    () =>
      fetchMissingEditions()
        .then(setBooks)
        .catch((err) => setError(err instanceof Error ? err.message : String(err))),
    [],
  )

  useEffect(() => {
    reload().finally(() => setLoading(false))
  }, [reload, reloadKey])

  // Add all missing asks once before it queues anything.
  const [confirmAll, setConfirmAll] = useState(false)
  const [queueing, setQueueing] = useState(false)
  const [queuedKey, setQueuedKey] = useState(0)
  const addable = books.filter((b) => !b.importPending).length
  const handleAddAll = async () => {
    setQueueing(true)
    setError(null)
    try {
      const res = await addAllMissing()
      setConfirmAll(false)
      setToast(
        res.added === 0
          ? 'Those audiobooks are already waiting to be added.'
          : `Queued ${res.added} ${res.added === 1 ? 'audiobook' : 'audiobooks'} to add from Audible, one at a time.`,
      )
      setQueuedKey((k) => k + 1)
      onQueued?.()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setQueueing(false)
    }
  }

  const handleAdded = async (book: MissingEdition, result: ImportItem) => {
    setToast(
      result.linked === false
        ? `Added the audiobook of “${book.title}”, but Hardcover didn't link it to the Audible book.`
        : `Added the audiobook of “${book.title}” to Hardcover.`,
    )
    await reload()
  }

  const handleDismiss = async (book: MissingEdition) => {
    try {
      await dismissMissingEdition(book.asin)
      await reload()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  return (
    <div>
      <header className="mb-6">
        <div className="flex items-baseline justify-between gap-3 flex-wrap">
          <h2 className="font-serif font-semibold text-2xl">No audiobook on Hardcover</h2>
          {addable > 1 && !confirmAll && (
            <Button kind="secondary" onClick={() => setConfirmAll(true)}>
              Add all missing ({addable})
            </Button>
          )}
        </div>
        {confirmAll && (
          <div className="mt-3 bg-panel border border-line rounded-xl p-4 flex flex-col gap-3 items-start" role="dialog" aria-label="Add all missing">
            <p className="text-sm">
              This adds {addable} audiobooks to Hardcover's shared catalog from Audible, one at a time. You can stop
              the rest at any point. Add them?
            </p>
            <div className="flex gap-2">
              <Button busy={queueing} onClick={handleAddAll}>
                Add {addable} audiobooks
              </Button>
              <Button kind="secondary" onClick={() => setConfirmAll(false)}>
                Cancel
              </Button>
            </div>
          </div>
        )}
        <p className="text-sm text-muted mt-1 max-w-2xl">
          These books synced, but Hardcover has no audiobook edition linked to your Audible copy, so length and progress
          may come from another edition. Hardcover can add it from Audible, with the narrator, length and cover. That
          changes Hardcover's shared catalog, so it only happens when you press Add, and each book can be added once.
          Your Hardcover entry keeps its current edition.
        </p>
      </header>

      {error !== null && (
        <div className="mb-6">
          <Notice kind="error">{error}</Notice>
        </div>
      )}
      {loading && <p className="text-muted text-sm">Loading…</p>}
      {!loading && books.length === 0 && error === null && (
        <Notice kind="info">
          No books are missing their audiobook edition so far. Older books are checked about 10 per sync, so more can
          show up here after the next few syncs.
        </Notice>
      )}

      <ul className="flex flex-col gap-3">
        {books.map((book) => (
          <li key={book.asin} className="bg-panel border border-line rounded-xl p-4 flex gap-4 items-start">
            <CoverThumb title={book.title || book.asin} coverUrl={book.coverUrl} />
            <div className="min-w-0 flex-1 flex flex-col gap-3">
              <div>
                <p className="font-serif font-semibold break-words">{book.title || book.asin}</p>
                <p className="text-sm text-muted">{book.author}</p>
                <p className="text-sm text-muted mt-1">
                  {book.hasAudiobook
                    ? "Hardcover's audiobook edition isn't linked to this Audible book."
                    : 'Hardcover has no audiobook edition of this book.'}
                </p>
              </div>
              <div className="flex flex-wrap gap-2 items-start">
                <AddFromAudible
                  asin={book.asin}
                  hardcoverBookId={book.hardcoverBookId}
                  label="Add from Audible"
                  refreshKey={queuedKey}
                  onAdded={(result) => handleAdded(book, result)}
                />
                {book.slug && (
                  <a
                    href={hardcoverBookUrl(book.slug)}
                    target="_blank"
                    rel="noreferrer"
                    className="text-sm font-semibold rounded-lg px-4 py-2.5 sm:py-2 border border-line bg-paper hover:border-pine"
                  >
                    View on Hardcover
                  </a>
                )}
                <Button kind="secondary" onClick={() => handleDismiss(book)}>
                  Dismiss
                </Button>
              </div>
            </div>
          </li>
        ))}
      </ul>

      {toast !== null && <Toast message={toast} onDone={hideToast} />}
    </div>
  )
}
