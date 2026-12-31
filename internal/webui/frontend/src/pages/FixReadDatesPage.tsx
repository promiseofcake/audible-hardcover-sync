import { useCallback, useEffect, useState } from 'react'
import type { ReadDateFix, ReadDateFixes, ReadDatePreview } from '../types'
import {
  cancelReadDateFixes,
  clearReadDateFixes,
  fetchReadDateFixes,
  hardcoverBookUrl,
  previewReadDateFixes,
  putBackReadDates,
  queueReadDateFixes,
} from '../api'
import { plural } from './fixEditions'
import Toast from '../components/Toast'
import { Button, Notice } from '../components/ui'
import { errorMessage } from '../components/uiStyles'

const POLL_MS = 3000

// dates shows a read's start and finish, with a dash for none.
function dates(started: string, finished: string): string {
  if (!started && !finished) return 'No dates'
  return `${started || '–'} to ${finished || '–'}`
}

const statusLabel: Record<NonNullable<ReadDateFix['status']>, string> = {
  queued: 'Waiting',
  running: 'Changing',
  done: 'Changed',
  skipped: 'Skipped',
  failed: "Didn't change",
  restored: 'Put back',
}

function statusTone(status: ReadDateFix['status']): string {
  switch (status) {
    case 'done':
      return 'bg-pine-soft text-pine-text'
    case 'failed':
      return 'bg-burgundy-soft text-burgundy'
    default:
      return 'bg-paper text-muted'
  }
}

function ReadLine({ read }: { read: ReadDateFix }) {
  return (
    <div className="min-w-0">
      <p className="text-sm font-semibold break-words">
        {read.slug ? (
          <a className="underline" href={hardcoverBookUrl(read.slug)} target="_blank" rel="noreferrer">
            {read.title || read.asin}
          </a>
        ) : (
          read.title || read.asin
        )}
        {read.author && <span className="font-normal text-muted"> · {read.author}</span>}
      </p>
      <p className="text-sm text-muted">
        {dates(read.started, read.finished)} → {dates(read.newStarted, read.newFinished)}
      </p>
    </div>
  )
}

// FixReadDatesPage fixes reads the sync added with the sync day as their
// date: it sets the finish date to Audible's, or none when Audible has
// none. Only the app's own reads change, and Put back undoes it.
export default function FixReadDatesPage() {
  const [fixes, setFixes] = useState<ReadDateFixes | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [toast, setToast] = useState<string | null>(null)
  const hideToast = useCallback(() => setToast(null), [])

  const reload = useCallback(
    () =>
      fetchReadDateFixes()
        .then(setFixes)
        .catch((err) => setError(errorMessage(err))),
    [],
  )
  useEffect(() => {
    void reload()
  }, [reload])

  const active = fixes !== null && fixes.queued + fixes.running > 0
  useEffect(() => {
    if (!active) return
    const timer = window.setInterval(() => {
      if (document.visibilityState === 'visible') void reload()
    }, POLL_MS)
    return () => window.clearInterval(timer)
  }, [active, reload])

  const [preview, setPreview] = useState<ReadDatePreview | null>(null)
  const [selected, setSelected] = useState<Set<number>>(new Set())
  const [busy, setBusy] = useState(false)
  const openPreview = async () => {
    setBusy(true)
    setError(null)
    try {
      const p = await previewReadDateFixes()
      setPreview(p)
      setSelected(new Set(p.reads.slice(0, p.batchLimit).map((r) => r.readId)))
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }
  const chosen = preview?.reads.filter((r) => selected.has(r.readId)) ?? []
  const fits = preview !== null && chosen.length <= preview.batchLimit
  const toggle = (id: number) =>
    setSelected((cur) => {
      const next = new Set(cur)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  const setAll = (on: boolean) =>
    setSelected(new Set(on && preview ? preview.reads.slice(0, preview.batchLimit).map((r) => r.readId) : []))

  const handleFix = async () => {
    if (chosen.length === 0 || !fits) return
    setBusy(true)
    setError(null)
    try {
      const res = await queueReadDateFixes(chosen)
      setPreview(null)
      let msg = res.added === 0 ? 'Nothing was changed: those reads changed since you looked.' : `Fixing ${plural(res.added, 'read', 'reads')}.`
      if (res.added > 0 && res.skipped > 0) {
        msg += ` ${plural(res.skipped, 'read', 'reads')} changed since you looked and ${res.skipped === 1 ? 'was' : 'were'} skipped.`
      }
      setToast(msg)
      await reload()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  const [working, setWorking] = useState<number | null>(null)
  const act = async (id: number | null, fn: () => Promise<unknown>, done?: string) => {
    setError(null)
    setWorking(id)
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

  const items = fixes?.items ?? []
  const finished = fixes !== null && fixes.skipped + fixes.failed + fixes.restored > 0
  const count = preview?.reads.length ?? 0

  return (
    <div>
      <header className="mb-6">
        <div className="flex items-baseline justify-between gap-3 flex-wrap">
          <h2 className="font-serif font-semibold text-2xl">Fix read dates</h2>
          {preview === null && (
            <Button kind="secondary" busy={busy} onClick={openPreview}>
              Find reads to fix
            </Button>
          )}
        </div>
        <p className="text-sm text-muted mt-1 max-w-2xl">
          Gives reads the app added your Audible finish date instead of the day they synced. Put back undoes it.
        </p>
        {preview !== null && (
          <div
            className="mt-3 bg-panel border border-line rounded-xl p-4 flex flex-col gap-3 items-start min-w-0"
            role="dialog"
            aria-label="Fix read dates"
          >
            {count === 0 ? (
              <p className="text-sm">Nothing to fix.</p>
            ) : (
              <>
                <p className="text-sm font-semibold">{plural(count, 'read has', 'reads have')} the sync day as a date.</p>
                {count > preview.batchLimit && (
                  <p className="text-sm">
                    The first {preview.batchLimit.toLocaleString()} are ticked. Do the rest in a second round.
                  </p>
                )}
                <div className="flex gap-2 flex-wrap">
                  <Button kind="secondary" onClick={() => setAll(true)}>
                    Tick all
                  </Button>
                  <Button kind="secondary" onClick={() => setAll(false)}>
                    Untick all
                  </Button>
                </div>
                <ul className="flex flex-col gap-2 w-full max-h-96 overflow-y-auto">
                  {preview.reads.map((r) => (
                    <li key={r.readId} className="border-t border-line pt-2 flex gap-2 items-start">
                      <input
                        type="checkbox"
                        className="mt-1"
                        aria-label={`Fix ${r.title || r.asin}`}
                        checked={selected.has(r.readId)}
                        onChange={() => toggle(r.readId)}
                      />
                      <ReadLine read={r} />
                    </li>
                  ))}
                </ul>
                {!fits && (
                  <p className="text-sm text-burgundy">Tick at most {preview.batchLimit.toLocaleString()} reads.</p>
                )}
              </>
            )}
            <div className="flex gap-2 flex-wrap">
              {count > 0 && (
                <Button busy={busy} disabled={chosen.length === 0 || !fits} onClick={handleFix}>
                  Fix {plural(chosen.length, 'read', 'reads')}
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
                <Button kind="secondary" onClick={() => act(null, cancelReadDateFixes, 'Stopped.')}>
                  Stop
                </Button>
              )}
              {finished && (
                <Button kind="secondary" onClick={() => act(null, clearReadDateFixes)}>
                  Clear finished
                </Button>
              )}
            </div>
          )}
          <ul className="flex flex-col gap-3">
            {items.map((r) => (
              <li
                key={r.readId}
                className="bg-panel border border-line rounded-xl p-4 flex flex-wrap gap-3 items-start justify-between min-w-0"
              >
                <div className="min-w-0 flex-1 basis-64">
                  <ReadLine read={r} />
                  {r.message && <p className="text-sm text-muted mt-1">{r.message}</p>}
                </div>
                <div className="flex gap-2 items-center flex-wrap">
                  {r.status && (
                    <span className={`text-xs font-semibold rounded-full px-2.5 py-1 ${statusTone(r.status)}`}>
                      {working === r.readId ? 'Putting back' : statusLabel[r.status]}
                    </span>
                  )}
                  {r.status === 'done' && (
                    <Button
                      kind="secondary"
                      busy={working === r.readId}
                      onClick={() => act(r.readId, () => putBackReadDates(r.readId), 'Put back.')}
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
