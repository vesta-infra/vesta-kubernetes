import { useEffect, useMemo, useRef, useState, type KeyboardEvent } from 'react'
import { createPortal } from 'react-dom'
import { useQuery } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { api } from '../lib/api'
import { Icon, Kbd, StatusBadge } from './ui'

const isMac = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform)
export const SEARCH_SHORTCUT = isMac ? '⌘K' : 'Ctrl K'

/**
 * App search (⌘K / Ctrl+K). Searches the apps the user can already list, by name or
 * project, case-insensitively. Duplicate names are told apart by project and
 * environment. Escape closes and focus returns to whatever opened it.
 */
export function CommandSearch({ open, onClose }: { open: boolean; onClose: () => void }) {
  const navigate = useNavigate()
  const [q, setQ] = useState('')
  const [active, setActive] = useState(0)
  const inputRef = useRef<HTMLInputElement>(null)
  const listRef = useRef<HTMLUListElement>(null)
  const restoreRef = useRef<HTMLElement | null>(null)

  const { data, isLoading, isError } = useQuery({
    queryKey: ['apps'],
    queryFn: () => api.listApps(),
    enabled: open,
    staleTime: 30_000,
  })

  useEffect(() => {
    if (open) {
      restoreRef.current = document.activeElement as HTMLElement
      setQ('')
      setActive(0)
      requestAnimationFrame(() => inputRef.current?.focus())
    } else {
      restoreRef.current?.focus?.()
    }
  }, [open])

  const results = useMemo(() => {
    const items: any[] = data?.items ?? []
    const needle = q.trim().toLowerCase()
    const matched = needle
      ? items.filter((a) =>
          a.name?.toLowerCase().includes(needle) ||
          (a.projectName || a.project || '').toLowerCase().includes(needle))
      : items
    // Prefix matches first, then alphabetical; stable on id.
    return [...matched]
      .sort((a, b) => {
        const ap = needle && a.name?.toLowerCase().startsWith(needle) ? 0 : 1
        const bp = needle && b.name?.toLowerCase().startsWith(needle) ? 0 : 1
        return ap - bp || (a.name || '').localeCompare(b.name || '') || String(a.id).localeCompare(String(b.id))
      })
      .slice(0, 50)
  }, [data?.items, q])

  useEffect(() => { setActive(0) }, [q])
  useEffect(() => {
    listRef.current?.querySelector(`[data-idx="${active}"]`)?.scrollIntoView({ block: 'nearest' })
  }, [active])

  if (!open) return null

  const go = (app: any) => {
    onClose()
    navigate(`/apps/${app.id}`)
  }

  const onKey = (e: KeyboardEvent) => {
    if (e.key === 'Escape') { e.preventDefault(); onClose() }
    else if (e.key === 'ArrowDown') { e.preventDefault(); setActive((i) => Math.min(i + 1, results.length - 1)) }
    else if (e.key === 'ArrowUp') { e.preventDefault(); setActive((i) => Math.max(i - 1, 0)) }
    else if (e.key === 'Enter' && results[active]) { e.preventDefault(); go(results[active]) }
  }

  return createPortal(
    <div className="fixed inset-0 z-50 flex items-start justify-center p-4 pt-[12vh]" onKeyDown={onKey}>
      <div className="absolute inset-0 bg-black/60 animate-fade-in" onClick={onClose} aria-hidden="true" />
      <div
        role="dialog"
        aria-modal="true"
        aria-label="Search apps"
        className="relative w-full max-w-[600px] bg-surface-2 border border-border rounded-panel shadow-overlay overflow-hidden animate-fade-in"
      >
        <div className="flex items-center gap-3 px-4 h-14 border-b border-border">
          <Icon name="search" className="text-text-tertiary" />
          <input
            ref={inputRef}
            value={q}
            onChange={(e) => setQ(e.target.value)}
            placeholder="Search apps by name or project"
            className="flex-1 h-full bg-transparent border-0 text-body text-text-primary placeholder:text-text-tertiary outline-none focus:shadow-none"
            role="combobox"
            aria-expanded="true"
            aria-controls="cmd-results"
            aria-activedescendant={results[active] ? `cmd-${results[active].id}` : undefined}
            autoComplete="off"
            spellCheck={false}
          />
          <Kbd>Esc</Kbd>
        </div>
        <ul id="cmd-results" ref={listRef} role="listbox" className="max-h-[50vh] overflow-y-auto py-1">
          {isLoading && <li className="px-4 py-6 text-meta text-text-tertiary text-center">Loading apps…</li>}
          {isError && <li className="px-4 py-6 text-meta text-status-failed text-center">Couldn’t load apps.</li>}
          {!isLoading && !isError && results.length === 0 && (
            <li className="px-4 py-6 text-meta text-text-tertiary text-center">{q ? `No apps match “${q}”` : 'No apps yet'}</li>
          )}
          {results.map((app, i) => {
            const envs: string[] = (app.environments || []).map((e: any) => (typeof e === 'string' ? e : e.name))
            return (
              <li
                key={app.id}
                id={`cmd-${app.id}`}
                data-idx={i}
                role="option"
                aria-selected={i === active}
                onMouseMove={() => setActive(i)}
                onClick={() => go(app)}
                className={`flex items-center gap-3 mx-1 px-3 h-12 rounded-control cursor-pointer ${i === active ? 'bg-surface-4' : ''}`}
              >
                <Icon name="apps" className="text-text-tertiary" />
                <div className="min-w-0 flex-1">
                  <p className="text-body text-text-primary truncate">{app.name}</p>
                  <p className="text-[12px] font-mono text-text-tertiary truncate">
                    {app.projectName || app.project || '—'}
                    {envs.length > 0 && <> · {envs.join(', ')}</>}
                  </p>
                </div>
                <StatusBadge phase={app.status?.phase} />
              </li>
            )
          })}
        </ul>
        <div className="flex items-center gap-4 px-4 h-10 border-t border-border bg-surface-1 text-[12px] text-text-tertiary">
          <span className="inline-flex items-center gap-1.5"><Kbd>↑</Kbd><Kbd>↓</Kbd> to move</span>
          <span className="inline-flex items-center gap-1.5"><Kbd>↵</Kbd> to open</span>
        </div>
      </div>
    </div>,
    document.body,
  )
}
