import { useCallback, useState } from 'react'
import type { Status } from '../types'
import MatchesPage from './MatchesPage'
import EditionsPage from './EditionsPage'
import ImportQueuePanel from '../components/ImportQueuePanel'

interface NeedsYouPageProps {
  status?: Status | null
  onSyncStarted?: () => void
}

// NeedsYouPage is the second step of the sync. Each sync updates books
// that match cleanly on its own; what's left here needs a decision: books
// not matched yet, audiobooks missing from Hardcover, and imports that
// landed on another book.
export default function NeedsYouPage({ status = null, onSyncStarted }: NeedsYouPageProps) {
  // Bumped when imports finish, so both lists reload.
  const [reloadKey, setReloadKey] = useState(0)
  // Bumped when imports were queued, so the queue shows at once.
  const [queueKey, setQueueKey] = useState(0)
  const onFinished = useCallback(() => setReloadKey((k) => k + 1), [])
  const onQueued = useCallback(() => setQueueKey((k) => k + 1), [])

  return (
    <div>
      <header className="mb-6">
        <h1 className="font-serif font-semibold text-2xl">Needs you</h1>
        <p className="text-sm text-muted mt-1 max-w-2xl">
          Each sync updates the books that match cleanly on its own. These are the ones it couldn't settle: books not
          matched yet, and audiobooks Hardcover doesn't have. Anything you add from Audible goes into a queue that runs
          one import at a time.
        </p>
      </header>
      <ImportQueuePanel refreshKey={queueKey} onFinished={onFinished} />
      <div className="flex flex-col gap-12">
        <MatchesPage status={status} onSyncStarted={onSyncStarted} reloadKey={reloadKey} />
        <EditionsPage reloadKey={reloadKey} onQueued={onQueued} />
      </div>
    </div>
  )
}
