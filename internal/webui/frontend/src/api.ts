import type { ReadDateFix, ReadDateFixes, ReadDatePreview, AddMissingPreview, EditionFix, EditionFixPreview, EditionFixResult, EditionFixes, AddMissingResult, CancelImportsResult, ImportItem, ImportQueue, MissingEdition, UnmatchedBook, SearchResultItem, Status, NotifyTarget, Preferences, ReviewFilter, ReviewDecision, ReviewItem, RemovePreview } from './types'

async function fetchOK(input: RequestInfo, init?: RequestInit): Promise<Response> {
  const res = await fetch(input, init)
  if (!res.ok) {
    const body = await res.text()
    // Settings endpoints reply {"error": "..."}; show just that message.
    try {
      const parsed = JSON.parse(body) as { error?: string }
      if (parsed.error) throw new Error(parsed.error)
    } catch (err) {
      if (err instanceof Error && !(err instanceof SyntaxError)) throw err
    }
    throw new Error(`${res.status} ${res.statusText}: ${body}`)
  }
  return res
}

async function fetchJSON<T>(input: RequestInfo, init?: RequestInit): Promise<T> {
  const res = await fetchOK(input, init)
  return res.json() as Promise<T>
}

export function fetchUnmatched(): Promise<UnmatchedBook[]> {
  return fetchJSON('/api/unmatched')
}

export function fetchUnmatchedDetail(asin: string): Promise<UnmatchedBook> {
  return fetchJSON(`/api/unmatched/${encodeURIComponent(asin)}`)
}

export function searchHardcover(asin: string, query: string): Promise<SearchResultItem[]> {
  const params = new URLSearchParams({ asin, q: query })
  return fetchJSON(`/api/search?${params.toString()}`)
}

export async function resolveMatch(asin: string, hardcoverBookId: number): Promise<void> {
  // /api/resolve replies 200 with an empty body, so don't parse JSON.
  await fetchOK('/api/resolve', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ asin, hardcoverBookId }),
  })
}

// importFromAudible queues Hardcover's import of the Audible audiobook into
// its catalog, onto hardcoverBookId when given. The queue runs one import
// at a time; fetchImportQueue follows it.
export async function importFromAudible(asin: string, hardcoverBookId?: number): Promise<ImportItem> {
  return fetchJSON('/api/audible-import', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ asin, hardcoverBookId }),
  })
}

export function fetchImportQueue(): Promise<ImportQueue> {
  return fetchJSON('/api/import-queue')
}

// previewAddMissing lists the books Add all missing would queue.
export function previewAddMissing(): Promise<AddMissingPreview> {
  return fetchJSON('/api/import-queue/add-missing')
}

// addAllMissing queues exactly the books the user confirmed from the
// preview; any that changed since are skipped.
export function addAllMissing(books: AddMissingPreview['books']): Promise<AddMissingResult> {
  return fetchJSON('/api/import-queue/add-missing', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ books: books.map((b) => ({ asin: b.asin, hardcoverBookId: b.hardcoverBookId })) }),
  })
}

// cancelImports drops every import not yet sent to Hardcover; sent ones
// and the running one finish.
export function cancelImports(): Promise<CancelImportsResult> {
  return fetchJSON('/api/import-queue/cancel', { method: 'POST' })
}

// removeImport takes one finished import off the list.
export async function removeImport(asin: string): Promise<void> {
  await fetchOK(`/api/import-queue/${encodeURIComponent(asin)}/remove`, { method: 'POST' })
}

export async function cancelImport(asin: string): Promise<void> {
  await fetchOK(`/api/import-queue/${encodeURIComponent(asin)}/cancel`, { method: 'POST' })
}

// clearImports removes the imports that were added from the list.
export async function clearImports(): Promise<void> {
  await fetchOK('/api/import-queue/clear', { method: 'POST' })
}

export function fetchMissingEditions(): Promise<MissingEdition[]> {
  return fetchJSON('/api/editions/missing')
}

export async function dismissMissingEdition(asin: string): Promise<void> {
  await fetchOK(`/api/editions/${encodeURIComponent(asin)}/dismiss`, { method: 'POST' })
}

// hardcoverBookUrl is the book's page on hardcover.app, where a librarian
// fix can be reported.
export function hardcoverBookUrl(slug: string): string {
  return `https://hardcover.app/books/${encodeURIComponent(slug)}`
}

function send(method: string, url: string, body?: unknown): Promise<Response> {
  return fetchOK(url, {
    method,
    headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
}

export function fetchStatus(): Promise<Status> {
  return fetchJSON('/api/status')
}

export async function startAudibleLogin(): Promise<string> {
  const res = await send('POST', '/api/audible/login')
  const { url } = (await res.json()) as { url: string }
  return url
}

export async function finishAudibleLogin(redirectUrl: string): Promise<void> {
  await send('POST', '/api/audible/login/finish', { redirectUrl })
}

export async function logoutAudible(): Promise<void> {
  await send('POST', '/api/audible/logout')
}

export async function setHardcoverToken(token: string): Promise<string> {
  const res = await send('PUT', '/api/hardcover/token', { token })
  const { username } = (await res.json()) as { username: string }
  return username
}

export async function syncNow(): Promise<void> {
  await send('POST', '/api/sync')
}

export async function resetSync(): Promise<void> {
  await send('POST', '/api/sync/reset')
}

export function fetchNotifyTargets(): Promise<NotifyTarget[]> {
  return fetchJSON('/api/notifications')
}

export async function addNotifyURL(url: string): Promise<void> {
  await send('POST', '/api/notifications', { url })
}

export async function removeNotifyTarget(id: number): Promise<void> {
  await send('DELETE', `/api/notifications/${id}`)
}

export async function testNotifyTarget(id: number): Promise<void> {
  await send('POST', `/api/notifications/${id}/test`)
}

export async function testNotifyURL(url: string): Promise<void> {
  await send('POST', '/api/notifications/test', { url })
}

export function fetchPreferences(): Promise<Preferences> {
  return fetchJSON('/api/preferences')
}

export async function savePreferences(p: Preferences): Promise<Preferences> {
  const res = await send('PUT', '/api/preferences', p)
  return (await res.json()) as Preferences
}

export function fetchReview(filter: ReviewFilter, q: string): Promise<ReviewItem[]> {
  const params = new URLSearchParams({ filter, q })
  return fetchJSON(`/api/review?${params.toString()}`)
}

export async function setReviewDecision(asins: string[], decision: ReviewDecision): Promise<void> {
  await send('PUT', '/api/review/decision', { asins, decision })
}

export function previewRemove(asin: string): Promise<RemovePreview> {
  return fetchJSON(`/api/review/${encodeURIComponent(asin)}/remove`)
}

export async function removeFromHardcover(asin: string, token: string): Promise<void> {
  await send('POST', `/api/review/${encodeURIComponent(asin)}/remove`, { token })
}

// previewEditionFixes lists the books on your Hardcover shelf that aren't
// on the audiobook edition linked to your Audible copy. includeOwn adds
// the books that were on the shelf before the app.
export function previewEditionFixes(includeOwn: boolean): Promise<EditionFixPreview> {
  return fetchJSON(`/api/edition-fixes/preview${includeOwn ? '?own=1' : ''}`)
}

// editionFixBody is the request that moves exactly these books.
// includeOwn is the user's "include books that were on my shelf" choice:
// without it the server moves none of their own entries.
export function editionFixBody(books: EditionFix[], includeOwn: boolean): string {
  return JSON.stringify({
    includeOwn,
    books: books.map((b) => ({ asin: b.asin, userBookId: b.userBookId, fromEditionId: b.fromEditionId, toEditionId: b.toEditionId })),
  })
}

// queueEditionFixes moves exactly the books confirmed from the preview;
// any that changed since are skipped.
export function queueEditionFixes(books: EditionFix[], includeOwn: boolean): Promise<EditionFixResult> {
  return fetchJSON('/api/edition-fixes', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: editionFixBody(books, includeOwn),
  })
}

// retryEditionFix moves the reads a part-done move left behind.
export async function retryEditionFix(asin: string): Promise<void> {
  await fetchOK(`/api/edition-fixes/${encodeURIComponent(asin)}/retry`, { method: 'POST' })
}

export function fetchEditionFixes(): Promise<EditionFixes> {
  return fetchJSON('/api/edition-fixes')
}

export function cancelEditionFixes(): Promise<{ cancelled: number }> {
  return fetchJSON('/api/edition-fixes/cancel', { method: 'POST' })
}

export async function clearEditionFixes(): Promise<void> {
  await fetchOK('/api/edition-fixes/clear', { method: 'POST' })
}

// putBackEdition moves a fixed book back to the edition it had.
export async function putBackEdition(asin: string): Promise<void> {
  await fetchOK(`/api/edition-fixes/${encodeURIComponent(asin)}/put-back`, { method: 'POST' })
}

// previewReadDateFixes lists the reads the app added whose dates are the
// sync day, with the dates they would get.
export function previewReadDateFixes(): Promise<ReadDatePreview> {
  return fetchJSON('/api/read-date-fixes/preview')
}

// queueReadDateFixes changes exactly the reads confirmed from the preview;
// any that changed since are skipped.
export function queueReadDateFixes(reads: ReadDateFix[]): Promise<EditionFixResult> {
  return fetchJSON('/api/read-date-fixes', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      reads: reads.map((r) => ({ readId: r.readId, started: r.started, finished: r.finished, newStarted: r.newStarted, newFinished: r.newFinished })),
    }),
  })
}

export function fetchReadDateFixes(): Promise<ReadDateFixes> {
  return fetchJSON('/api/read-date-fixes')
}

export function cancelReadDateFixes(): Promise<{ cancelled: number }> {
  return fetchJSON('/api/read-date-fixes/cancel', { method: 'POST' })
}

export async function clearReadDateFixes(): Promise<void> {
  await fetchOK('/api/read-date-fixes/clear', { method: 'POST' })
}

// putBackReadDates restores a changed read's earlier dates.
export async function putBackReadDates(readId: number): Promise<void> {
  await fetchOK(`/api/read-date-fixes/${readId}/put-back`, { method: 'POST' })
}
