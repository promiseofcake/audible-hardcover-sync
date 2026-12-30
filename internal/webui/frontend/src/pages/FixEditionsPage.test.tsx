import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import FixEditionsPage from './FixEditionsPage'
import * as api from '../api'
import type { EditionFix, EditionFixes } from '../types'

const frozen: EditionFix = {
  asin: 'B07FROZEN2', title: 'Frozen 2: Forest of Shadows', author: 'Kamilla Benko', userBookId: 101,
  fromEditionId: 7, fromAudiobook: false, toEditionId: 10, created: true, slug: 'frozen-2',
}
const own: EditionFix = { ...frozen, asin: 'B000000002', title: 'Own Book', userBookId: 102, fromEditionId: 8, toEditionId: 20, created: false }

function fixesOf(items: EditionFix[]): EditionFixes {
  const count = (s: EditionFix['status']) => items.filter((i) => i.status === s).length
  return {
    items, queued: count('queued'), running: count('running'), done: count('done'),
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
      .mockResolvedValueOnce({ books: [frozen], ownHidden: 1 })
      .mockResolvedValueOnce({ books: [frozen, own], ownHidden: 0 })
    const queue = vi.spyOn(api, 'queueEditionFixes').mockResolvedValue({ added: 2, skipped: 0 })
    const user = userEvent.setup()
    render(<FixEditionsPage />)

    await user.click(await screen.findByRole('button', { name: 'Find books to fix' }))
    expect(preview).toHaveBeenCalledWith(false)
    expect(await screen.findByText('1 book from your own entries is left out.')).toBeInTheDocument()
    expect(screen.getByText('Print or ebook edition → Audible audiobook')).toBeInTheDocument()
    expect(queue).not.toHaveBeenCalled()

    await user.click(screen.getByRole('checkbox', { name: 'Include books that were on my shelf before the app' }))
    expect(preview).toHaveBeenLastCalledWith(true)
    await user.click(await screen.findByRole('button', { name: 'Move 2 books' }))
    expect(queue).toHaveBeenCalledWith([frozen, own])
    expect(await screen.findByText('Moving 2 books to the audiobook edition, one at a time.')).toBeInTheDocument()
    expect(await screen.findByRole('button', { name: 'Stop waiting moves' })).toBeInTheDocument()
  })

  it('puts a moved book back', async () => {
    vi.spyOn(api, 'fetchEditionFixes')
      .mockResolvedValueOnce(fixesOf([{ ...frozen, status: 'done', message: 'Moved to the audiobook edition' }]))
      .mockResolvedValue(fixesOf([{ ...frozen, status: 'restored', message: 'Put back on its earlier edition' }]))
    const putBack = vi.spyOn(api, 'putBackEdition').mockResolvedValue()
    const user = userEvent.setup()
    render(<FixEditionsPage />)

    expect(await screen.findByText('Moved')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Put back' }))
    expect(putBack).toHaveBeenCalledWith('B07FROZEN2')
    expect(await screen.findByText('Put back on its earlier edition')).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Put back' })).not.toBeInTheDocument())
  })

  it('shows why a book was left alone', async () => {
    vi.spyOn(api, 'fetchEditionFixes').mockResolvedValue(
      fixesOf([{ ...frozen, status: 'skipped', message: 'Left alone: its edition changed on Hardcover since you looked' }]),
    )
    render(<FixEditionsPage />)
    expect(await screen.findByText('Left alone: its edition changed on Hardcover since you looked')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Clear finished' })).toBeInTheDocument()
  })
})
