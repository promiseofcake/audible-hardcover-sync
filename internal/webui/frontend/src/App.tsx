import { useCallback, useEffect, useState } from 'react'
import type { Status } from './types'
import { fetchStatus } from './api'
import NeedsYouPage from './pages/NeedsYouPage'
import ReviewPage from './pages/ReviewPage'
import SetupPage from './pages/SetupPage'
import NotificationsPage from './pages/NotificationsPage'
import StatusPill from './components/StatusPill'
import ThemeToggle from './components/ThemeToggle'
import VersionFooter from './components/VersionFooter'

const tabs = [
  { id: 'needs-you', label: 'Needs you' },
  { id: 'review', label: 'Review' },
  { id: 'setup', label: 'Setup' },
  { id: 'notifications', label: 'Notifications' },
] as const

type Tab = (typeof tabs)[number]['id']

// Old links to Matches and Editions open Needs you, which holds both.
const oldTabs: Record<string, Tab> = { matches: 'needs-you', editions: 'needs-you' }

function tabFromHash(): Tab | null {
  const raw = window.location.hash.replace('#', '')
  const id = oldTabs[raw] ?? raw
  return tabs.some((t) => t.id === id) ? (id as Tab) : null
}

const POLL_MS = 3000
// Refresh now and then so "Synced 5 min ago" stays current and scheduled
// syncs show up.
const IDLE_POLL_MS = 60_000

export default function App() {
  const [status, setStatus] = useState<Status | null>(null)
  const [tab, setTab] = useState<Tab | null>(tabFromHash)

  const refresh = useCallback(() => {
    fetchStatus()
      .then(setStatus)
      .catch(() => setStatus(null))
  }, [])

  useEffect(refresh, [refresh])

  // Follow a running sync until it finishes.
  useEffect(() => {
    const timer = window.setInterval(refresh, status?.sync.running ? POLL_MS : IDLE_POLL_MS)
    return () => window.clearInterval(timer)
  }, [status?.sync.running, refresh])

  useEffect(() => {
    const onHash = () => setTab(tabFromHash())
    window.addEventListener('hashchange', onHash)
    return () => window.removeEventListener('hashchange', onHash)
  }, [])

  const needsSetup = status !== null && (!status.audible.connected || !status.hardcover.connected)
  // Until the user picks a tab, open on Setup when something isn't connected.
  // Decided once, on the first status load, so finishing setup doesn't jump
  // away from the Setup page.
  const [startTab, setStartTab] = useState<Tab | null>(null)
  if (startTab === null && status !== null) setStartTab(needsSetup ? 'setup' : 'needs-you')
  const active: Tab = tab ?? startTab ?? 'needs-you'

  return (
    <div className="max-w-5xl mx-auto px-4 sm:px-6 py-6 sm:py-8">
      <header className="flex items-center justify-between gap-3 mb-3">
        <a href="#needs-you" className="flex items-center gap-2.5 min-w-0">
          <img src="/favicon.svg" alt="" className="size-6 sm:size-7 shrink-0" />
          <span className="font-serif font-semibold text-base sm:text-lg truncate">
            audible <span className="text-muted">→</span> hardcover
          </span>
        </a>
        <StatusPill status={status} />
      </header>
      <nav className="flex items-center gap-1 mb-6 sm:mb-8 border-b border-line overflow-x-auto">
        {tabs.map((t) => (
          <a
            key={t.id}
            href={`#${t.id}`}
            aria-current={active === t.id ? 'page' : undefined}
            className={`shrink-0 text-sm px-3 py-2.5 -mb-px border-b-2 transition-colors ${
              active === t.id ? 'border-pine text-ink font-semibold' : 'border-transparent text-muted hover:text-ink'
            }`}
          >
            {t.label}
            {t.id === 'setup' && needsSetup && <span className="ml-1.5 text-burgundy">•</span>}
            {t.id === 'review' && (status?.waiting ?? 0) > 0 && <span className="ml-1.5 text-burgundy">•</span>}
          </a>
        ))}
        <div className="ml-auto pb-1.5">
          <ThemeToggle />
        </div>
      </nav>

      <main key={active} className="fade-in">
        {active === 'needs-you' && <NeedsYouPage status={status} onSyncStarted={refresh} />}
        {active === 'review' && <ReviewPage onChanged={refresh} />}
        {active === 'setup' && <SetupPage status={status} onChanged={refresh} />}
        {active === 'notifications' && <NotificationsPage />}
      </main>

      <VersionFooter version={status?.version} />
    </div>
  )
}
