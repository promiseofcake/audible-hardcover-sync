import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import AddFromAudible from './AddFromAudible'
import ResolvePanel from './ResolvePanel'
import * as api from '../api'
import type { ImportItem, UnmatchedBook } from '../types'
import { WithQueue } from '../testQueue'
import { queueOf } from '../testQueueData'

const base: ImportItem = { asin: 'B08GB58KD5', title: 'Dune', author: 'Frank Herbert', status: 'queued', position: 1 }

function renderRow(onAdded = vi.fn(), props: Partial<Parameters<typeof AddFromAudible>[0]> = {}) {
  render(
    <WithQueue>
      <AddFromAudible asin="B08GB58KD5" label="Add from Audible" onAdded={onAdded} {...props} />
    </WithQueue>,
  )
  return onAdded
}

describe('AddFromAudible', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('queues the import and reports it once it is added', async () => {
    const load = vi
      .spyOn(api, 'fetchImportQueue')
      .mockResolvedValueOnce(queueOf([]))
      .mockResolvedValueOnce(queueOf([{ ...base, position: 3 }]))
      .mockResolvedValueOnce(queueOf([{ ...base, status: 'running', position: undefined }]))
      .mockResolvedValue(queueOf([{ ...base, status: 'done', hardcoverBookId: 10, editionId: 55, linked: true }]))
    const imp = vi.spyOn(api, 'importFromAudible').mockResolvedValue({ ...base, position: 3 })
    const onAdded = renderRow(vi.fn(), { hardcoverBookId: 10 })
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Add from Audible' }))
    expect(imp).toHaveBeenCalledWith('B08GB58KD5', 10)
    expect(await screen.findByText('Waiting to add · #3 in line')).toBeInTheDocument()
    expect(await screen.findByText('Adding from Audible', {}, { timeout: 5000 })).toBeInTheDocument()
    expect(await screen.findByText('Added to Hardcover', {}, { timeout: 5000 })).toBeInTheDocument()
    expect(onAdded).toHaveBeenCalledTimes(1)
    expect(onAdded).toHaveBeenCalledWith(expect.objectContaining({ hardcoverBookId: 10 }))
    expect(load.mock.calls.length).toBeGreaterThanOrEqual(4)
  }, 15000)

  it('shows a waiting import after a reload, and can drop it', async () => {
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValueOnce(queueOf([{ ...base, position: 2 }])).mockResolvedValue(queueOf([]))
    const cancel = vi.spyOn(api, 'cancelImport').mockResolvedValue()
    const user = userEvent.setup()
    renderRow()
    expect(await screen.findByText('Waiting to add · #2 in line')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: "Don't add" }))
    expect(cancel).toHaveBeenCalledWith('B08GB58KD5')
    expect(await screen.findByRole('button', { name: 'Add from Audible' })).toBeInTheDocument()
  })

  it('offers no Don\u2019t add once the import was sent', async () => {
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(
      queueOf([{ ...base, status: 'checking', position: undefined, message: 'Hardcover is still fetching it from Audible' }]),
    )
    renderRow()
    expect(await screen.findByText('Sent to Hardcover')).toBeInTheDocument()
    expect(screen.getByText('Hardcover is still fetching it from Audible.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: "Don't add" })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Add from Audible' })).not.toBeInTheDocument()
  })

  it('says what a running import is doing', async () => {
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(queueOf([{ ...base, status: 'running', position: undefined, message: 'Waiting for the sync to finish' }]))
    renderRow()
    expect(await screen.findByRole('status')).toHaveTextContent('Adding from AudibleWaiting for the sync to finish.')
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
  })

  it('says what a waiting import waits on', async () => {
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(queueOf([{ ...base, position: undefined, message: "Couldn't reach Hardcover; trying again shortly" }]))
    renderRow()
    expect(await screen.findByText("Couldn't reach Hardcover; trying again shortly.")).toBeInTheDocument()
  })

  it('does not report an old finished import as new', async () => {
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(queueOf([{ ...base, status: 'done', linked: true }]))
    const onAdded = renderRow()
    expect(await screen.findByText('Added to Hardcover')).toBeInTheDocument()
    expect(onAdded).not.toHaveBeenCalled()
  })

  it('shows why an import failed and offers to try again', async () => {
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(
      queueOf([{ ...base, status: 'failed', message: "Your Hardcover token can't add books to Hardcover's catalog." }]),
    )
    renderRow()
    expect(await screen.findByRole('alert')).toHaveTextContent("can't add books")
    expect(screen.getByRole('button', { name: 'Try again' })).toBeInTheDocument()
  })

  it('shows a refused request', async () => {
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(queueOf([]))
    vi.spyOn(api, 'importFromAudible').mockRejectedValue(new Error('this book is matched to another Hardcover book now: reload the page'))
    const user = userEvent.setup()
    renderRow()
    await user.click(await screen.findByRole('button', { name: 'Add from Audible' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('matched to another Hardcover book')
    expect(screen.getByRole('button', { name: 'Add from Audible' })).toBeInTheDocument()
  })

  it('says where the import landed and links to it', async () => {
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(
      queueOf([
        {
          ...base,
          status: 'elsewhere',
          message: 'Hardcover put this on another book instead of adding the audiobook, so nothing was matched.',
          hardcoverBookId: 55,
          slug: 'i-am-cowboy',
        },
      ]),
    )
    const onAdded = renderRow()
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
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(queueOf([]))
    const imp = vi.spyOn(api, 'importFromAudible').mockResolvedValue(base)
    const user = userEvent.setup()
    render(
      <WithQueue>
        <ResolvePanel book={book} onConfirm={() => {}} onImported={() => {}} />
      </WithQueue>,
    )
    await user.click(await screen.findByRole('button', { name: 'Add to Hardcover from Audible' }))
    expect(imp).toHaveBeenCalledWith('B08GB58KD5', undefined)
  })
})
