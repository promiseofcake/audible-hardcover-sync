import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import EditionsPage from './EditionsPage'
import * as api from '../api'
import type { ImportItem, MissingEdition } from '../types'

const dune: MissingEdition = {
  asin: 'B08GB58KD5', title: 'Dune', author: 'Frank Herbert', hardcoverBookId: 10, slug: 'dune', hasAudiobook: false,
}

const item: ImportItem = { asin: 'B08GB58KD5', title: 'Dune', author: 'Frank Herbert', status: 'queued', position: 1 }

describe('EditionsPage', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('queues the audiobook edition for the matched book and reloads once added', async () => {
    const list = vi.spyOn(api, 'fetchMissingEditions').mockResolvedValueOnce([dune]).mockResolvedValue([])
    vi.spyOn(api, 'fetchQueuedImport')
      .mockResolvedValueOnce(null)
      .mockResolvedValue({ ...item, status: 'done', hardcoverBookId: 10, editionId: 55, linked: true })
    const imp = vi.spyOn(api, 'importFromAudible').mockResolvedValue(item)
    render(<EditionsPage />)

    expect(await screen.findByText('Hardcover has no audiobook edition of this book.')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'View on Hardcover' })).toHaveAttribute('href', 'https://hardcover.app/books/dune')
    await waitFor(() => expect(api.fetchQueuedImport).toHaveBeenCalledTimes(1))
    vi.useFakeTimers({ shouldAdvanceTime: true })
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    await user.click(screen.getByRole('button', { name: 'Add from Audible' }))
    expect(imp).toHaveBeenCalledWith('B08GB58KD5', 10)
    await screen.findByRole('status')
    await vi.advanceTimersByTimeAsync(4500)
    expect(await screen.findByText('Added the audiobook of “Dune” to Hardcover.')).toBeInTheDocument()
    await waitFor(() => expect(list).toHaveBeenCalledTimes(2))
    vi.useRealTimers()
  })

  it('adds all missing audiobooks after asking', async () => {
    vi.spyOn(api, 'fetchMissingEditions').mockResolvedValue([dune, { ...dune, asin: 'B000000002', title: 'Dune Messiah' }])
    vi.spyOn(api, 'fetchQueuedImport').mockResolvedValue(null)
    const all = vi.spyOn(api, 'addAllMissing').mockResolvedValue({ added: 2, alreadyQueued: 0 })
    const onQueued = vi.fn()
    const user = userEvent.setup()
    render(<EditionsPage onQueued={onQueued} />)

    await user.click(await screen.findByRole('button', { name: 'Add all missing (2)' }))
    expect(all).not.toHaveBeenCalled()
    expect(screen.getByRole('dialog')).toHaveTextContent("adds 2 audiobooks to Hardcover's shared catalog")
    await user.click(screen.getByRole('button', { name: 'Add 2 audiobooks' }))
    expect(all).toHaveBeenCalledTimes(1)
    expect(onQueued).toHaveBeenCalledTimes(1)
    expect(await screen.findByText('Queued 2 audiobooks to add from Audible, one at a time.')).toBeInTheDocument()
  })

  it('cancels Add all missing without queuing', async () => {
    vi.spyOn(api, 'fetchMissingEditions').mockResolvedValue([dune, { ...dune, asin: 'B000000002' }])
    vi.spyOn(api, 'fetchQueuedImport').mockResolvedValue(null)
    const all = vi.spyOn(api, 'addAllMissing')
    const user = userEvent.setup()
    render(<EditionsPage />)
    await user.click(await screen.findByRole('button', { name: 'Add all missing (2)' }))
    await user.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(all).not.toHaveBeenCalled()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('dismisses a book', async () => {
    vi.spyOn(api, 'fetchQueuedImport').mockResolvedValue(null)
    vi.spyOn(api, 'fetchMissingEditions').mockResolvedValueOnce([dune]).mockResolvedValue([])
    const dismiss = vi.spyOn(api, 'dismissMissingEdition').mockResolvedValue()
    const user = userEvent.setup()
    render(<EditionsPage />)

    await user.click(await screen.findByRole('button', { name: 'Dismiss' }))
    expect(dismiss).toHaveBeenCalledWith('B08GB58KD5')
    expect(await screen.findByText(/No books are missing their audiobook edition so far/)).toBeInTheDocument()
  })
})
