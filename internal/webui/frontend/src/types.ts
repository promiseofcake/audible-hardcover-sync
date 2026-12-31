export interface UnmatchedBook {
  asin: string
  title: string
  author: string
  status: string
  percentComplete: number
  coverUrl?: string
  // An Audible import started and Hardcover was still fetching it.
  importPending?: boolean
}

export interface SearchResultItem {
  id: number
  title: string
  authorNames: string[]
  releaseYear?: number
  slug: string
  coverUrl?: string
}

export interface SyncReport {
  finishedAt: string
  synced: number
  unchanged: number
  unmatched: number
  errored: number
  error?: string
}

export interface Status {
  audible: { connected: boolean; error?: string }
  hardcover: { connected: boolean; username?: string; fromEnv: boolean; error?: string }
  sync: { running: boolean; last?: SyncReport }
  waiting?: number
  version?: string
}

export interface NotifyTarget {
  id: number
  masked: string
}

export interface Preferences {
  syncInterval: string
  matchConfidence: 'strict' | 'medium' | 'loose'
  publicUrl: string
  syncMode: 'all' | 'skip_shared' | 'confirm_shared' | 'confirm_unsure' | 'confirm_all'
  reviewNotify: 'after_sync' | 'daily' | 'weekly' | 'off'
  finishedNotify: 'on' | 'off'
}

export type ReviewFilter = 'waiting' | 'synced' | 'not_wanted'
export type ReviewDecision = 'sync' | 'not_wanted' | ''

export interface ReviewItem {
  asin: string
  title: string
  author: string
  coverUrl?: string
  shared: boolean
  status: string
  percentComplete: number
  decision: ReviewDecision
  canRemove: boolean
}

export interface RemovePreview {
  deletes: string[]
  alsoDeletes: string[]
  // Names this plan; Remove needs it back and refuses a changed plan.
  token: string
}

export interface MissingEdition {
  asin: string
  title: string
  author: string
  coverUrl?: string
  hardcoverBookId: number
  slug?: string
  // True when Hardcover has an audiobook edition that isn't linked to this
  // Audible book, false when it has none.
  hasAudiobook: boolean
  importPending?: boolean
}

// ImportItem is one Add from Audible in the saved import queue, which
// runs one import at a time.
export interface ImportItem {
  asin: string
  title: string
  author: string
  // 'elsewhere': Hardcover put the import on another book or a non-audio
  // edition; nothing was matched, and message says what happened.
  // 'checking': sent to Hardcover, waiting to be checked again; it can't
  // be stopped any more.
  status: 'queued' | 'checking' | 'running' | 'done' | 'elsewhere' | 'failed'
  message?: string
  hardcoverBookId?: number
  editionId?: number
  slug?: string
  linked?: boolean
  // Place among the imports waiting, from 1.
  position?: number
}

export interface ImportQueue {
  items: ImportItem[]
  queued: number
  checking: number
  running: number
  done: number
  elsewhere: number
  failed: number
}

// AddMissingPreview is what Add all missing would queue, to confirm.
export interface AddMissingPreview {
  books: { asin: string; title: string; author: string; hardcoverBookId: number; hasAudiobook: boolean }[]
  alreadyQueued: number
  pending: number
  elsewhere: number
  notWanted: number
}

export interface AddMissingResult {
  added: number
  // Confirmed books that no longer fit, so weren't queued.
  skipped: number
}

export interface CancelImportsResult {
  cancelled: number
  // Imports already sent to Hardcover, or running, which finish.
  carryOn: number
}

// EditionFix is a book whose Hardcover entry isn't on the audiobook edition
// linked to the Audible copy, or one Fix editions moved.
export interface EditionFix {
  asin: string
  title: string
  author: string
  userBookId: number
  // The entry's edition before the move (null: none), and its format:
  // 'audiobook', 'other' (print or ebook), or '' when not known.
  fromEditionId: number | null
  fromFormat: 'audiobook' | 'other' | ''
  toEditionId: number
  // created says the app added this very entry; false means it is the user's own.
  created: boolean
  slug?: string
  status?: 'queued' | 'running' | 'done' | 'partial' | 'skipped' | 'failed' | 'restored'
  message?: string
  // For a move under way or part done: reads moved so far, and still to move.
  movedReads?: number
  pendingReads?: number
}

export interface EditionFixPreview {
  books: EditionFix[]
  // Books from entries that were on the shelf before the app, left out.
  ownHidden: number
  // Books whose entry has no edition: listed, never moved.
  noEdition: EditionFix[]
  // The most books one confirm can move.
  batchLimit: number
}

export interface EditionFixes {
  items: EditionFix[]
  queued: number
  running: number
  done: number
  partial: number
  skipped: number
  failed: number
  restored: number
}

export interface EditionFixResult {
  added: number
  skipped: number
}

// ReadDateChange names one change a fix makes to a read.
export type ReadDateChange = 'correct_finish' | 'add_finish' | 'remove_start' | 'remove_finish'

// ReadDateFix is a read the app added whose dates Fix read dates would
// change, or has changed. Dates are YYYY-MM-DD, '' for none.
export interface ReadDateFix {
  readId: number
  asin: string
  title: string
  author: string
  slug?: string
  userBookId: number
  started: string
  finished: string
  newStarted: string
  newFinished: string
  changes?: ReadDateChange[]
  status?: 'queued' | 'running' | 'done' | 'unverified' | 'skipped' | 'failed' | 'restored'
  message?: string
}

// ReadDateReview is a read Fix read dates won't change on its own.
export interface ReadDateReview {
  readId: number
  asin: string
  title: string
  author: string
  slug?: string
  started: string
  finished: string
  audibleFinished: string
  reason: string
}

export interface ReadDatePreview {
  reads: ReadDateFix[]
  review: ReadDateReview[]
  batchLimit: number
}

export interface ReadDateFixes {
  items: ReadDateFix[]
  queued: number
  running: number
  done: number
  unverified: number
  skipped: number
  failed: number
  restored: number
  pendingSync: number
}
