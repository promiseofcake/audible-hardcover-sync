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
  retryEditionFix,
} from '../api'
import { firstBatch, plural } from './fixEditions'
import Toast from '../components/Toast'
import { Button, Notice } from '../components/ui'
import { errorMessage } from '../components/uiStyles'

const POLL_MS = 3000

// fromLabel names the edition a book was on before the move.
function fromLabel(b: EditionFix): string {
  if (b.fromEditionId === null) return 'No edition'
  switch (b.fromFormat) {
    case 'audiobook':
      return 'Other audiobook'
    case 'other':
      return 'Print or ebook'
    default:
      return 'Earlier edition'
  }
}

const statusLabel: Record<NonNullable<EditionFix['status']>, string> = {
  queued: 'Waiting',
  running: 'Moving',
  done: 'Moved',
  partial: 'Needs attention',
  skipped: 'Skipped',
  failed: "Didn't move",
  restored: 'Put back',
}

function statusTone(status: EditionFix['status']): string {
  switch (status) {
    case 'done':
      return 'bg-pine-soft text-pine-text'
    case 'partial':
      return 'bg-gold/20 text-gold'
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
        {fromLabel(book)} → Audiobook{!book.created && ' · added by you'}
      </p>
    </div>
  )
}

type Working = { asin: string; what: 'putBack' | 'retry' }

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
  // selected holds the ASINs that the next Move sends.
  const [selected, setSelected] = useState<Set<string>>(new Set())
  const [busy, setBusy] = useState(false)
  const openPreview = async (own: boolean) => {
    setBusy(true)
    setError(null)
    try {
      const p = await previewEditionFixes(own)
      setPreview(p)
      setIncludeOwn(own)
      setSelected(new Set(firstBatch(p.books, p.batchLimit, own).map((b) => b.asin)))
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }
  const chosen = preview?.books.filter((b) => selected.has(b.asin)) ?? []
  const fits =
    preview !== null &&
    chosen.length <= preview.batchLimit &&
    firstBatch(chosen, preview.batchLimit, includeOwn).length === chosen.length
  const toggle = (asin: string) =>
    setSelected((cur) => {
      const next = new Set(cur)
      if (next.has(asin)) next.delete(asin)
      else next.add(asin)
      return next
    })

  const handleMove = async () => {
    if (preview === null || chosen.length === 0 || !fits) return
    setBusy(true)
    setError(null)
    try {
      const res = await queueEditionFixes(chosen, includeOwn)
      setPreview(null)
      let msg =
        res.added === 0
          ? 'Nothing was moved: those books changed since you looked.'
          : `Moving ${plural(res.added, 'book', 'books')}.`
      if (res.added > 0 && res.skipped > 0) {
        msg += ` ${plural(res.skipped, 'book', 'books')} changed since you looked and ${res.skipped === 1 ? 'was' : 'were'} skipped.`
      }
      setToast(msg)
      await reload()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  // working names the book whose Put back or Retry is under way.
  const [working, setWorking] = useState<Working | null>(null)
  const act = async (w: Working | null, fn: () => Promise<unknown>, done?: string) => {
    setError(null)
    setWorking(w)
    try {
      await fn()
      if (done) setToast(done)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setWorking(null)
    }
    await reload()
  }
  const isWorking = (asin: string, what: Working['what']) => working?.asin === asin && working.what === what

  const items = fixes?.items ?? []
  const finished = fixes !== null && fixes.skipped + fixes.failed + fixes.restored > 0
  const count = preview?.books.length ?? 0
  const batch = preview === null ? 0 : firstBatch(preview.books, preview.batchLimit, includeOwn).length
  const noEdition = preview?.noEdition ?? []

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
          Switches books on your Hardcover shelf to the audiobook edition of your Audible copy. Put back undoes it.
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
              Also show books I added myself
            </label>
            {count === 0 ? (
              <p className="text-sm">Nothing to fix.</p>
            ) : (
              <>
                <p className="text-sm font-semibold">{plural(count, 'book is', 'books are')} not on the audiobook edition.</p>
                {count > batch && (
                  <p className="text-sm">The first {batch.toLocaleString()} are ticked. Do the rest in a second round.</p>
                )}
                <ul className="flex flex-col gap-2 w-full max-h-96 overflow-y-auto">
                  {preview.books.map((b) => (
                    <li key={b.asin} className="border-t border-line pt-2 flex gap-2 items-start">
                      <input
                        type="checkbox"
                        className="mt-1"
                        aria-label={`Move ${b.title || b.asin}`}
                        checked={selected.has(b.asin)}
                        onChange={() => toggle(b.asin)}
                      />
                      <BookLine book={b} />
                    </li>
                  ))}
                </ul>
                {!fits && <p className="text-sm text-burgundy">Tick at most {batch.toLocaleString()} books.</p>}
              </>
            )}
            {noEdition.length > 0 && (
              <div className="text-sm w-full">
                <p>Skipped, no edition set: pick one on Hardcover.</p>
                <ul className="mt-1 text-muted">
                  {noEdition.map((b) => (
                    <li key={b.asin}>{b.title || b.asin}</li>
                  ))}
                </ul>
              </div>
            )}
            <div className="flex gap-2 flex-wrap">
              {count > 0 && (
                <Button busy={busy} disabled={chosen.length === 0 || !fits} onClick={handleMove}>
                  Move {plural(chosen.length, 'book', 'books')}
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
                <Button kind="secondary" onClick={() => act(null, cancelEditionFixes, 'Stopped.')}>
                  Stop
                </Button>
              )}
              {finished && (
                <Button kind="secondary" onClick={() => act(null, clearEditionFixes)}>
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
                  {b.message && <p className="text-sm text-muted mt-1">{b.message}</p>}
                </div>
                <div className="flex gap-2 items-center flex-wrap">
                  {b.status && (
                    <span className={`text-xs font-semibold rounded-full px-2.5 py-1 ${statusTone(b.status)}`}>
                      {isWorking(b.asin, 'putBack') ? 'Putting back' : statusLabel[b.status]}
                    </span>
                  )}
                  {b.status === 'partial' && (
                    <Button
                      kind="secondary"
                      busy={isWorking(b.asin, 'retry')}
                      onClick={() =>
                        act({ asin: b.asin, what: 'retry' }, () => retryEditionFix(b.asin), 'Trying again.')
                      }
                    >
                      Retry
                    </Button>
                  )}
                  {(b.status === 'done' || b.status === 'partial') && b.fromEditionId !== null && (
                    <Button
                      kind="secondary"
                      busy={isWorking(b.asin, 'putBack')}
                      onClick={() =>
                        act(
                          { asin: b.asin, what: 'putBack' },
                          () => putBackEdition(b.asin),
                          'Put back.',
                        )
                      }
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
