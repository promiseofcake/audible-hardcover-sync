import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import ResolvePanel from './ResolvePanel'
import AddFromAudible from './AddFromAudible'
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

    await user.click(await screen.findByRole('button', { name: 'Add to Hardcover from Audible' }))
    expect(imp).toHaveBeenCalledWith('B08GB58KD5', undefined, false, undefined)
    expect(onImported).toHaveBeenCalledWith(expect.objectContaining({ hardcoverBookId: 10 }))
  })
})

describe('AddFromAudible check again', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('checks the pending import without importing again', async () => {
    vi.spyOn(api, 'searchHardcover').mockResolvedValue([])
    const imp = vi
      .spyOn(api, 'importFromAudible')
      .mockResolvedValueOnce({ status: 'pending', hardcoverBookId: 10 })
      .mockResolvedValueOnce({ status: 'added', hardcoverBookId: 10, editionId: 55, linked: true })
    const user = userEvent.setup()
    render(<ResolvePanel book={book} onConfirm={() => {}} onImported={() => {}} />)

    await user.click(await screen.findByRole('button', { name: 'Add to Hardcover from Audible' }))
    await user.click(await screen.findByRole('button', { name: 'Check again' }))
    expect(imp).toHaveBeenNthCalledWith(2, 'B08GB58KD5', undefined, true, undefined)
  })

  it('offers Check again for an import pending since before a reload', async () => {
    vi.spyOn(api, 'searchHardcover').mockResolvedValue([])
    render(<ResolvePanel book={{ ...book, importPending: true }} onConfirm={() => {}} onImported={() => {}} />)
    expect(screen.getByRole('button', { name: 'Check again' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Add to Hardcover from Audible' })).not.toBeInTheDocument()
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

describe('AddFromAudible landed elsewhere', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('says where the import landed and links to it', async () => {
    vi.spyOn(api, 'importFromAudible').mockResolvedValue({
      status: 'elsewhere',
      message: 'Hardcover put this on another book instead of adding the audiobook, so nothing was matched.',
      hardcoverBookId: 55,
      slug: 'i-am-cowboy',
    })
    const onAdded = vi.fn()
    const user = userEvent.setup()
    render(<AddFromAudible asin="B0106GNI6K" label="Add to Hardcover from Audible" onAdded={onAdded} />)
    await user.click(screen.getByRole('button', { name: 'Add to Hardcover from Audible' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Hardcover put this on another book')
    expect(screen.getByRole('link', { name: /Open the book it landed on/ })).toHaveAttribute('href', 'https://hardcover.app/books/i-am-cowboy')
    expect(onAdded).not.toHaveBeenCalled()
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

describe('AddFromAudible pending', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('checks a pending import again by itself', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    const spy = vi.spyOn(api, 'importFromAudible')
      .mockResolvedValueOnce({ status: 'pending', operationId: 'op-1' })
      .mockResolvedValueOnce({ status: 'added', hardcoverBookId: 10, slug: 'dune', linked: true })
    const onAdded = vi.fn()
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    render(<AddFromAudible asin="B08GB58KD5" label="Add to Hardcover from Audible" onAdded={onAdded} />)
    await user.click(screen.getByRole('button', { name: 'Add to Hardcover from Audible' }))
    await screen.findByRole('status')
    await vi.advanceTimersByTimeAsync(5000)
    await vi.waitFor(() => expect(onAdded).toHaveBeenCalled())
    expect(spy).toHaveBeenLastCalledWith('B08GB58KD5', undefined, true, 'op-1')
    vi.useRealTimers()
  })
})

describe('AddFromAudible terminal failures', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('brings the Add button back when a pending import fails', async () => {
    vi.spyOn(api, 'importFromAudible').mockRejectedValue(new Error("Hardcover couldn't import it from Audible."))
    const user = userEvent.setup()
    render(<AddFromAudible asin="B08GB58KD5" label="Add to Hardcover from Audible" initiallyPending onAdded={() => {}} />)
    await user.click(screen.getByRole('button', { name: 'Check again' }))
    expect(await screen.findByRole('alert')).toHaveTextContent("couldn't import")
    expect(screen.getByRole('button', { name: 'Add to Hardcover from Audible' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Check again' })).not.toBeInTheDocument()
  })
})
