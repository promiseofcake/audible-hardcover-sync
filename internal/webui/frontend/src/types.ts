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
  syncMode: 'all' | 'skip_shared' | 'confirm_shared' | 'confirm_all'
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
  // The sync didn't add this entry (it was already on the shelf, or synced
  // before the app logged its writes), so Remove deletes the user's own.
  unlogged?: boolean
  // The Hardcover book whose entry an unlogged Remove deletes.
  targetTitle?: string
  targetSlug?: string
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

export interface AudibleImportResult {
  // 'elsewhere': Hardcover put the import on another book or a non-audio
  // edition; nothing was matched, and message says what happened.
  status: 'added' | 'pending' | 'elsewhere'
  message?: string
  hardcoverBookId?: number
  editionId?: number
  slug?: string
  linked?: boolean
}
