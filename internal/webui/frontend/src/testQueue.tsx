import type { ReactNode } from 'react'
import { ImportQueueContext, useImportQueue } from './hooks/useImportQueue'

// WithQueue gives its children the page's shared queue read, as the Needs
// you page does.
export function WithQueue({ children }: { children: ReactNode }) {
  const state = useImportQueue()
  return <ImportQueueContext.Provider value={state}>{children}</ImportQueueContext.Provider>
}
