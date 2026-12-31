import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import FixReadDatesPage from './FixReadDatesPage'
import * as api from '../api'
import type { ReadDateFix, ReadDateFixes } from '../types'

const frozen: ReadDateFix = {
  readId: 901, asin: 'B07FROZEN2', title: 'Frozen 2', author: 'Kamilla Benko', userBookId: 101, slug: 'frozen-2',
  started: '2026-12-30', finished: '2026-12-30', newStarted: '', newFinished: '2025-03-09',
}
const second: ReadDateFix = { ...frozen, readId: 902, asin: 'B2', title: 'Second', newFinished: '' }

function fixesOf(items: ReadDateFix[]): ReadDateFixes {
  const count = (s: ReadDateFix['status']) => items.filter((i) => i.status === s).length
  return {
    items, queued: count('queued'), running: count('running'), done: count('done'),
    skipped: count('skipped'), failed: count('failed'), restored: count('restored'),
  }
}

describe('FixReadDatesPage', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('previews the new dates and fixes only the ticked reads', async () => {
    vi.spyOn(api, 'fetchReadDateFixes').mockResolvedValueOnce(fixesOf([])).mockResolvedValue(fixesOf([{ ...frozen, status: 'queued' }]))
    vi.spyOn(api, 'previewReadDateFixes').mockResolvedValue({ reads: [frozen, second], batchLimit: 1000 })
    const queue = vi.spyOn(api, 'queueReadDateFixes').mockResolvedValue({ added: 1, skipped: 0 })
    const user = userEvent.setup()
    render(<FixReadDatesPage />)

    await user.click(await screen.findByRole('button', { name: 'Find reads to fix' }))
    expect(await screen.findByText('2 reads have the sync day as a date.')).toBeInTheDocument()
    expect(screen.getByText('2026-12-30 to 2026-12-30 → – to 2025-03-09')).toBeInTheDocument()
    expect(screen.getByText('2026-12-30 to 2026-12-30 → No dates')).toBeInTheDocument()
    expect(queue).not.toHaveBeenCalled()

    await user.click(screen.getByRole('button', { name: 'Untick all' }))
    expect(screen.getByRole('button', { name: 'Fix 0 reads' })).toBeDisabled()
    await user.click(screen.getByRole('checkbox', { name: 'Fix Frozen 2' }))
    await user.click(screen.getByRole('button', { name: 'Fix 1 read' }))
    expect(queue).toHaveBeenCalledWith([frozen])
    expect(await screen.findByText('Fixing 1 read.')).toBeInTheDocument()
    expect(await screen.findByRole('button', { name: 'Stop' })).toBeInTheDocument()
  })

  it('puts a read back', async () => {
    vi.spyOn(api, 'fetchReadDateFixes')
      .mockResolvedValueOnce(fixesOf([{ ...frozen, status: 'done' }]))
      .mockResolvedValue(fixesOf([{ ...frozen, status: 'restored' }]))
    const putBack = vi.spyOn(api, 'putBackReadDates').mockResolvedValue()
    const user = userEvent.setup()
    render(<FixReadDatesPage />)

    expect(await screen.findByText('Changed')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Put back' }))
    expect(putBack).toHaveBeenCalledWith(901)
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Put back' })).not.toBeInTheDocument())
    expect(screen.getByText('Put back')).toBeInTheDocument()
  })

  it('shows why a read was skipped', async () => {
    vi.spyOn(api, 'fetchReadDateFixes').mockResolvedValue(
      fixesOf([{ ...frozen, status: 'skipped', message: 'Skipped: its dates changed on Hardcover' }]),
    )
    render(<FixReadDatesPage />)
    expect(await screen.findByText('Skipped: its dates changed on Hardcover')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Clear finished' })).toBeInTheDocument()
  })
})
