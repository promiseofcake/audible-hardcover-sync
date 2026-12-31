import { useCallback, useEffect, useRef, useState } from 'react'
import type { AddMissingPreview, ImportItem, MissingEdition } from '../types'
import { addAllMissing, dismissMissingEdition, fetchMissingEditions, hardcoverBookUrl, previewAddMissing } from '../api'
import { useImportQueueContext } from '../hooks/useImportQueue'
import CoverThumb from '../components/CoverThumb'
import AddFromAudible from '../components/AddFromAudible'
import Toast from '../components/Toast'
import { Button, Notice } from '../components/ui'

interface EditionsPageProps {
  // Bumped by the page when imports finished, to reload the list.
  reloadKey?: number
  // Called with how many books are listed, once loaded.
  onLoaded?: (count: number) => void
}

// importActive reports whether an import of the book is waiting, sent or
// running, when Dismiss isn't offered.
function importActive(status: string | undefined): boolean {
  return status === 'queued' || status === 'checking' || status === 'running'
}

function plural(n: number, one: string, many: string): string {
  return `${n} ${n === 1 ? one : many}`
}

// previewSummary says what Add all missing would do, from the server's
// preview, for the user to confirm.
function previewSummary(p: AddMissingPreview): string[] {
  const none = p.books.filter((b) => !b.hasAudiobook).length
  const unlinked = p.books.length - none
  const lines: string[] = []
  if (none > 0) lines.push(`${plural(none, 'book has', 'books have')} no audiobook edition.`)
  if (unlinked > 0) lines.push(`${plural(unlinked, 'book has', 'books have')} an audiobook that isn't linked to your Audible copy.`)
  const left = [
    p.alreadyQueued > 0 && `${p.alreadyQueued} already waiting or being added`,
    p.pending > 0 && `${p.pending} sent before and still being checked`,
    p.elsewhere > 0 && `${p.elsewhere} that landed on another book before`,
    p.notWanted > 0 && `${p.notWanted} marked Not wanted`,
  ].filter(Boolean)
  if (left.length > 0) lines.push(`Left out: ${left.join(', ')}.`)
  return lines
}

// EditionsPage lists synced books whose audiobook edition Hardcover is
// missing, or hasn't linked to the Audible book, and offers Hardcover's
// Audible import to fill it in, one book or all of them.
export default function EditionsPage({ reloadKey = 0, onLoaded }: EditionsPageProps) {
  const queue = useImportQueueContext()
  const [books, setBooks] = useState<MissingEdition[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [toast, setToast] = useState<string | null>(null)
  const hideToast = useCallback(() => setToast(null), [])
  const onLoadedRef = useRef(onLoaded)
  useEffect(() => {
    onLoadedRef.current = onLoaded
  }, [onLoaded])

  const reload = useCallback(
    () =>
      fetchMissingEditions()
        .then((list) => {
          setBooks(list)
          setError(null)
          onLoadedRef.current?.(list.length)
        })
        .catch((err) => setError(err instanceof Error ? err.message : String(err))),
    [],
  )

  useEffect(() => {
    reload().finally(() => setLoading(false))
  }, [reload, reloadKey])

  // Add all missing shows the server's own list of what it would queue,
  // and queues exactly that list once confirmed.
  const [preview, setPreview] = useState<AddMissingPreview | null>(null)
  const [queueing, setQueueing] = useState(false)
  const openPreview = async () => {
    setQueueing(true)
    setError(null)
    try {
      setPreview(await previewAddMissing())
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setQueueing(false)
    }
  }
  const handleAddAll = async () => {
    if (preview === null) return
    setQueueing(true)
    setError(null)
    try {
      const res = await addAllMissing(preview.books)
      setPreview(null)
      let msg =
        res.added === 0
          ? 'Nothing was queued: those books changed since you looked, or are already waiting.'
          : `Queued ${plural(res.added, 'audiobook', 'audiobooks')} to add from Audible, one at a time.`
      if (res.added > 0 && res.skipped > 0) {
        msg += ` ${plural(res.skipped, 'book was', 'books were')} left out because ${res.skipped === 1 ? 'it' : 'they'} changed since you looked.`
      }
      setToast(msg)
      await queue?.refresh()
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
          <h2 className="font-serif font-semibold text-2xl">Audiobook editions to add</h2>
          {books.length > 1 && preview === null && (
            <Button kind="secondary" busy={queueing} onClick={openPreview}>
              Add all missing
            </Button>
          )}
        </div>
        {preview !== null && (
          <div className="mt-3 bg-panel border border-line rounded-xl p-4 flex flex-col gap-3 items-start" role="dialog" aria-label="Add all missing">
            {preview.books.length === 0 ? (
              <p className="text-sm">There's nothing to add right now.</p>
            ) : (
              <>
                <p className="text-sm font-semibold">
                  Add {plural(preview.books.length, 'audiobook', 'audiobooks')} from Audible? This changes Hardcover's
                  shared catalog, one import at a time.
                </p>
                <ul className="text-sm list-disc pl-5">
                  {previewSummary(preview).map((line) => (
                    <li key={line}>{line}</li>
                  ))}
                </ul>
                <p className="text-sm text-muted">
                  Only these books are queued, even if more show up meanwhile. You can stop any import that hasn't
                  been sent yet.
                </p>
              </>
            )}
            <div className="flex gap-2">
              {preview.books.length > 0 && (
                <Button busy={queueing} onClick={handleAddAll}>
                  Add {plural(preview.books.length, 'audiobook', 'audiobooks')}
                </Button>
              )}
              <Button kind="secondary" onClick={() => setPreview(null)}>
                Cancel
              </Button>
            </div>
          </div>
        )}
        <p className="text-sm text-muted mt-1 max-w-2xl">
          These books synced, but Hardcover has no audiobook edition linked to your Audible copy, so length and progress
          may come from another edition. Hardcover can add it from Audible, with the narrator, length and cover. That
          changes Hardcover's shared catalog, so it only happens when you press Add, and each book can be added once.
          Your Hardcover entry keeps its current edition; once the audiobook is added, Fix editions below can move it
          there.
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
          No missing audiobook editions found so far. Older books are checked about 10 per sync, so more can
          show up here after the next few syncs.
        </Notice>
      )}

      <ul className="flex flex-col gap-3">
        {books.map((book) => (
          <li key={book.asin} className="bg-panel border border-line rounded-xl p-4 flex gap-4 items-start min-w-0">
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
              <div className="flex flex-wrap gap-2 items-start min-w-0">
                <AddFromAudible
                  asin={book.asin}
                  hardcoverBookId={book.hardcoverBookId}
                  label="Add from Audible"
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
                {!importActive(queue?.byAsin.get(book.asin)?.status) && (
                  <Button kind="secondary" onClick={() => handleDismiss(book)}>
                    Dismiss
                  </Button>
                )}
              </div>
            </div>
          </li>
        ))}
      </ul>

      {toast !== null && <Toast message={toast} onDone={hideToast} />}
    </div>
  )
}
