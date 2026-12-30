import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import AddFromAudible from './AddFromAudible'
import ResolvePanel from './ResolvePanel'
import * as api from '../api'
import type { ImportItem, UnmatchedBook } from '../types'

const base: ImportItem = { asin: 'B08GB58KD5', title: 'Dune', author: 'Frank Herbert', status: 'queued', position: 1 }

describe('AddFromAudible', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('queues the import and reports it once it is added', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    vi.spyOn(api, 'fetchQueuedImport')
      .mockResolvedValueOnce(null) // on load
      .mockResolvedValueOnce({ ...base, status: 'running', position: 1 })
      .mockResolvedValue({ ...base, status: 'done', hardcoverBookId: 10, editionId: 55, linked: true })
    const imp = vi.spyOn(api, 'importFromAudible').mockResolvedValue({ ...base, position: 3 })
    const onAdded = vi.fn()
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    render(<AddFromAudible asin="B08GB58KD5" hardcoverBookId={10} label="Add from Audible" onAdded={onAdded} />)

    await user.click(await screen.findByRole('button', { name: 'Add from Audible' }))
    expect(imp).toHaveBeenCalledWith('B08GB58KD5', 10)
    expect(await screen.findByText('Waiting to be added from Audible (#3 in line).')).toBeInTheDocument()
    await vi.advanceTimersByTimeAsync(4000)
    expect(await screen.findByText('Adding it from Audible…')).toBeInTheDocument()
    await vi.advanceTimersByTimeAsync(4000)
    await vi.waitFor(() => expect(onAdded).toHaveBeenCalledTimes(1))
    expect(onAdded).toHaveBeenCalledWith(expect.objectContaining({ hardcoverBookId: 10 }))
    expect(await screen.findByText('Added to Hardcover.')).toBeInTheDocument()
  })

  it('keeps a press when an earlier read answers after it', async () => {
    let answerLoad: (it: ImportItem | null) => void = () => {}
    vi.spyOn(api, 'fetchQueuedImport').mockReturnValueOnce(new Promise((resolve) => (answerLoad = resolve)))
    vi.spyOn(api, 'importFromAudible').mockResolvedValue({ ...base, position: 1 })
    const user = userEvent.setup()
    render(<AddFromAudible asin="B08GB58KD5" label="Add from Audible" onAdded={() => {}} />)
    await user.click(screen.getByRole('button', { name: 'Add from Audible' }))
    expect(await screen.findByText('Waiting to be added from Audible (#1 in line).')).toBeInTheDocument()
    answerLoad(null)
    await new Promise((r) => setTimeout(r, 10))
    expect(screen.getByText('Waiting to be added from Audible (#1 in line).')).toBeInTheDocument()
  })

  it('shows a waiting import after a reload, and can drop it', async () => {
    vi.spyOn(api, 'fetchQueuedImport').mockResolvedValue({ ...base, position: 2 })
    const cancel = vi.spyOn(api, 'cancelImport').mockResolvedValue()
    const user = userEvent.setup()
    render(<AddFromAudible asin="B08GB58KD5" label="Add from Audible" onAdded={() => {}} />)

    expect(await screen.findByText('Waiting to be added from Audible (#2 in line).')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: "Don't add" }))
    expect(cancel).toHaveBeenCalledWith('B08GB58KD5')
    expect(await screen.findByRole('button', { name: 'Add from Audible' })).toBeInTheDocument()
  })

  it('says what a waiting import waits on', async () => {
    vi.spyOn(api, 'fetchQueuedImport').mockResolvedValue({ ...base, message: 'Hardcover is still fetching it from Audible' })
    render(<AddFromAudible asin="B08GB58KD5" label="Add from Audible" onAdded={() => {}} />)
    expect(await screen.findByText('Hardcover is still fetching it from Audible.')).toBeInTheDocument()
  })

  it('does not report an old finished import as new', async () => {
    vi.spyOn(api, 'fetchQueuedImport').mockResolvedValue({ ...base, status: 'done', linked: true })
    const onAdded = vi.fn()
    render(<AddFromAudible asin="B08GB58KD5" label="Add from Audible" onAdded={onAdded} />)
    expect(await screen.findByText('Added to Hardcover.')).toBeInTheDocument()
    expect(onAdded).not.toHaveBeenCalled()
  })

  it('shows why an import failed and offers to try again', async () => {
    vi.spyOn(api, 'fetchQueuedImport').mockResolvedValue({
      ...base, status: 'failed', message: "Your Hardcover token can't add books to Hardcover's catalog.",
    })
    render(<AddFromAudible asin="B08GB58KD5" label="Add from Audible" onAdded={() => {}} />)
    expect(await screen.findByRole('alert')).toHaveTextContent("can't add books")
    expect(screen.getByRole('button', { name: 'Try again' })).toBeInTheDocument()
  })

  it('shows a refused request', async () => {
    vi.spyOn(api, 'fetchQueuedImport').mockResolvedValue(null)
    vi.spyOn(api, 'importFromAudible').mockRejectedValue(new Error('this book is matched to another Hardcover book now: reload the page'))
    const user = userEvent.setup()
    render(<AddFromAudible asin="B08GB58KD5" label="Add from Audible" onAdded={() => {}} />)
    await user.click(await screen.findByRole('button', { name: 'Add from Audible' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('matched to another Hardcover book')
    expect(screen.getByRole('button', { name: 'Add from Audible' })).toBeInTheDocument()
  })

  it('says where the import landed and links to it', async () => {
    vi.spyOn(api, 'fetchQueuedImport').mockResolvedValue({
      ...base,
      asin: 'B0106GNI6K',
      status: 'elsewhere',
      message: 'Hardcover put this on another book instead of adding the audiobook, so nothing was matched.',
      hardcoverBookId: 55,
      slug: 'i-am-cowboy',
    })
    const onAdded = vi.fn()
    render(<AddFromAudible asin="B0106GNI6K" label="Add to Hardcover from Audible" onAdded={onAdded} />)
    expect(await screen.findByRole('alert')).toHaveTextContent('Hardcover put this on another book')
    expect(screen.getByRole('link', { name: /Open the book it landed on/ })).toHaveAttribute('href', 'https://hardcover.app/books/i-am-cowboy')
    expect(screen.getByRole('button', { name: 'Check again' })).toBeInTheDocument()
    expect(onAdded).not.toHaveBeenCalled()
  })
})

describe('ResolvePanel Add from Audible', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('queues an import without a chosen book', async () => {
    const book: UnmatchedBook = { asin: 'B08GB58KD5', title: 'Dune', author: 'Frank Herbert', status: 'in_progress', percentComplete: 10 }
    vi.spyOn(api, 'searchHardcover').mockResolvedValue([])
    vi.spyOn(api, 'fetchQueuedImport').mockResolvedValue(null)
    const imp = vi.spyOn(api, 'importFromAudible').mockResolvedValue(base)
    const user = userEvent.setup()
    render(<ResolvePanel book={book} onConfirm={() => {}} onImported={() => {}} />)
    await user.click(await screen.findByRole('button', { name: 'Add to Hardcover from Audible' }))
    expect(imp).toHaveBeenCalledWith('B08GB58KD5', undefined)
  })
})
