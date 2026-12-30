import { render, screen } from '@testing-library/react'
import { describe, it, expect } from 'vitest'
import RemoveDialog from './RemoveDialog'

describe('RemoveDialog', () => {
  it('warns that an entry the sync did not add is the user\u2019s own', () => {
    render(
      <RemoveDialog
        title="Dune"
        preview={{ deletes: ['the book from your Hardcover library'], alsoDeletes: ['your review', 'its 2 reads, with their dates'], unlogged: true }}
        onConfirm={async () => {}}
        onCancel={() => {}}
      />,
    )
    expect(screen.getByText(/deletes your own Hardcover entry/)).toBeInTheDocument()
    expect(screen.getByText('its 2 reads, with their dates')).toBeInTheDocument()
    expect(screen.queryByText(/what the sync added/)).not.toBeInTheDocument()
  })

  it('lists what the sync added for a logged entry', () => {
    render(
      <RemoveDialog
        title="Dune"
        preview={{ deletes: ['the book from your Hardcover library'], alsoDeletes: [] }}
        onConfirm={async () => {}}
        onCancel={() => {}}
      />,
    )
    expect(screen.getByText(/what the sync added/)).toBeInTheDocument()
    expect(screen.queryByText(/your own Hardcover entry/)).not.toBeInTheDocument()
  })
})
