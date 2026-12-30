import { useMemo } from 'react'
import type { AudibleImportResult, UnmatchedBook } from '../types'
import { useDebouncedSearch } from '../hooks/useDebouncedSearch'
import CoverThumb from './CoverThumb'
import ResultCard, { ResultSkeleton } from './ResultCard'
import { rankResults, searchPrefill } from '../match'
import AddFromAudible from './AddFromAudible'
import { Button } from './ui'

interface ResolvePanelProps {
  book: UnmatchedBook
  onConfirm: (hardcoverBookId: number) => void
  confirming?: boolean
  // Called after Hardcover imported the book from Audible and it was matched.
  onImported?: (result: AudibleImportResult) => void
  // Marks the book Not wanted, so it leaves Matches and the sync skips it.
  onNotWanted?: () => void
  notWantedBusy?: boolean
}

export default function ResolvePanel({ book, onConfirm, confirming = false, onImported, onNotWanted, notWantedBusy = false }: ResolvePanelProps) {
  const { query, setQuery, results, loading, error } = useDebouncedSearch(book.asin, searchPrefill(book))
  const { ranked, bestFound } = useMemo(() => rankResults(results, book.title, book.author), [results, book.title, book.author])

  return (
    <div className="bg-panel border border-line rounded-xl p-4 sm:p-7">
      <p className="font-mono text-[0.68rem] uppercase tracking-wide text-muted mb-2">Resolve match</p>
      <div className="flex gap-4 items-start mb-6">
        <CoverThumb title={book.title || book.asin} coverUrl={book.coverUrl} size="lg" />
        <div className="min-w-0">
          <h2 className="font-serif text-xl sm:text-2xl font-semibold break-words">{book.title || book.asin}</h2>
          <p className="text-muted">
            {book.author} <span className="font-mono text-xs ml-2">{book.asin}</span>
          </p>
        </div>
      </div>

      <input
        className="w-full text-base sm:text-sm px-3.5 py-2.5 border-[1.5px] border-pine rounded-lg bg-paper outline-none focus:ring-2 focus:ring-pine/30"
        value={query}
        onChange={(e) => setQuery(e.target.value)}
        placeholder="Search Hardcover by title or author"
      />
      <p className="text-xs text-muted mt-2 mb-4">
        Prefilled with the title and author from Audible. Results update as you type.
      </p>

      {loading && (
        <div className="flex flex-col gap-2" role="status" aria-label="Searching">
          <ResultSkeleton />
          <ResultSkeleton />
          <ResultSkeleton />
        </div>
      )}
      {!loading && error !== null && (
        <p role="alert" className="text-sm rounded-lg px-3 py-2 bg-burgundy-soft text-burgundy">
          Couldn't search Hardcover, so it's unknown whether this book is there. Try again in a minute. ({error})
        </p>
      )}
      {!loading && error === null && results.length === 0 && (
        <p className="text-sm text-muted">No matches yet — try adjusting the search.</p>
      )}
      <div className="flex flex-col gap-2">
        {!loading && ranked.map((r, i) => (
          <ResultCard key={r.id} result={r} best={bestFound && i === 0} onConfirm={onConfirm} confirming={confirming} />
        ))}
      </div>

      {/* Adding is offered only once a search worked, so an outage or a
          bad token can't make a book on Hardcover look missing. A pending
          import still shows, so it can be checked. */}
      {onImported && (book.importPending || (!loading && error === null)) && (
        <div className="mt-6 pt-4 border-t border-line">
          <p className="text-sm text-muted mb-3">
            Not on Hardcover? Hardcover can add it from Audible, with the narrator, length and cover. If Hardcover has
            exactly one book with this title and author, the audiobook is added to that book instead of a new one.
          </p>
          <AddFromAudible
            key={book.asin}
            asin={book.asin}
            label="Add to Hardcover from Audible"
            initiallyPending={book.importPending}
            onAdded={onImported}
          />
        </div>
      )}

      {onNotWanted && (
        <div className="mt-6 pt-4 border-t border-line flex flex-col gap-2 items-start">
          <p className="text-sm text-muted">
            Don't want this one on Hardcover? Mark it Not wanted and the sync leaves it alone. You can change that on Review.
          </p>
          <Button kind="secondary" busy={notWantedBusy} onClick={onNotWanted}>
            Not wanted
          </Button>
        </div>
      )}
    </div>
  )
}
