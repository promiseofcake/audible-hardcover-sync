import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import ImportQueuePanel from './ImportQueuePanel'
import * as api from '../api'
import type { ImportQueue } from '../types'

const running: ImportQueue = {
  items: [
    { asin: 'A1', title: 'Dune', author: 'Frank Herbert', status: 'done', linked: true },
    { asin: 'A2', title: 'Hyperion', author: 'Dan Simmons', status: 'running', position: 1, message: 'Waiting for the sync to finish' },
    { asin: 'A3', title: 'Emma', author: 'Jane Austen', status: 'queued', position: 2 },
    { asin: 'A4', title: 'Atlantis', author: 'Ted', status: 'elsewhere', message: 'Hardcover put this on another book.', slug: 'i-am-cowboy' },
  ],
  queued: 1,
  running: 1,
  done: 1,
  elsewhere: 1,
  failed: 0,
}

describe('ImportQueuePanel', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('hides when nothing is queued', async () => {
    const load = vi.spyOn(api, 'fetchImportQueue').mockResolvedValue({ items: [], queued: 0, running: 0, done: 0, elsewhere: 0, failed: 0 })
    const { container } = render(<ImportQueuePanel />)
    await waitFor(() => expect(load).toHaveBeenCalled())
    expect(container).toBeEmptyDOMElement()
  })

  it('shows progress, what is running and what went wrong', async () => {
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(running)
    render(<ImportQueuePanel />)
    expect(await screen.findByRole('heading', { name: 'Adding from Audible: 2 of 4 done' })).toBeInTheDocument()
    expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '2')
    expect(screen.getByRole('status')).toHaveTextContent('Now adding “Hyperion”. Waiting for the sync to finish. 1 more waiting.')
    expect(screen.getByText(/Hardcover put this on another book/)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /Open the book it landed on/ })).toHaveAttribute('href', 'https://hardcover.app/books/i-am-cowboy')
  })

  it('stops the rest and clears finished imports', async () => {
    vi.spyOn(api, 'fetchImportQueue').mockResolvedValue(running)
    const stop = vi.spyOn(api, 'cancelImports').mockResolvedValue()
    const clear = vi.spyOn(api, 'clearImports').mockResolvedValue()
    const user = userEvent.setup()
    render(<ImportQueuePanel />)
    await user.click(await screen.findByRole('button', { name: 'Stop the rest' }))
    expect(stop).toHaveBeenCalledTimes(1)
    await user.click(screen.getByRole('button', { name: 'Clear finished' }))
    expect(clear).toHaveBeenCalledTimes(1)
  })

  it('tells the page when more imports finish', async () => {
    const load = vi
      .spyOn(api, 'fetchImportQueue')
      .mockResolvedValueOnce(running)
      .mockResolvedValue({
        ...running,
        items: running.items.map((it) => (it.asin === 'A2' ? { ...it, status: 'done' as const } : it)),
        running: 0,
        done: 2,
      })
    const onFinished = vi.fn()
    const { rerender } = render(<ImportQueuePanel onFinished={onFinished} refreshKey={0} />)
    await screen.findByRole('heading', { name: /2 of 4/ })
    expect(onFinished).not.toHaveBeenCalled()
    rerender(<ImportQueuePanel onFinished={onFinished} refreshKey={1} />)
    await waitFor(() => expect(onFinished).toHaveBeenCalledTimes(1))
    expect(load).toHaveBeenCalledTimes(2)
  })
})
