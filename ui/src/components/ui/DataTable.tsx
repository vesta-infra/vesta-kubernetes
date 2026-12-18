import type { ReactNode } from 'react'
import { Icon } from './Icon'

export interface Column<T> {
  key: string
  header: ReactNode
  /** Cell renderer. */
  cell: (row: T) => ReactNode
  align?: 'left' | 'right' | 'center'
  /** Present when the column is sortable. */
  sortable?: boolean
  /** Tailwind width / visibility classes applied to both th and td, e.g. "w-32 hidden md:table-cell". */
  className?: string
}

export type SortDir = 'asc' | 'desc'

/**
 * Semantic table. Text left, numbers right (set align="right"), 48px minimum rows that
 * grow with text zoom. Sort state is owned by the caller so it can live in the URL.
 */
export function DataTable<T>({
  columns, rows, rowKey, sort, onSort, onRowClick, caption, empty, dense,
}: {
  columns: Column<T>[]
  rows: T[]
  rowKey: (row: T) => string
  sort?: { key: string; dir: SortDir }
  onSort?: (key: string) => void
  onRowClick?: (row: T) => void
  caption?: string
  empty?: ReactNode
  dense?: boolean
}) {
  return (
    <div className="overflow-x-auto">
      <table className="data-table data-table-hover">
        {caption && <caption className="sr-only">{caption}</caption>}
        <thead>
          <tr>
            {columns.map((c) => {
              const active = sort?.key === c.key
              const ariaSort = active ? (sort!.dir === 'asc' ? 'ascending' : 'descending') : c.sortable ? 'none' : undefined
              const alignCls = c.align === 'right' ? 'text-right' : c.align === 'center' ? 'text-center' : 'text-left'
              return (
                <th key={c.key} scope="col" aria-sort={ariaSort} className={`${alignCls} ${c.className ?? ''}`}>
                  {c.sortable && onSort ? (
                    <button
                      type="button"
                      onClick={() => onSort(c.key)}
                      className={`inline-flex items-center gap-1 align-middle leading-[18px] -mx-1 px-1 rounded hover:text-text-primary transition-colors ${active ? 'text-text-primary' : ''} ${c.align === 'right' ? 'flex-row-reverse' : ''}`}
                    >
                      {c.header}
                      <Icon
                        name={active ? (sort!.dir === 'asc' ? 'arrowUp' : 'arrowDown') : 'chevronUpDown'}
                        size={12}
                        className={active ? 'text-accent' : 'text-text-quaternary'}
                      />
                    </button>
                  ) : c.header}
                </th>
              )
            })}
          </tr>
        </thead>
        <tbody>
          {rows.length === 0 && empty ? (
            <tr><td colSpan={columns.length} className="!h-auto !p-0">{empty}</td></tr>
          ) : rows.map((row) => (
            <tr
              key={rowKey(row)}
              onClick={onRowClick ? (e) => {
                // Let real links/buttons inside the row handle their own clicks.
                if ((e.target as HTMLElement).closest('a,button,input,select,label')) return
                onRowClick(row)
              } : undefined}
              className={onRowClick ? 'cursor-pointer' : ''}
            >
              {columns.map((c) => (
                <td
                  key={c.key}
                  className={`${c.align === 'right' ? 'text-right tabular-nums' : c.align === 'center' ? 'text-center' : ''} ${dense ? '!h-11' : ''} ${c.className ?? ''}`}
                >
                  {c.cell(row)}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

/** Page controls for client- or server-paginated lists. `page` is 1-based. */
export function Pagination({ page, pageSize, total, onPage, onPageSize, sizes = [25, 50, 100], noun = 'items' }: {
  page: number
  pageSize: number
  total: number
  onPage: (p: number) => void
  onPageSize?: (s: number) => void
  sizes?: number[]
  noun?: string
}) {
  const pages = Math.max(1, Math.ceil(total / pageSize))
  const from = total === 0 ? 0 : (page - 1) * pageSize + 1
  const to = Math.min(total, page * pageSize)
  return (
    <div className="flex flex-wrap items-center justify-between gap-3 px-4 py-3 border-t border-border text-meta text-text-secondary">
      <span className="tabular-nums">{from}–{to} of {total} {noun}</span>
      <div className="flex items-center gap-3">
        {onPageSize && (
          <label className="flex items-center gap-2">
            <span className="hidden sm:inline">Rows</span>
            <select value={pageSize} onChange={(e) => onPageSize(Number(e.target.value))} className="input-field h-8 w-[76px] text-meta" aria-label="Rows per page">
              {sizes.map((s) => <option key={s} value={s}>{s}</option>)}
            </select>
          </label>
        )}
        <span className="tabular-nums" aria-live="polite">Page {page} of {pages}</span>
        <div className="flex items-center gap-1">
          <button type="button" className="btn-icon w-8 h-8" onClick={() => onPage(page - 1)} disabled={page <= 1} aria-label="Previous page">
            <Icon name="chevronLeft" />
          </button>
          <button type="button" className="btn-icon w-8 h-8" onClick={() => onPage(page + 1)} disabled={page >= pages} aria-label="Next page">
            <Icon name="chevronRight" />
          </button>
        </div>
      </div>
    </div>
  )
}
