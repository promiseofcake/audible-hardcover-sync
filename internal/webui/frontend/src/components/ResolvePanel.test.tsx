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

  it('offers an add from Audible', async () => {
    vi.spyOn(api, 'searchHardcover').mockResolvedValue([])
    const imp = vi.spyOn(api, 'importFromAudible').mockResolvedValue({ status: 'added', hardcoverBookId: 10, editionId: 55, linked: true })
    const onImported = vi.fn()
    const user = userEvent.setup()
    render(<ResolvePanel book={book} onConfirm={() => {}} onImported={onImported} />)

    await user.click(screen.getByRole('button', { name: 'Add to Hardcover from Audible' }))
    expect(imp).toHaveBeenCalledWith('B08GB58KD5', undefined, false)
    expect(onImported).toHaveBeenCalledWith(expect.objectContaining({ hardcoverBookId: 10 }))
  })
})
