import { useEffect, useRef, useState } from 'react'
import type { Status } from '../types'
import MatchesPage from './MatchesPage'
import EditionsPage from './EditionsPage'
import FixEditionsPage from './FixEditionsPage'
import FixReadDatesPage from './FixReadDatesPage'
import ImportQueuePanel from '../components/ImportQueuePanel'
import AllCaughtUp from '../components/AllCaughtUp'
import { ImportQueueContext, useImportQueue } from '../hooks/useImportQueue'

interface NeedsYouPageProps {
  status?: Status | null
  onSyncStarted?: () => void
}

// NeedsYouPage is the second step of the sync. Each sync updates books
// that match cleanly on its own; what's left here needs a decision: books
// not matched yet, audiobooks missing from Hardcover, and imports that
// failed or landed on another book. The page reads the import queue once
// and shares it with every section.
export default function NeedsYouPage({ status = null, onSyncStarted = () => {} }: NeedsYouPageProps) {
  const queueState = useImportQueue()
  const { queue } = queueState

  // Reload both lists when another import is added.
  const [reloadKey, setReloadKey] = useState(0)
  const doneSeen = useRef<number | null>(null)
  useEffect(() => {
    if (queue === null) return
    if (doneSeen.current !== null && queue.done > doneSeen.current) setReloadKey((k) => k + 1)
    doneSeen.current = queue.done
  }, [queue])

  const [unmatched, setUnmatched] = useState<number | null>(null)
  const [editions, setEditions] = useState<number | null>(null)
  const waitingReview = status?.waiting ?? 0
  const queueEmpty = queue !== null && queue.items.length === 0
  const allCaughtUp = unmatched === 0 && editions === 0 && queueEmpty && waitingReview === 0

  return (
    <ImportQueueContext.Provider value={queueState}>
      <div>
        <header className="mb-6">
          <h1 className="font-serif font-semibold text-2xl">Needs you</h1>
          <p className="text-sm text-muted mt-1 max-w-2xl">
            Each sync updates the books that match cleanly on its own. These are the ones it couldn't settle: books not
            matched yet, and audiobooks Hardcover doesn't have. Anything you add from Audible goes into a queue that
            runs one import at a time.
          </p>
          {waitingReview > 0 && (
            <p className="text-sm mt-2">
              {waitingReview === 1 ? '1 book waits' : `${waitingReview} books wait`} for your Sync or Not wanted choice on{' '}
              <a className="underline" href="#review">
                Review
              </a>
              . Once you let a book sync, it shows up here if it still needs a match.
            </p>
          )}
        </header>
        {allCaughtUp && (
          <div className="mb-10">
            <AllCaughtUp status={status} onSyncStarted={onSyncStarted} />
          </div>
        )}
        <ImportQueuePanel />
        <div className="flex flex-col gap-12">
          <MatchesPage status={status} onSyncStarted={onSyncStarted} reloadKey={reloadKey} onLoaded={setUnmatched} />
          <EditionsPage reloadKey={reloadKey} onLoaded={setEditions} />
          <FixEditionsPage />
          <FixReadDatesPage />
        </div>
      </div>
    </ImportQueueContext.Provider>
  )
}
