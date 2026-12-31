import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import FixReadDatesPage from './FixReadDatesPage'
import * as api from '../api'
import type { ReadDateFix, ReadDateFixes, ReadDateReview } from '../types'

const frozen: ReadDateFix = {
  readId: 901, asin: 'B07FROZEN2', title: 'Frozen 2', author: 'Kamilla Benko', userBookId: 101, slug: 'frozen-2',
  started: '2026-12-30', finished: '2026-12-30', newStarted: '', newFinished: '2025-03-09',
  changes: ['correct_finish', 'remove_start'],
}
const second: ReadDateFix = {
  ...frozen, readId: 902, asin: 'B2', title: 'Second', newFinished: '', changes: ['remove_finish', 'remove_start'],
}
const unsure: ReadDateReview = {
  readId: 903, asin: 'B3', title: 'Third', author: 'A', started: '', finished: '2026-12-30',
  audibleFinished: '2026-12-31', reason: "Audible's finish date is after the day it was added, so it may be from a later listen.",
}

function fixesOf(items: ReadDateFix[], pendingSync = 0): ReadDateFixes {
  const count = (s: ReadDateFix['status']) => items.filter((i) => i.status === s).length
  return {
    items, queued: count('queued'), running: count('running'), done: count('done'), unverified: count('unverified'),
    skipped: count('skipped'), failed: count('failed'), restored: count('restored'), pendingSync,
  }
}

describe('FixReadDatesPage', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('shows a breakdown, the dates side by side, and updates only the selected reads', async () => {
    vi.spyOn(api, 'fetchReadDateFixes')
      .mockResolvedValueOnce(fixesOf([]))
      .mockResolvedValue(fixesOf([{ ...frozen, status: 'queued' }]))
    vi.spyOn(api, 'previewReadDateFixes').mockResolvedValue({ reads: [frozen, second], review: [unsure], batchLimit: 1000 })
    const queue = vi.spyOn(api, 'queueReadDateFixes').mockResolvedValue({ added: 1, skipped: 0 })
    const user = userEvent.setup()
    render(<FixReadDatesPage />)

    await user.click(await screen.findByRole('button', { name: 'Find dates to fix' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('2 reads can be fixed:')).toBeInTheDocument()
    expect(within(dialog).getByText('Correct finish date: 1')).toBeInTheDocument()
    expect(within(dialog).getByText('Remove an incorrect start date: 2')).toBeInTheDocument()
    expect(within(dialog).getByText("Remove dates Audible can't confirm: 1")).toBeInTheDocument()
    expect(within(dialog).getByText('Needs manual review: 1')).toBeInTheDocument()
    expect(within(dialog).getByText(unsure.reason)).toBeInTheDocument()
    expect(within(dialog).getAllByText('Remove date')).toHaveLength(3)
    expect(within(dialog).getByText('2025-03-09')).toBeInTheDocument()

    // Nothing is selected until the user chooses.
    expect(screen.getByText('0 of 2 selected')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Update 0 reads on Hardcover' })).toBeDisabled()
    await user.click(screen.getByRole('button', { name: 'Select all' }))
    expect(screen.getByText('2 of 2 selected')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Clear selection' }))
    await user.click(screen.getByRole('checkbox', { name: 'Select Frozen 2' }))
    await user.click(screen.getByRole('button', { name: 'Update 1 read on Hardcover' }))
    expect(queue).toHaveBeenCalledWith([frozen])
    expect(await screen.findByText(/Updating Hardcover · 0 of 1/)).toBeInTheDocument()
    expect(await screen.findByRole('button', { name: 'Stop remaining changes' })).toBeInTheDocument()
  })

  it('offers the first batch when there are more', async () => {
    vi.spyOn(api, 'fetchReadDateFixes').mockResolvedValue(fixesOf([]))
    vi.spyOn(api, 'previewReadDateFixes').mockResolvedValue({ reads: [frozen, second], review: [], batchLimit: 1 })
    const user = userEvent.setup()
    render(<FixReadDatesPage />)
    await user.click(await screen.findByRole('button', { name: 'Find dates to fix' }))
    await user.click(await screen.findByRole('button', { name: 'Select first 1' }))
    expect(screen.getByText('1 of 2 selected')).toBeInTheDocument()
    await user.click(screen.getByRole('checkbox', { name: 'Select Second' }))
    expect(screen.getByText('Select at most 1 reads at a time.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Update 2 reads on Hardcover' })).toBeDisabled()
  })

  it('keeps Cancel and the selection locked while sending', async () => {
    vi.spyOn(api, 'fetchReadDateFixes').mockResolvedValue(fixesOf([]))
    vi.spyOn(api, 'previewReadDateFixes').mockResolvedValue({ reads: [frozen], review: [], batchLimit: 1000 })
    let release: (v: { added: number; skipped: number }) => void = () => {}
    vi.spyOn(api, 'queueReadDateFixes').mockReturnValue(
      new Promise((r) => {
        release = r
      }),
    )
    const user = userEvent.setup()
    render(<FixReadDatesPage />)
    await user.click(await screen.findByRole('button', { name: 'Find dates to fix' }))
    await user.click(await screen.findByRole('button', { name: 'Select all' }))
    await user.click(screen.getByRole('button', { name: 'Update 1 read on Hardcover' }))
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeDisabled()
    expect(screen.getByRole('checkbox', { name: 'Select Frozen 2' })).toBeDisabled()
    release({ added: 1, skipped: 0 })
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('says what stopping did', async () => {
    vi.spyOn(api, 'fetchReadDateFixes')
      .mockResolvedValueOnce(fixesOf([{ ...frozen, status: 'done' }, { ...second, status: 'queued' }]))
      .mockResolvedValue(fixesOf([{ ...frozen, status: 'done' }]))
    vi.spyOn(api, 'cancelReadDateFixes').mockResolvedValue({ cancelled: 1 })
    const user = userEvent.setup()
    render(<FixReadDatesPage />)
    await user.click(await screen.findByRole('button', { name: 'Stop remaining changes' }))
    expect(
      await screen.findByText(
        "Stopped. 1 change that hadn't started was cancelled. Changes already made stay, and Put back undoes them.",
      ),
    ).toBeInTheDocument()
  })

  it('puts a read back, including one still being checked', async () => {
    vi.spyOn(api, 'fetchReadDateFixes')
      .mockResolvedValueOnce(fixesOf([{ ...frozen, status: 'unverified' }]))
      .mockResolvedValue(fixesOf([{ ...frozen, status: 'restored' }]))
    const putBack = vi.spyOn(api, 'putBackReadDates').mockResolvedValue()
    const user = userEvent.setup()
    render(<FixReadDatesPage />)

    expect(await screen.findByText('Checking')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Put back' }))
    expect(putBack).toHaveBeenCalledWith(901)
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Put back' })).not.toBeInTheDocument())
  })

  it('shows why a read was skipped, and dates a sync will retry', async () => {
    vi.spyOn(api, 'fetchReadDateFixes').mockResolvedValue(
      fixesOf([{ ...frozen, status: 'skipped', message: 'Skipped: its dates changed on Hardcover' }], 2),
    )
    render(<FixReadDatesPage />)
    expect(await screen.findByText('Skipped: its dates changed on Hardcover')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Clear finished' })).toBeInTheDocument()
    expect(
      screen.getByText("2 date changes from a sync didn't reach Hardcover. The next sync tries again."),
    ).toBeInTheDocument()
  })
})
