/**
 * Common component types
 */

export interface Column {
  key: string
  label: string
  sortable?: boolean
  sortOptions?: { key: string; label: string }[]
  class?: string
  formatter?: (value: any, row: any) => string
}
