import { useCallback, useEffect, useState } from 'react'
import type { ReadDateChange, ReadDateFix, ReadDateFixes, ReadDatePreview, ReadDateReview } from '../types'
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

const changeLabels: [ReadDateChange, string][] = [
  ['correct_finish', 'Correct finish date'],
  ['add_finish', 'Add missing finish date'],
  ['remove_start', 'Remove an incorrect start date'],
  ['remove_finish', "Remove dates Audible can't confirm"],
]

const statusLabel: Record<NonNullable<ReadDateFix['status']>, string> = {
  queued: 'Waiting',
  running: 'Updating',
  done: 'Updated',
  unverified: 'Checking',
  skipped: 'Skipped',
  failed: "Didn't update",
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

// finishedCount counts fixes that have stopped running, for progress.
function finishedCount(f: ReadDateFixes): number {
  return f.done + f.unverified + f.skipped + f.failed
}

function Title({ read }: { read: { slug?: string; title: string; asin: string; author: string } }) {
  return (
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
  )
}

// DateChange shows one date as it is on Hardcover and as it would be.
function DateChange({ label, from, to }: { label: string; from: string; to: string }) {
  if (from === to) {
    return (
      <span>
        {label}: {from || 'none'}
      </span>
    )
  }
  return (
    <span>
      {label}: {from ? <s className="text-muted">{from}</s> : <span className="text-muted">none</span>}
      {' → '}
      {to ? <strong>{to}</strong> : <span className="font-semibold text-burgundy">Remove date</span>}
    </span>
  )
}

function ReadLine({ read }: { read: ReadDateFix }) {
  return (
    <div className="min-w-0 flex flex-col gap-0.5">
      <Title read={read} />
      <p className="text-sm flex flex-wrap gap-x-4">
        <DateChange label="Started" from={read.started} to={read.newStarted} />
        <DateChange label="Finished" from={read.finished} to={read.newFinished} />
      </p>
    </div>
  )
}

function ReviewLine({ read }: { read: ReadDateReview }) {
  return (
    <div className="min-w-0 flex flex-col gap-0.5">
      <Title read={read} />
      <p className="text-sm text-muted">
        Hardcover: started {read.started || 'none'}, finished {read.finished || 'none'}. Audible: finished{' '}
        {read.audibleFinished || 'with no date'}.
      </p>
      <p className="text-sm">{read.reason}</p>
    </div>
  )
}

// batch is what a run of updates is measured against: how many were sent,
// and the counts when they were.
interface Batch {
  total: number
  base: ReadDateFixes
}

// FixReadDatesPage fixes reads the sync added with the sync day as their
// dates: the finish date becomes Audible's, or none when Audible has none,
// and a sync-day start goes. Only the app's own reads change, unsure ones
// are listed for the user to fix, and Put back undoes a change.
export default function FixReadDatesPage() {
  const [fixes, setFixes] = useState<ReadDateFixes | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [toast, setToast] = useState<string | null>(null)
  const hideToast = useCallback(() => setToast(null), [])

  const reload = useCallback(
    () =>
      fetchReadDateFixes()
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
  const [batch, setBatch] = useState<Batch | null>(null)
  const openPreview = async () => {
    setBusy(true)
    setError(null)
    try {
      const p = await previewReadDateFixes()
      setPreview(p)
      setSelected(new Set())
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }
  const reads = preview?.reads ?? []
  const limit = preview?.batchLimit ?? 0
  const chosen = reads.filter((r) => selected.has(r.readId))
  const fits = chosen.length <= limit
  const toggle = (id: number) =>
    setSelected((cur) => {
      const next = new Set(cur)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  const selectFirst = () => setSelected(new Set(reads.slice(0, limit).map((r) => r.readId)))

  const handleUpdate = async () => {
    if (chosen.length === 0 || !fits) return
    setBusy(true)
    setError(null)
    try {
      const res = await queueReadDateFixes(chosen)
      setPreview(null)
      if (res.added === 0) {
        setToast('Nothing was updated: those reads changed on Hardcover since you looked.')
      } else if (res.skipped > 0) {
        setToast(
          `${plural(res.skipped, 'read', 'reads')} changed on Hardcover since you looked and ${res.skipped === 1 ? 'was' : 'were'} left out.`,
        )
      }
      const after = await reload()
      setBatch(res.added > 0 && after ? { total: res.added, base: after } : null)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  const [working, setWorking] = useState<number | null>(null)
  const act = async (id: number | null, fn: () => Promise<string | undefined>) => {
    setError(null)
    setWorking(id)
    try {
      const done = await fn()
      if (done) setToast(done)
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setWorking(null)
    }
    await reload()
  }
  const stop = () =>
    act(null, async () => {
      const { cancelled } = await cancelReadDateFixes()
      setBatch(null)
      return `Stopped. ${plural(cancelled, 'change', 'changes')} that hadn't started ${cancelled === 1 ? 'was' : 'were'} cancelled. Changes already made stay, and Put back undoes them.`
    })

  const items = fixes?.items ?? []
  const finished = fixes !== null && fixes.skipped + fixes.failed + fixes.restored > 0
  const count = reads.length
  const review = preview?.review ?? []
  const breakdown = changeLabels
    .map(([key, label]) => [label, reads.filter((r) => r.changes?.includes(key)).length] as const)
    .filter(([, n]) => n > 0)

  let progress: string | null = null
  if (active && fixes !== null) {
    if (batch !== null) {
      const delta = (k: 'done' | 'unverified' | 'skipped' | 'failed') => Math.max(fixes[k] - batch.base[k], 0)
      const processed = Math.min(Math.max(finishedCount(fixes) - finishedCount(batch.base), 0), batch.total)
      const parts = [`${delta('done')} updated`]
      if (delta('skipped') > 0) parts.push(`${delta('skipped')} skipped`)
      if (delta('failed') > 0) parts.push(`${delta('failed')} didn't update`)
      if (delta('unverified') > 0) parts.push(`${delta('unverified')} being checked`)
      progress = `Updating Hardcover · ${processed.toLocaleString()} of ${batch.total.toLocaleString()} (${parts.join(', ')})`
    } else {
      progress = `Updating Hardcover · ${plural(fixes.queued + fixes.running, 'read', 'reads')} left`
    }
  }

  return (
    <div>
      <header className="mb-6">
        <div className="flex items-baseline justify-between gap-3 flex-wrap">
          <h2 className="font-serif font-semibold text-2xl">Fix read dates</h2>
          {preview === null && (
            <Button kind="secondary" busy={busy} onClick={openPreview}>
              Find dates to fix
            </Button>
          )}
        </div>
        <p className="text-sm text-muted mt-1 max-w-2xl">
          Some books have the date they were synced instead of the date you finished listening. Review the changes below
          before updating Hardcover.
        </p>
        {fixes !== null && fixes.pendingSync > 0 && (
          <p className="text-sm mt-2">
            {plural(fixes.pendingSync, 'date change', 'date changes')} from a sync didn't reach Hardcover. The next sync
            tries again.
          </p>
        )}
        {preview !== null && (
          <div
            className="mt-3 bg-panel border border-line rounded-xl p-4 flex flex-col gap-3 items-start min-w-0"
            role="dialog"
            aria-label="Fix read dates"
          >
            {count === 0 && review.length === 0 ? (
              <p className="text-sm">Nothing to fix.</p>
            ) : (
              <>
                <div>
                  <p className="text-sm font-semibold">
                    {count === 0 ? 'No reads can be fixed here.' : `${plural(count, 'read', 'reads')} can be fixed:`}
                  </p>
                  <ul className="text-sm mt-1">
                    {breakdown.map(([label, n]) => (
                      <li key={label}>
                        {label}: {n.toLocaleString()}
                      </li>
                    ))}
                    {review.length > 0 && <li>Needs manual review: {review.length.toLocaleString()}</li>}
                  </ul>
                </div>
                {count > 0 && (
                  <>
                    <div className="flex gap-2 flex-wrap items-center">
                      <Button kind="secondary" disabled={busy} onClick={selectFirst}>
                        {count > limit ? `Select first ${limit.toLocaleString()}` : 'Select all'}
                      </Button>
                      <Button kind="secondary" disabled={busy || selected.size === 0} onClick={() => setSelected(new Set())}>
                        Clear selection
                      </Button>
                      <span className="text-sm text-muted">
                        {chosen.length.toLocaleString()} of {count.toLocaleString()} selected
                      </span>
                    </div>
                    <ul className="flex flex-col gap-2 w-full max-h-96 overflow-y-auto">
                      {reads.map((r) => (
                        <li key={r.readId} className="border-t border-line pt-2 flex gap-2 items-start">
                          <input
                            type="checkbox"
                            className="mt-1"
                            aria-label={`Select ${r.title || r.asin}`}
                            checked={selected.has(r.readId)}
                            disabled={busy}
                            onChange={() => toggle(r.readId)}
                          />
                          <ReadLine read={r} />
                        </li>
                      ))}
                    </ul>
                    {!fits && <p className="text-sm text-burgundy">Select at most {limit.toLocaleString()} reads at a time.</p>}
                  </>
                )}
                {review.length > 0 && (
                  <details className="w-full">
                    <summary className="text-sm font-semibold cursor-pointer">
                      Needs manual review ({review.length.toLocaleString()})
                    </summary>
                    <p className="text-sm text-muted mt-1">These aren't changed here. You can set their dates on Hardcover.</p>
                    <ul className="flex flex-col gap-2 mt-2">
                      {review.map((r) => (
                        <li key={r.readId} className="border-t border-line pt-2">
                          <ReviewLine read={r} />
                        </li>
                      ))}
                    </ul>
                  </details>
                )}
              </>
            )}
            <div className="flex gap-2 flex-wrap">
              {count > 0 && (
                <Button busy={busy} disabled={chosen.length === 0 || !fits} onClick={handleUpdate}>
                  Update {plural(chosen.length, 'read', 'reads')} on Hardcover
                </Button>
              )}
              <Button kind="secondary" disabled={busy} onClick={() => setPreview(null)}>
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

      {progress !== null && (
        <p className="text-sm font-semibold mb-3" role="status">
          {progress}
        </p>
      )}

      {items.length > 0 && (
        <>
          {(fixes!.queued > 0 || finished) && (
            <div className="flex gap-2 flex-wrap mb-3">
              {fixes!.queued > 0 && (
                <Button kind="secondary" onClick={stop}>
                  Stop remaining changes
                </Button>
              )}
              {finished && (
                <Button
                  kind="secondary"
                  onClick={() =>
                    act(null, async () => {
                      await clearReadDateFixes()
                      return undefined
                    })
                  }
                >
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
                  {(r.status === 'done' || r.status === 'unverified') && (
                    <Button
                      kind="secondary"
                      busy={working === r.readId}
                      onClick={() =>
                        act(r.readId, async () => {
                          await putBackReadDates(r.readId)
                          return 'Put back.'
                        })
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
