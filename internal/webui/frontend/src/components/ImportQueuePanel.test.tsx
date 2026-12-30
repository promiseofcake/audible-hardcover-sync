import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import ImportQueuePanel from './ImportQueuePanel'
import * as api from '../api'
import type { ImportItem } from '../types'
import { WithQueue } from '../testQueue'
import { queueOf } from '../testQueueData'

const items: ImportItem[] = [
  { asin: 'A1', title: 'Dune', author: 'Frank Herbert', status: 'done', linked: true },
  { asin: 'A2', title: 'Hyperion', author: 'Dan Simmons', status: 'running', message: 'Waiting for the sync to finish' },
  { asin: 'A3', title: 'Emma', author: 'Jane Austen', status: 'queued', position: 1 },
  { asin: 'A4', title: 'Atlantis', author: 'Ted', status: 'elsewhere', message: 'Hardcover put this on another book.', slug: 'i-am-cowboy' },
  { asin: 'A5', title: 'Persuasion', author: 'Jane Austen', status: 'failed', message: "Hardcover couldn't import it." },
]

function renderPanel() {
  render(
    <WithQueue>
      <ImportQueuePanel />
    </WithQueue>,
  )
}

describe('ImportQueuePanel', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('hides when nothing is queued', async () => {
    const load = vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(queueOf([]))
    renderPanel()
    await waitFor(() => expect(load).toHaveBeenCalled())
    expect(screen.queryByRole('region')).not.toBeInTheDocument()
  })

  it('counts added, failed and waiting imports apart', async () => {
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(queueOf(items))
    renderPanel()
    expect(await screen.findByRole('heading', { name: 'Importing audiobooks: 3 of 5 processed' })).toBeInTheDocument()
    expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '3')
    expect(screen.getByText('1 added · 1 need a look · 1 failed · 1 importing · 1 waiting')).toBeInTheDocument()
    expect(screen.getByText(/Now adding “Hyperion”\. Waiting for the sync to finish\./)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /Open the book it landed on/ })).toHaveAttribute('href', 'https://hardcover.app/books/i-am-cowboy')
  })

  it('retries a failed import and removes one from the list', async () => {
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(queueOf(items))
    const retry = vi.spyOn(api, 'importFromAudible').mockResolvedValue({ ...items[4], status: 'queued' })
    const remove = vi.spyOn(api, 'removeImport').mockResolvedValue()
    const user = userEvent.setup()
    renderPanel()
    await user.click(await screen.findByRole('button', { name: 'Try again' }))
    expect(retry).toHaveBeenCalledWith('A5')
    await user.click(screen.getAllByRole('button', { name: 'Remove from list' })[0])
    expect(remove).toHaveBeenCalledWith('A4')
  })

  it('stops only waiting imports and says which carry on', async () => {
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(queueOf(items))
    const stop = vi.spyOn(api, 'cancelImports').mockResolvedValue({ cancelled: 1, carryOn: 2 })
    const clear = vi.spyOn(api, 'clearImports').mockResolvedValue()
    const user = userEvent.setup()
    renderPanel()
    await user.click(await screen.findByRole('button', { name: 'Stop waiting imports' }))
    expect(stop).toHaveBeenCalledTimes(1)
    expect(await screen.findByText('Stopped 1 waiting import. 2 already sent to Hardcover finish on their own.')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Clear added' }))
    expect(clear).toHaveBeenCalledTimes(1)
  })

  it('keeps showing progress when a refresh fails', async () => {
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValueOnce(queueOf(items)).mockRejectedValue(new Error('offline'))
    renderPanel()
    await screen.findByRole('heading', { name: /3 of 5/ })
    expect(await screen.findByText(/Couldn't refresh import progress/, {}, { timeout: 5000 })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: /3 of 5/ })).toBeInTheDocument()
  }, 10000)
})
