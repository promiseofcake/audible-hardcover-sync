import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import ResolvePanel from './ResolvePanel'
import { searchPrefill } from '../match'
import * as api from '../api'
import type { UnmatchedBook } from '../types'

const book: UnmatchedBook = { asin: 'B08GB58KD5', title: 'Dune', author: 'Frank Herbert', status: 'in_progress', percentComplete: 10 }

describe('ResolvePanel', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('prefills the search with the title and author', async () => {
    const search = vi.spyOn(api, 'searchHardcover').mockResolvedValue([])
    render(<ResolvePanel book={book} onConfirm={() => {}} />)
    expect(screen.getByRole('textbox')).toHaveValue('Dune Frank Herbert')
    await vi.waitFor(() => expect(search).toHaveBeenCalledWith('B08GB58KD5', 'Dune Frank Herbert'))
  })

  it('leaves out a missing author', () => {
    expect(searchPrefill({ title: ' Dune ', author: '' })).toBe('Dune')
  })
})

describe('ResolvePanel search errors', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('shows the error and hides Add while the search fails', async () => {
    vi.spyOn(api, 'searchHardcover').mockRejectedValue(new Error('502 Bad Gateway: hardcover search unavailable'))
    render(<ResolvePanel book={book} onConfirm={() => {}} onImported={() => {}} />)
    expect(await screen.findByRole('alert')).toHaveTextContent("Couldn't search Hardcover")
    expect(screen.queryByText(/No matches yet/)).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Add to Hardcover from Audible' })).not.toBeInTheDocument()
  })

  it('offers Add again once a search works', async () => {
    vi.spyOn(api, 'searchHardcover')
      .mockRejectedValueOnce(new Error('down'))
      .mockResolvedValue([])
    const user = userEvent.setup()
    render(<ResolvePanel book={book} onConfirm={() => {}} onImported={() => {}} />)
    await screen.findByRole('alert')
    await user.type(screen.getByRole('textbox'), ' ')
    expect(await screen.findByRole('button', { name: 'Add to Hardcover from Audible' })).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })
})

describe('ResolvePanel Not wanted', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    vi.spyOn(api, 'searchHardcover').mockResolvedValue([])
  })

  it('offers Not wanted and calls it', async () => {
    const onNotWanted = vi.fn()
    const user = userEvent.setup()
    render(<ResolvePanel book={book} onConfirm={() => {}} onNotWanted={onNotWanted} />)
    await user.click(screen.getByRole('button', { name: 'Not wanted' }))
    expect(onNotWanted).toHaveBeenCalledTimes(1)
  })

  it('stays available while the search fails', async () => {
    vi.spyOn(api, 'searchHardcover').mockRejectedValue(new Error('down'))
    render(<ResolvePanel book={book} onConfirm={() => {}} onNotWanted={() => {}} />)
    await screen.findByRole('alert')
    expect(screen.getByRole('button', { name: 'Not wanted' })).toBeInTheDocument()
  })
})

