import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import FixEditionsPage from './FixEditionsPage'
import { firstBatch } from './fixEditions'
import * as api from '../api'
import type { EditionFix, EditionFixes, EditionFixPreview } from '../types'

const frozen: EditionFix = {
  asin: 'B07FROZEN2', title: 'Frozen 2: Forest of Shadows', author: 'Kamilla Benko', userBookId: 101,
  fromEditionId: 7, fromFormat: 'other', toEditionId: 10, created: true, slug: 'frozen-2',
}
const own: EditionFix = { ...frozen, asin: 'B000000002', title: 'Own Book', userBookId: 102, fromEditionId: 8, toEditionId: 20, created: false }

function previewOf(books: EditionFix[], ownHidden = 0, extra: Partial<EditionFixPreview> = {}): EditionFixPreview {
  return { books, ownHidden, noEdition: [], batchLimit: 1000, ...extra }
}

function fixesOf(items: EditionFix[]): EditionFixes {
  const count = (s: EditionFix['status']) => items.filter((i) => i.status === s).length
  return {
    items, queued: count('queued'), running: count('running'), done: count('done'), partial: count('partial'),
    skipped: count('skipped'), failed: count('failed'), restored: count('restored'),
  }
}

describe('FixEditionsPage', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('previews app-added books, can include own entries, and moves exactly the confirmed list', async () => {
    vi.spyOn(api, 'fetchEditionFixes')
      .mockResolvedValueOnce(fixesOf([]))
      .mockResolvedValue(fixesOf([{ ...frozen, status: 'queued' }, { ...own, status: 'queued' }]))
    const preview = vi.spyOn(api, 'previewEditionFixes')
      .mockResolvedValueOnce(previewOf([frozen], 1))
      .mockResolvedValueOnce(previewOf([frozen, own]))
    const queue = vi.spyOn(api, 'queueEditionFixes').mockResolvedValue({ added: 2, skipped: 0 })
    const user = userEvent.setup()
    render(<FixEditionsPage />)

    await user.click(await screen.findByRole('button', { name: 'Find books to fix' }))
    expect(preview).toHaveBeenCalledWith(false)
    expect(await screen.findByText('1 book is not on the audiobook edition.')).toBeInTheDocument()
    expect(screen.getByText('Print or ebook → Audiobook')).toBeInTheDocument()
    expect(queue).not.toHaveBeenCalled()

    await user.click(screen.getByRole('checkbox', { name: 'Also show books I added myself' }))
    expect(preview).toHaveBeenLastCalledWith(true)
    await user.click(await screen.findByRole('button', { name: 'Move 2 books' }))
    expect(queue).toHaveBeenCalledWith([frozen, own], true)
    expect(await screen.findByText('Moving 2 books.')).toBeInTheDocument()
    expect(await screen.findByRole('button', { name: 'Stop' })).toBeInTheDocument()
  })

  it('puts a moved book back', async () => {
    vi.spyOn(api, 'fetchEditionFixes')
      .mockResolvedValueOnce(fixesOf([{ ...frozen, status: 'done', message: '' }]))
      .mockResolvedValue(fixesOf([{ ...frozen, status: 'restored', message: '' }]))
    const putBack = vi.spyOn(api, 'putBackEdition').mockResolvedValue()
    const user = userEvent.setup()
    render(<FixEditionsPage />)

    expect(await screen.findByText('Moved')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Put back' }))
    expect(putBack).toHaveBeenCalledWith('B07FROZEN2')
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Put back' })).not.toBeInTheDocument())
    expect(screen.getByText('Put back')).toBeInTheDocument()
  })

  it('shows why a book was left alone', async () => {
    vi.spyOn(api, 'fetchEditionFixes').mockResolvedValue(
      fixesOf([{ ...frozen, status: 'skipped', message: 'Skipped: its edition changed on Hardcover' }]),
    )
    render(<FixEditionsPage />)
    expect(await screen.findByText('Skipped: its edition changed on Hardcover')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Clear finished' })).toBeInTheDocument()
  })

  it('moves a large list in batches and only the ticked books', async () => {
    vi.spyOn(api, 'fetchEditionFixes').mockResolvedValue(fixesOf([]))
    const books = [frozen, { ...frozen, asin: 'B2', title: 'Second' }, { ...frozen, asin: 'B3', title: 'Third' }]
    vi.spyOn(api, 'previewEditionFixes').mockResolvedValue(previewOf(books, 0, { batchLimit: 2 }))
    const queue = vi.spyOn(api, 'queueEditionFixes').mockResolvedValue({ added: 1, skipped: 0 })
    const user = userEvent.setup()
    render(<FixEditionsPage />)

    await user.click(await screen.findByRole('button', { name: 'Find books to fix' }))
    expect(await screen.findByText('3 books are not on the audiobook edition.')).toBeInTheDocument()
    expect(screen.getByText('The first 2 are ticked. Do the rest in a second round.')).toBeInTheDocument()
    expect(screen.getByRole('checkbox', { name: 'Move Third' })).not.toBeChecked()
    // Ticking a third goes past the limit: Move is held.
    await user.click(screen.getByRole('checkbox', { name: 'Move Third' }))
    expect(screen.getByText('Tick at most 2 books.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Move 3 books' })).toBeDisabled()
    // Untick two: only the one left moves.
    await user.click(screen.getByRole('checkbox', { name: 'Move Third' }))
    await user.click(screen.getByRole('checkbox', { name: 'Move Second' }))
    await user.click(screen.getByRole('button', { name: 'Move 1 book' }))
    expect(queue).toHaveBeenCalledWith([frozen], false)
    expect(await screen.findByText('Moving 1 book.')).toBeInTheDocument()
  })

  it('lists books with no edition apart and does not move them', async () => {
    vi.spyOn(api, 'fetchEditionFixes').mockResolvedValue(fixesOf([]))
    vi.spyOn(api, 'previewEditionFixes').mockResolvedValue(
      previewOf([], 0, { noEdition: [{ ...frozen, fromEditionId: null, fromFormat: '' }] }),
    )
    const user = userEvent.setup()
    render(<FixEditionsPage />)
    await user.click(await screen.findByRole('button', { name: 'Find books to fix' }))
    expect(await screen.findByText('Skipped, no edition set: pick one on Hardcover.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^Move/ })).not.toBeInTheDocument()
  })

  it('flags a part-done move, retries it and can put it back', async () => {
    const partial: EditionFix = { ...frozen, status: 'partial', movedReads: 3, pendingReads: 2, message: "2 of 5 reads didn't move (HTTP 502)" }
    vi.spyOn(api, 'fetchEditionFixes').mockResolvedValueOnce(fixesOf([partial])).mockResolvedValue(fixesOf([{ ...frozen, status: 'queued' }]))
    const retry = vi.spyOn(api, 'retryEditionFix').mockResolvedValue()
    const user = userEvent.setup()
    render(<FixEditionsPage />)

    expect(await screen.findByText('Needs attention')).toBeInTheDocument()
    expect(screen.getByText('2 of 5 reads didn\'t move (HTTP 502)')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Put back' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Clear finished' })).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Retry' }))
    expect(retry).toHaveBeenCalledWith('B07FROZEN2')
    expect(await screen.findByText('Waiting')).toBeInTheDocument()
  })

  it('names the earlier edition by what is known of it', async () => {
    vi.spyOn(api, 'fetchEditionFixes').mockResolvedValue(
      fixesOf([
        { ...frozen, status: 'done', fromFormat: 'audiobook' },
        { ...own, status: 'done', fromFormat: '' },
      ]),
    )
    render(<FixEditionsPage />)
    expect(await screen.findByText('Other audiobook → Audiobook')).toBeInTheDocument()
    expect(screen.getByText('Earlier edition → Audiobook · added by you')).toBeInTheDocument()
  })
})

describe('firstBatch', () => {
  const many = Array.from({ length: 50 }, (_, i) => ({ ...frozen, asin: `B${String(i).padStart(9, '0')}` }))
  it('keeps to the count limit', () => {
    expect(firstBatch(many, 10, false)).toHaveLength(10)
    expect(firstBatch(many.slice(0, 3), 10, false)).toHaveLength(3)
  })
  it('keeps the request under the byte limit', () => {
    const batch = firstBatch(many, 50, true, 1000)
    expect(batch.length).toBeGreaterThan(0)
    expect(batch.length).toBeLessThan(50)
    expect(api.editionFixBody(batch, true).length).toBeLessThanOrEqual(1000)
  })
})
