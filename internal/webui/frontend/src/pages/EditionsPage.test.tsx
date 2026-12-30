import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import EditionsPage from './EditionsPage'
import * as api from '../api'
import type { AddMissingPreview, ImportItem, MissingEdition } from '../types'
import { WithQueue } from '../testQueue'
import { queueOf } from '../testQueueData'

const dune: MissingEdition = {
  asin: 'B08GB58KD5', title: 'Dune', author: 'Frank Herbert', hardcoverBookId: 10, slug: 'dune', hasAudiobook: false,
}
const messiah: MissingEdition = { ...dune, asin: 'B000000002', title: 'Dune Messiah', hardcoverBookId: 11, hasAudiobook: true }

const item: ImportItem = { asin: 'B08GB58KD5', title: 'Dune', author: 'Frank Herbert', status: 'queued', position: 1 }

const preview: AddMissingPreview = {
  books: [
    { asin: dune.asin, title: 'Dune', author: 'Frank Herbert', hardcoverBookId: 10, hasAudiobook: false },
    { asin: messiah.asin, title: 'Dune Messiah', author: 'Frank Herbert', hardcoverBookId: 11, hasAudiobook: true },
  ],
  alreadyQueued: 1,
  pending: 0,
  elsewhere: 0,
  notWanted: 2,
}

function renderPage(onLoaded?: (n: number) => void) {
  render(
    <WithQueue>
      <EditionsPage onLoaded={onLoaded} />
    </WithQueue>,
  )
}

describe('EditionsPage', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('queues the audiobook edition for the matched book and reloads once added', async () => {
    const list = vi.spyOn(api, 'fetchMissingEditions').mockResolvedValueOnce([dune]).mockResolvedValue([])
    vi.spyOn(api, 'fetchImportQueue')
      .mockResolvedValueOnce(queueOf([]))
      .mockResolvedValueOnce(queueOf([item]))
      .mockResolvedValue(queueOf([{ ...item, status: 'done', hardcoverBookId: 10, editionId: 55, linked: true }]))
    const imp = vi.spyOn(api, 'importFromAudible').mockResolvedValue(item)
    const user = userEvent.setup()
    renderPage()

    expect(await screen.findByText('Hardcover has no audiobook edition of this book.')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'View on Hardcover' })).toHaveAttribute('href', 'https://hardcover.app/books/dune')
    await user.click(screen.getByRole('button', { name: 'Add from Audible' }))
    expect(imp).toHaveBeenCalledWith('B08GB58KD5', 10)
    expect(await screen.findByText('Added the audiobook of “Dune” to Hardcover.', {}, { timeout: 5000 })).toBeInTheDocument()
    await waitFor(() => expect(list).toHaveBeenCalledTimes(2))
  }, 10000)

  it('adds exactly the books the server previewed, after asking', async () => {
    vi.spyOn(api, 'fetchMissingEditions').mockResolvedValue([dune, messiah])
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(queueOf([]))
    const look = vi.spyOn(api, 'previewAddMissing').mockResolvedValue(preview)
    const all = vi.spyOn(api, 'addAllMissing').mockResolvedValue({ added: 1, skipped: 1 })
    const user = userEvent.setup()
    renderPage()

    await user.click(await screen.findByRole('button', { name: 'Add all missing' }))
    expect(look).toHaveBeenCalledTimes(1)
    expect(all).not.toHaveBeenCalled()
    const dialog = screen.getByRole('dialog')
    expect(dialog).toHaveTextContent("Add 2 audiobooks from Audible? This changes Hardcover's shared catalog")
    expect(dialog).toHaveTextContent('1 book has no audiobook edition.')
    expect(dialog).toHaveTextContent("1 book has an audiobook that isn't linked to your Audible copy.")
    expect(dialog).toHaveTextContent('Left out: 1 already waiting or being added, 2 marked Not wanted.')
    await user.click(screen.getByRole('button', { name: 'Add 2 audiobooks' }))
    expect(all).toHaveBeenCalledWith(preview.books)
    expect(
      await screen.findByText('Queued 1 audiobook to add from Audible, one at a time. 1 book was left out because it changed since you looked.'),
    ).toBeInTheDocument()
  })

  it('cancels Add all missing without queuing', async () => {
    vi.spyOn(api, 'fetchMissingEditions').mockResolvedValue([dune, messiah])
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(queueOf([]))
    vi.spyOn(api, 'previewAddMissing').mockResolvedValue(preview)
    const all = vi.spyOn(api, 'addAllMissing')
    const user = userEvent.setup()
    renderPage()
    await user.click(await screen.findByRole('button', { name: 'Add all missing' }))
    await user.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(all).not.toHaveBeenCalled()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('dismisses a book and says the list is empty', async () => {
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(queueOf([]))
    vi.spyOn(api, 'fetchMissingEditions').mockResolvedValueOnce([dune]).mockResolvedValue([])
    const dismiss = vi.spyOn(api, 'dismissMissingEdition').mockResolvedValue()
    const onLoaded = vi.fn()
    const user = userEvent.setup()
    renderPage(onLoaded)

    await user.click(await screen.findByRole('button', { name: 'Dismiss' }))
    expect(dismiss).toHaveBeenCalledWith('B08GB58KD5')
    expect(await screen.findByText(/No missing audiobook editions found so far/)).toBeInTheDocument()
    expect(onLoaded).toHaveBeenLastCalledWith(0)
  })
})

describe('EditionsPage while importing', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('offers no Dismiss while the book is being added', async () => {
    vi.spyOn(api, 'fetchMissingEditions').mockResolvedValue([dune])
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(queueOf([{ ...item, status: 'running', message: 'Sending it to Hardcover' }]))
    renderPage()
    expect(await screen.findByText('Adding from Audible')).toBeInTheDocument()
    expect(screen.getByText('Sending it to Hardcover.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Dismiss' })).not.toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'View on Hardcover' })).toBeInTheDocument()
  })
})
