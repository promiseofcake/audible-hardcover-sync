import { useCallback, useEffect, useState } from 'react'
import type { EditionFix, EditionFixes, EditionFixPreview } from '../types'
import {
  cancelEditionFixes,
  clearEditionFixes,
  fetchEditionFixes,
  hardcoverBookUrl,
  previewEditionFixes,
  putBackEdition,
  queueEditionFixes,
} from '../api'
import Toast from '../components/Toast'
import { Button, Notice } from '../components/ui'
import { errorMessage } from '../components/uiStyles'

const POLL_MS = 3000

function plural(n: number, one: string, many: string): string {
  return `${n} ${n === 1 ? one : many}`
}

// fromLabel names the edition a book is on now.
function fromLabel(b: EditionFix): string {
  if (b.fromEditionId === null) return 'No edition'
  return b.fromAudiobook ? 'Another audiobook edition' : 'Print or ebook edition'
}

const statusLabel: Record<NonNullable<EditionFix['status']>, string> = {
  queued: 'Waiting',
  running: 'Moving',
  done: 'Moved',
  skipped: 'Left alone',
  failed: "Didn't move",
  restored: 'Put back',
}

function statusTone(status: EditionFix['status']): string {
  switch (status) {
    case 'done':
      return 'bg-pine-soft text-pine-text'
    case 'failed':
      return 'bg-burgundy-soft text-burgundy'
    default:
      return 'bg-paper text-muted'
  }
}

function BookLine({ book }: { book: EditionFix }) {
  return (
    <div className="min-w-0">
      <p className="text-sm font-semibold break-words">
        {book.slug ? (
          <a className="underline" href={hardcoverBookUrl(book.slug)} target="_blank" rel="noreferrer">
            {book.title || book.asin}
          </a>
        ) : (
          book.title || book.asin
        )}
        {book.author && <span className="font-normal text-muted"> · {book.author}</span>}
      </p>
      <p className="text-sm text-muted">
        {fromLabel(book)} → Audible audiobook{!book.created && ' · was on your shelf before the app'}
      </p>
    </div>
  )
}

// FixEditionsPage finds books on the user's Hardcover shelf that aren't on
// the audiobook edition linked to their Audible copy, which older syncs
// could leave on a print or ebook edition, and moves the ones the user
// confirms. Only the user's own entries change, one book at a time, and
// each move can be put back.
export default function FixEditionsPage() {
  const [fixes, setFixes] = useState<EditionFixes | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [toast, setToast] = useState<string | null>(null)
  const hideToast = useCallback(() => setToast(null), [])

  const reload = useCallback(
    () =>
      fetchEditionFixes()
        .then((f) => {
          setFixes(f)
          return f
        })
        .catch((err) => {
          setError(errorMessage(err))
          return null
        }),
    [],
  )
  useEffect(() => {
    void reload()
  }, [reload])

  // Follow the moves while any wait or run.
  const active = fixes !== null && fixes.queued + fixes.running > 0
  useEffect(() => {
    if (!active) return
    const timer = window.setInterval(() => {
      if (document.visibilityState === 'visible') void reload()
    }, POLL_MS)
    return () => window.clearInterval(timer)
  }, [active, reload])

  const [preview, setPreview] = useState<EditionFixPreview | null>(null)
  const [includeOwn, setIncludeOwn] = useState(false)
  const [busy, setBusy] = useState(false)
  const openPreview = async (own: boolean) => {
    setBusy(true)
    setError(null)
    try {
      setPreview(await previewEditionFixes(own))
      setIncludeOwn(own)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }
  const handleMove = async () => {
    if (preview === null) return
    setBusy(true)
    setError(null)
    try {
      const res = await queueEditionFixes(preview.books)
      setPreview(null)
      let msg =
        res.added === 0
          ? 'Nothing was moved: those books changed since you looked.'
          : `Moving ${plural(res.added, 'book', 'books')} to the audiobook edition, one at a time.`
      if (res.added > 0 && res.skipped > 0) {
        msg += ` ${plural(res.skipped, 'book was', 'books were')} left out because ${res.skipped === 1 ? 'it' : 'they'} changed since you looked.`
      }
      setToast(msg)
      await reload()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  const act = async (fn: () => Promise<unknown>, done?: string) => {
    setError(null)
    try {
      await fn()
      if (done) setToast(done)
    } catch (err) {
      setError(errorMessage(err))
    }
    await reload()
  }

  const items = fixes?.items ?? []
  const finished = fixes !== null && fixes.skipped + fixes.failed + fixes.restored > 0

  return (
    <div>
      <header className="mb-6">
        <div className="flex items-baseline justify-between gap-3 flex-wrap">
          <h2 className="font-serif font-semibold text-2xl">Fix editions</h2>
          {preview === null && (
            <Button kind="secondary" busy={busy} onClick={() => openPreview(false)}>
              Find books to fix
            </Button>
          )}
        </div>
        <p className="text-sm text-muted mt-1 max-w-2xl">
          Books synced before the app could tell which edition is your Audible audiobook may sit on a print or ebook
          edition on your Hardcover shelf. This moves them, with their reads, to the audiobook edition linked to your
          Audible copy. Only your own shelf changes, never Hardcover's catalog, and you can put any book back.
        </p>
        {preview !== null && (
          <div
            className="mt-3 bg-panel border border-line rounded-xl p-4 flex flex-col gap-3 items-start min-w-0"
            role="dialog"
            aria-label="Fix editions"
          >
            <label className="text-sm flex gap-2 items-center">
              <input
                type="checkbox"
                checked={includeOwn}
                disabled={busy}
                onChange={(e) => void openPreview(e.target.checked)}
              />
              Include books that were on my shelf before the app
            </label>
            {preview.books.length === 0 ? (
              <p className="text-sm">
                No books to move.
                {preview.ownHidden > 0 &&
                  ` ${plural(preview.ownHidden, 'book', 'books')} from your own entries ${preview.ownHidden === 1 ? 'is' : 'are'} left out.`}
              </p>
            ) : (
              <>
                <p className="text-sm font-semibold">
                  Move {plural(preview.books.length, 'book', 'books')} to the audiobook edition? Nothing changes until
                  you press Move.
                </p>
                {preview.ownHidden > 0 && (
                  <p className="text-sm text-muted">
                    {plural(preview.ownHidden, 'book', 'books')} from your own entries {preview.ownHidden === 1 ? 'is' : 'are'}{' '}
                    left out.
                  </p>
                )}
                <ul className="flex flex-col gap-2 w-full max-h-96 overflow-y-auto">
                  {preview.books.map((b) => (
                    <li key={b.asin} className="border-t border-line pt-2">
                      <BookLine book={b} />
                    </li>
                  ))}
                </ul>
                <p className="text-sm text-muted">
                  Only these books move, even if more show up meanwhile. Reads you put on another edition stay where
                  they are.
                </p>
              </>
            )}
            <div className="flex gap-2 flex-wrap">
              {preview.books.length > 0 && (
                <Button busy={busy} onClick={handleMove}>
                  Move {plural(preview.books.length, 'book', 'books')}
                </Button>
              )}
              <Button kind="secondary" onClick={() => setPreview(null)}>
                Cancel
              </Button>
            </div>
          </div>
        )}
      </header>

      {error !== null && (
        <div className="mb-6">
          <Notice kind="error">{error}</Notice>
        </div>
      )}

      {items.length > 0 && (
        <>
          {(fixes!.queued > 0 || finished) && (
            <div className="flex gap-2 flex-wrap mb-3">
              {fixes!.queued > 0 && (
                <Button kind="secondary" onClick={() => act(cancelEditionFixes, 'Stopped the moves that were waiting.')}>
                  Stop waiting moves
                </Button>
              )}
              {finished && (
                <Button kind="secondary" onClick={() => act(clearEditionFixes)}>
                  Clear finished
                </Button>
              )}
            </div>
          )}
          <ul className="flex flex-col gap-3">
            {items.map((b) => (
              <li key={b.asin} className="bg-panel border border-line rounded-xl p-4 flex flex-wrap gap-3 items-start justify-between min-w-0">
                <div className="min-w-0 flex-1 basis-64">
                  <BookLine book={b} />
                  {b.message && b.status !== 'done' && <p className="text-sm text-muted mt-1">{b.message}</p>}
                  {b.message && b.status === 'done' && b.message !== 'Moved to the audiobook edition' && (
                    <p className="text-sm text-muted mt-1">{b.message}</p>
                  )}
                </div>
                <div className="flex gap-2 items-center flex-wrap">
                  {b.status && (
                    <span className={`text-xs font-semibold rounded-full px-2.5 py-1 ${statusTone(b.status)}`}>
                      {statusLabel[b.status]}
                    </span>
                  )}
                  {b.status === 'done' && b.fromEditionId !== null && (
                    <Button
                      kind="secondary"
                      onClick={() => act(() => putBackEdition(b.asin), `Put “${b.title}” back on its earlier edition.`)}
                    >
                      Put back
                    </Button>
                  )}
                </div>
              </li>
            ))}
          </ul>
        </>
      )}
      {toast !== null && <Toast message={toast} onDone={hideToast} />}
    </div>
  )
}
