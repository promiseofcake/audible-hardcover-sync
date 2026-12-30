import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import EditionsPage from './EditionsPage'
import * as api from '../api'
import type { MissingEdition } from '../types'

const dune: MissingEdition = {
  asin: 'B08GB58KD5', title: 'Dune', author: 'Frank Herbert', hardcoverBookId: 10, slug: 'dune', hasAudiobook: false,
}

describe('EditionsPage', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('adds the audiobook edition to the matched book', async () => {
    const list = vi.spyOn(api, 'fetchMissingEditions').mockResolvedValueOnce([dune]).mockResolvedValue([])
    const imp = vi.spyOn(api, 'importFromAudible').mockResolvedValue({ status: 'added', hardcoverBookId: 10, editionId: 55, linked: true })
    const user = userEvent.setup()
    render(<EditionsPage />)

    expect(await screen.findByText('Hardcover has no audiobook edition of this book.')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'View on Hardcover' })).toHaveAttribute('href', 'https://hardcover.app/books/dune')
    await user.click(screen.getByRole('button', { name: 'Add from Audible' }))

    expect(imp).toHaveBeenCalledWith('B08GB58KD5', 10, false, undefined)
    expect(await screen.findByText('Added the audiobook of “Dune” to Hardcover.')).toBeInTheDocument()
    await waitFor(() => expect(list).toHaveBeenCalledTimes(2))
  })

  it('checks a pending import again without importing again', async () => {
    vi.spyOn(api, 'fetchMissingEditions').mockResolvedValue([dune])
    const imp = vi
      .spyOn(api, 'importFromAudible')
      .mockResolvedValueOnce({ status: 'pending' })
      .mockResolvedValueOnce({ status: 'added', hardcoverBookId: 10, editionId: 55, linked: true })
    const user = userEvent.setup()
    render(<EditionsPage />)

    await user.click(await screen.findByRole('button', { name: 'Add from Audible' }))
    await user.click(await screen.findByRole('button', { name: 'Check again' }))
    expect(imp).toHaveBeenNthCalledWith(2, 'B08GB58KD5', 10, true, undefined)
  })

  it('shows why an import failed', async () => {
    vi.spyOn(api, 'fetchMissingEditions').mockResolvedValue([dune])
    vi.spyOn(api, 'importFromAudible').mockRejectedValue(new Error("Your Hardcover token can't add books to Hardcover's catalog."))
    const user = userEvent.setup()
    render(<EditionsPage />)

    await user.click(await screen.findByRole('button', { name: 'Add from Audible' }))
    expect(await screen.findByRole('alert')).toHaveTextContent("can't add books")
  })

  it('dismisses a book', async () => {
    vi.spyOn(api, 'fetchMissingEditions').mockResolvedValueOnce([dune]).mockResolvedValue([])
    const dismiss = vi.spyOn(api, 'dismissMissingEdition').mockResolvedValue()
    const user = userEvent.setup()
    render(<EditionsPage />)

    await user.click(await screen.findByRole('button', { name: 'Dismiss' }))
    expect(dismiss).toHaveBeenCalledWith('B08GB58KD5')
    expect(await screen.findByText('Every synced book has its audiobook edition on Hardcover.')).toBeInTheDocument()
  })
})
