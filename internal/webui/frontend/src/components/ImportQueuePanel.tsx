import { useState } from 'react'
import { cancelImports, clearImports, hardcoverBookUrl, importFromAudible, removeImport } from '../api'
import { queueActive, useImportQueueContext } from '../hooks/useImportQueue'
import { Button } from './ui'

// ImportQueuePanel shows the page's import queue: how much is processed,
// how much was added, what is running, and imports that failed or landed
// on another book, each with what can be done about it. It hides when the
// queue is empty.
export default function ImportQueuePanel() {
  const ctx = useImportQueueContext()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [note, setNote] = useState<string | null>(null)

  if (ctx === null) return null
  const { queue, stale, refresh } = ctx

  const act = async (fn: () => Promise<string | void>) => {
    setBusy(true)
    setError(null)
    setNote(null)
    try {
      const msg = await fn()
      if (msg) setNote(msg)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      await refresh()
      setBusy(false)
    }
  }

  const stopWaiting = () =>
    act(async () => {
      const res = await cancelImports()
      let msg = `Stopped ${res.cancelled} waiting ${res.cancelled === 1 ? 'import' : 'imports'}.`
      if (res.carryOn > 0) {
        msg += ` ${res.carryOn} already sent to Hardcover ${res.carryOn === 1 ? 'finishes' : 'finish'} on ${res.carryOn === 1 ? 'its' : 'their'} own.`
      }
      return msg
    })

  if (queue === null || queue.items.length === 0) {
    return stale ? (
      <p role="alert" className="mb-8 text-sm rounded-lg px-3 py-2 bg-burgundy-soft text-burgundy">
        Couldn't load the import queue. Trying again automatically.
      </p>
    ) : null
  }

  const total = queue.items.length
  const processed = queue.done + queue.elsewhere + queue.failed
  const active = queueActive(queue)
  const running = queue.items.find((it) => it.status === 'running')
  const problems = queue.items.filter((it) => it.status === 'failed' || it.status === 'elsewhere')
  const counts = [
    queue.done > 0 && `${queue.done} added`,
    queue.elsewhere > 0 && `${queue.elsewhere} need a look`,
    queue.failed > 0 && `${queue.failed} failed`,
    queue.running > 0 && `${queue.running} importing`,
    queue.checking > 0 && `${queue.checking} sent, being checked`,
    queue.queued > 0 && `${queue.queued} waiting`,
  ].filter(Boolean)

  return (
    <section className="bg-panel border border-line rounded-xl p-4 sm:p-5 mb-8 min-w-0" aria-label="Imports from Audible">
      <div className="flex items-baseline justify-between gap-3 flex-wrap mb-3">
        <h2 className="font-serif font-semibold text-lg">
          {active ? `Importing audiobooks: ${processed} of ${total} processed` : `Finished importing ${total} ${total === 1 ? 'audiobook' : 'audiobooks'}`}
        </h2>
        <div className="flex flex-wrap gap-2">
          {queue.queued > 0 && (
            <Button kind="secondary" busy={busy} onClick={stopWaiting}>
              Stop waiting imports
            </Button>
          )}
          {queue.done > 0 && (
            <Button kind="secondary" busy={busy} onClick={() => act(clearImports)}>
              Clear added
            </Button>
          )}
        </div>
      </div>
      <div
        className="h-2 rounded-full bg-paper border border-line overflow-hidden mb-3"
        role="progressbar"
        aria-label="Imports processed"
        aria-valuemin={0}
        aria-valuemax={total}
        aria-valuenow={processed}
      >
        <div className="h-full bg-pine transition-all" style={{ width: `${(processed / total) * 100}%` }} />
      </div>
      <p className="text-sm" role="status">
        {counts.join(' · ')}
      </p>
      <p className="text-sm text-muted mt-1">
        {running ? `Now adding “${running.title || running.asin}”${running.message ? `. ${running.message}` : ''}. ` : ''}
        One import runs at a time, and the queue carries on if the app restarts.
      </p>
      {problems.length > 0 && (
        <ul className="mt-3 flex flex-col gap-2">
          {problems.map((it) => (
            <li key={it.asin} className="text-sm rounded-lg px-3 py-2 bg-burgundy-soft text-burgundy flex flex-col gap-2">
              <p>
                <span className="font-semibold">{it.title || it.asin}:</span> {it.message}
              </p>
              <div className="flex flex-wrap gap-2 items-center">
                {it.status === 'elsewhere' && it.slug && (
                  <a className="underline" href={hardcoverBookUrl(it.slug)} target="_blank" rel="noreferrer">
                    Open the book it landed on ↗
                  </a>
                )}
                <Button kind="secondary" busy={busy} onClick={() => act(async () => void (await importFromAudible(it.asin)))}>
                  {it.status === 'elsewhere' ? 'Check again' : 'Try again'}
                </Button>
                <Button kind="secondary" busy={busy} onClick={() => act(() => removeImport(it.asin))}>
                  Remove from list
                </Button>
              </div>
            </li>
          ))}
        </ul>
      )}
      {note !== null && (
        <p role="status" className="mt-3 text-sm text-muted">
          {note}
        </p>
      )}
      {stale && (
        <p role="alert" className="mt-3 text-sm rounded-lg px-3 py-2 bg-burgundy-soft text-burgundy">
          Couldn't refresh import progress. Trying again automatically.
        </p>
      )}
      {error !== null && (
        <p role="alert" className="mt-3 text-sm rounded-lg px-3 py-2 bg-burgundy-soft text-burgundy">
          {error}
        </p>
      )}
    </section>
  )
}
