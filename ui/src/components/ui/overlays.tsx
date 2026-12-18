import {
  useCallback, useEffect, useId, useLayoutEffect, useRef, useState,
  type ReactNode, type RefObject, type KeyboardEvent as ReactKeyboardEvent, type CSSProperties,
} from 'react'
import { createPortal } from 'react-dom'
import { Link } from 'react-router-dom'
import { Icon, type IconName } from './Icon'

const FOCUSABLE = 'a[href],button:not([disabled]),input:not([disabled]),select:not([disabled]),textarea:not([disabled]),[tabindex]:not([tabindex="-1"])'

/** Keeps Tab inside `ref` while active, closes on Escape, restores focus on unmount. */
function useFocusTrap(ref: RefObject<HTMLElement>, active: boolean, onEscape?: () => void) {
  useEffect(() => {
    if (!active) return
    const previous = document.activeElement as HTMLElement | null
    const node = ref.current
    const first = node?.querySelector<HTMLElement>('[data-autofocus]') ?? node?.querySelector<HTMLElement>(FOCUSABLE)
    ;(first ?? node)?.focus()

    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && onEscape) {
        e.stopPropagation()
        onEscape()
        return
      }
      if (e.key !== 'Tab' || !node) return
      const items = Array.from(node.querySelectorAll<HTMLElement>(FOCUSABLE)).filter((el) => el.offsetParent !== null)
      if (items.length === 0) { e.preventDefault(); return }
      const firstEl = items[0]
      const lastEl = items[items.length - 1]
      if (e.shiftKey && document.activeElement === firstEl) { e.preventDefault(); lastEl.focus() }
      else if (!e.shiftKey && document.activeElement === lastEl) { e.preventDefault(); firstEl.focus() }
    }
    document.addEventListener('keydown', onKey, true)
    return () => {
      document.removeEventListener('keydown', onKey, true)
      previous?.focus?.()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active])
}

/* ================================================================ Drawer */

/**
 * Right-hand drawer, 480px on desktop, full screen below 768px. Underlying context
 * stays visible on desktop. Focus is contained and returned to the opener on close.
 */
export function Drawer({ open, onClose, title, description, children, footer, width = 480 }: {
  open: boolean
  onClose: () => void
  title: ReactNode
  description?: ReactNode
  children: ReactNode
  footer?: ReactNode
  width?: number
}) {
  const ref = useRef<HTMLDivElement>(null)
  const titleId = useId()
  useFocusTrap(ref, open, onClose)
  if (!open) return null
  return createPortal(
    <div className="fixed inset-0 z-50">
      <div className="absolute inset-0 bg-black/50 animate-fade-in" onClick={onClose} aria-hidden="true" />
      <div
        ref={ref}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        style={{ ['--drawer-w' as string]: `${width}px` }}
        className="absolute inset-y-0 right-0 w-full md:w-[var(--drawer-w)] bg-surface-2 border-l border-border flex flex-col animate-drawer-in outline-none"
      >
        <header className="flex items-start justify-between gap-4 px-5 py-3 min-h-[56px] shrink-0 border-b border-border">
          <div className="min-w-0 self-center">
            <h2 id={titleId} className="section-title truncate">{title}</h2>
            {description && <p className="text-meta text-text-tertiary truncate">{description}</p>}
          </div>
          <button type="button" onClick={onClose} aria-label="Close" className="btn-ghost w-9 px-0 self-center">
            <Icon name="close" />
          </button>
        </header>
        <div className="flex-1 overflow-y-auto px-5 py-5">{children}</div>
        {footer && <footer className="shrink-0 px-5 py-4 border-t border-border bg-surface-1 flex items-center justify-end gap-2">{footer}</footer>}
      </div>
    </div>,
    document.body,
  )
}

/* ================================================================ Dialog */

export function Dialog({ open, onClose, title, children, footer, size = 'md' }: {
  open: boolean
  onClose: () => void
  title: ReactNode
  children: ReactNode
  footer?: ReactNode
  size?: 'sm' | 'md' | 'lg'
}) {
  const ref = useRef<HTMLDivElement>(null)
  const titleId = useId()
  useFocusTrap(ref, open, onClose)
  if (!open) return null
  const w = size === 'sm' ? 'max-w-[400px]' : size === 'lg' ? 'max-w-[720px]' : 'max-w-[520px]'
  return createPortal(
    <div className="fixed inset-0 z-50 flex items-end sm:items-center justify-center p-0 sm:p-6">
      <div className="absolute inset-0 bg-black/60 animate-fade-in" onClick={onClose} aria-hidden="true" />
      <div
        ref={ref}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        className={`relative w-full ${w} max-h-[90dvh] flex flex-col bg-surface-2 border border-border rounded-t-panel sm:rounded-panel shadow-overlay animate-fade-in outline-none`}
      >
        <header className="flex items-center justify-between gap-4 px-5 h-14 shrink-0 border-b border-border">
          <h2 id={titleId} className="section-title truncate">{title}</h2>
          <button type="button" onClick={onClose} aria-label="Close" className="btn-ghost w-9 px-0">
            <Icon name="close" />
          </button>
        </header>
        <div className="overflow-y-auto px-5 py-5">{children}</div>
        {footer && <footer className="shrink-0 px-5 py-4 border-t border-border flex items-center justify-end gap-2">{footer}</footer>}
      </div>
    </div>,
    document.body,
  )
}

/* ================================================================ Menu */

export type MenuItem =
  | { type?: 'item'; label: string; icon?: IconName; onSelect?: () => void; to?: string; danger?: boolean; disabled?: boolean; hint?: string }
  | { type: 'divider' }
  | { type: 'label'; label: string }

/**
 * Overflow menu. Keyboard: Enter/Space/ArrowDown open, arrows move, Escape closes and
 * returns focus to the trigger. Positioned in a portal so panels can't clip it.
 */
export function Menu({ items, label, trigger, align = 'end', triggerClassName }: {
  items: MenuItem[]
  /** Accessible name of the trigger. */
  label: string
  /** Custom trigger content; defaults to a vertical "more" icon. */
  trigger?: ReactNode
  align?: 'start' | 'end'
  triggerClassName?: string
}) {
  const [open, setOpen] = useState(false)
  const [pos, setPos] = useState<{ top: number; left: number; minWidth: number } | null>(null)
  const btnRef = useRef<HTMLButtonElement>(null)
  const listRef = useRef<HTMLDivElement>(null)
  const menuId = useId()

  const close = useCallback((restore = true) => {
    setOpen(false)
    if (restore) btnRef.current?.focus()
  }, [])

  useLayoutEffect(() => {
    if (!open || !btnRef.current) return
    const place = () => {
      const r = btnRef.current!.getBoundingClientRect()
      const menuW = listRef.current?.offsetWidth ?? 200
      const menuH = listRef.current?.offsetHeight ?? 0
      let left = align === 'end' ? r.right - menuW : r.left
      left = Math.max(8, Math.min(left, window.innerWidth - menuW - 8))
      let top = r.bottom + 4
      if (menuH && top + menuH > window.innerHeight - 8) top = Math.max(8, r.top - menuH - 4)
      setPos({ top, left, minWidth: Math.max(180, r.width) })
    }
    place()
    window.addEventListener('resize', place)
    window.addEventListener('scroll', place, true)
    return () => {
      window.removeEventListener('resize', place)
      window.removeEventListener('scroll', place, true)
    }
  }, [open, align])

  useEffect(() => {
    if (!open) return
    const first = listRef.current?.querySelector<HTMLElement>('[role="menuitem"]:not([aria-disabled="true"])')
    first?.focus()
    const onDown = (e: MouseEvent) => {
      if (listRef.current?.contains(e.target as Node) || btnRef.current?.contains(e.target as Node)) return
      close(false)
    }
    document.addEventListener('mousedown', onDown)
    return () => document.removeEventListener('mousedown', onDown)
  }, [open, close])

  const onListKey = (e: ReactKeyboardEvent) => {
    const els = Array.from(listRef.current?.querySelectorAll<HTMLElement>('[role="menuitem"]:not([aria-disabled="true"])') ?? [])
    const i = els.indexOf(document.activeElement as HTMLElement)
    if (e.key === 'ArrowDown') { e.preventDefault(); els[(i + 1) % els.length]?.focus() }
    else if (e.key === 'ArrowUp') { e.preventDefault(); els[(i - 1 + els.length) % els.length]?.focus() }
    else if (e.key === 'Home') { e.preventDefault(); els[0]?.focus() }
    else if (e.key === 'End') { e.preventDefault(); els[els.length - 1]?.focus() }
    else if (e.key === 'Escape') { e.preventDefault(); close() }
    else if (e.key === 'Tab') { close(false) }
  }

  return (
    <>
      <button
        ref={btnRef}
        type="button"
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        aria-label={trigger ? undefined : label}
        title={trigger ? undefined : label}
        onClick={(e) => { e.preventDefault(); e.stopPropagation(); setOpen((o) => !o) }}
        onKeyDown={(e) => { if (e.key === 'ArrowDown') { e.preventDefault(); setOpen(true) } }}
        className={triggerClassName ?? 'btn-icon'}
      >
        {trigger ?? <Icon name="more" />}
      </button>
      {open && createPortal(
        <div
          ref={listRef}
          id={menuId}
          role="menu"
          aria-label={label}
          onKeyDown={onListKey}
          style={{ top: pos?.top ?? -9999, left: pos?.left ?? -9999, minWidth: pos?.minWidth }}
          className="fixed z-[60] py-1 bg-surface-3 border border-border rounded-control shadow-overlay animate-fade-in"
        >
          {items.map((item, idx) => {
            if (item.type === 'divider') return <div key={idx} className="my-1 border-t border-border" role="separator" />
            if (item.type === 'label') return <div key={idx} className="px-3 pt-2 pb-1 text-[12px] text-text-tertiary">{item.label}</div>
            const cls = `flex w-full items-center gap-2.5 h-9 px-3 text-body text-left outline-none transition-colors
              ${item.disabled ? 'text-text-quaternary cursor-not-allowed' : item.danger ? 'text-status-failed hover:bg-status-failed-bg focus:bg-status-failed-bg' : 'text-text-primary hover:bg-surface-5 focus:bg-surface-5'}`
            const content = (
              <>
                {item.icon && <Icon name={item.icon} className={item.danger ? '' : 'text-text-secondary'} />}
                <span className="flex-1 whitespace-nowrap">{item.label}</span>
                {item.hint && <span className="text-meta text-text-tertiary">{item.hint}</span>}
              </>
            )
            if (item.to && !item.disabled) {
              return (
                <Link key={idx} to={item.to} role="menuitem" tabIndex={-1} className={cls} onClick={() => close(false)}>
                  {content}
                </Link>
              )
            }
            return (
              <button
                key={idx}
                type="button"
                role="menuitem"
                tabIndex={-1}
                aria-disabled={item.disabled || undefined}
                className={cls}
                onClick={() => { if (item.disabled) return; close(); item.onSelect?.() }}
              >
                {content}
              </button>
            )
          })}
        </div>,
        document.body,
      )}
    </>
  )
}

/* ================================================================ Tooltip */

/**
 * Hover/focus tooltip rendered in a portal so scroll containers can't clip it.
 * The trigger must be focusable for keyboard users.
 */
export function Tooltip({ content, children, side = 'top', disabled }: {
  content: ReactNode; children: ReactNode; side?: 'top' | 'right' | 'bottom'; disabled?: boolean
}) {
  const [rect, setRect] = useState<DOMRect | null>(null)
  const ref = useRef<HTMLSpanElement>(null)
  const id = useId()
  if (disabled) return <>{children}</>
  const show = () => ref.current && setRect(ref.current.getBoundingClientRect())
  const hide = () => setRect(null)
  let style: CSSProperties = {}
  if (rect) {
    if (side === 'right') style = { left: rect.right + 8, top: rect.top + rect.height / 2, transform: 'translateY(-50%)' }
    else if (side === 'bottom') style = { left: rect.left + rect.width / 2, top: rect.bottom + 8, transform: 'translateX(-50%)' }
    else style = { left: rect.left + rect.width / 2, top: rect.top - 8, transform: 'translate(-50%, -100%)' }
  }
  return (
    <span
      ref={ref}
      className="inline-flex max-w-full"
      onMouseEnter={show}
      onMouseLeave={hide}
      onFocus={show}
      onBlur={hide}
      aria-describedby={rect ? id : undefined}
    >
      {children}
      {rect && createPortal(
        <span
          id={id}
          role="tooltip"
          style={style}
          className="pointer-events-none fixed z-[70] whitespace-nowrap px-2 py-1 rounded-badge bg-surface-5 border border-border-hover text-meta text-text-primary shadow-overlay"
        >
          {content}
        </span>,
        document.body,
      )}
    </span>
  )
}

/* ================================================================ TabBar */

/** Section tabs: sentence case, amber underline on the current tab. */
export function TabBar<K extends string>({ tabs, active, onChange, label }: {
  tabs: { key: K; label: ReactNode }[]
  active: K
  onChange: (k: K) => void
  label: string
}) {
  return (
    <div className="flex border-b border-border overflow-x-auto scrollbar-none" role="tablist" aria-label={label}>
      {tabs.map((t) => {
        const on = t.key === active
        return (
          <button
            key={t.key}
            type="button"
            role="tab"
            aria-selected={on}
            onClick={() => onChange(t.key)}
            className={`relative shrink-0 whitespace-nowrap h-11 px-3 text-body font-medium transition-colors ${on ? 'text-text-primary' : 'text-text-tertiary hover:text-text-primary'}`}
          >
            {t.label}
            {on && <span className="absolute left-3 right-3 -bottom-px h-0.5 bg-accent rounded-full" aria-hidden="true" />}
          </button>
        )
      })}
    </div>
  )
}
