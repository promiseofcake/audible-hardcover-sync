import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, it, expect, vi } from 'vitest'
import RemoveDialog from './RemoveDialog'

describe('RemoveDialog', () => {
  it('lists what the sync added and what else goes with it', () => {
    render(
      <RemoveDialog
        title="Dune"
        preview={{ deletes: ['the book from your Hardcover library'], alsoDeletes: ['your review'], token: 't1' }}
        onConfirm={async () => {}}
        onCancel={() => {}}
      />,
    )
    expect(screen.getByText(/what the sync added/)).toBeInTheDocument()
    expect(screen.getByText('your review')).toBeInTheDocument()
  })

  it('shows a refused confirm, such as a changed plan, and keeps the dialog open', async () => {
    const onConfirm = vi.fn().mockRejectedValue(new Error('what Remove would delete has changed since you looked: open Remove again'))
    const user = userEvent.setup()
    render(<RemoveDialog title="Dune" preview={{ deletes: ['x'], alsoDeletes: [], token: 't1' }} onConfirm={onConfirm} onCancel={() => {}} />)
    await user.click(screen.getByRole('button', { name: 'Remove from Hardcover' }))
    expect(await screen.findByText(/has changed since you looked/)).toBeInTheDocument()
    expect(screen.getByRole('dialog')).toBeInTheDocument()
  })
})
