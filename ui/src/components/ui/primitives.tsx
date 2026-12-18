import { forwardRef, useState, type ButtonHTMLAttributes, type ReactNode } from 'react'
import { Link } from 'react-router-dom'
import { Icon, type IconName } from './Icon'
import { phaseMeta, TONE_CLASSES, type Tone } from '../../lib/status'

/* ================================================================ Button */

type ButtonVariant = 'primary' | 'secondary' | 'ghost' | 'danger'

export interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: ButtonVariant
  size?: 'md' | 'sm'
  icon?: IconName
  loading?: boolean
}

const VARIANT_CLASS: Record<ButtonVariant, string> = {
  primary: 'btn-primary',
  secondary: 'btn-secondary',
  ghost: 'btn-ghost',
  danger: 'btn-danger',
}

export const Button = forwardRef<HTMLButtonElement, ButtonProps>(function Button(
  { variant = 'secondary', size = 'md', icon, loading, children, className = '', disabled, type = 'button', ...rest },
  ref,
) {
  return (
    <button
      ref={ref}
      type={type}
      disabled={disabled || loading}
      aria-busy={loading || undefined}
      className={`${VARIANT_CLASS[variant]} ${size === 'sm' ? 'btn-sm' : ''} ${className}`}
      {...rest}
    >
      {loading ? <Icon name="loader" spin /> : icon ? <Icon name={icon} /> : null}
      {children}
    </button>
  )
})

/** Square icon-only button. `label` is required: it is the accessible name and tooltip. */
export const IconButton = forwardRef<HTMLButtonElement, ButtonHTMLAttributes<HTMLButtonElement> & { icon: IconName; label: string; spin?: boolean }>(
  function IconButton({ icon, label, spin, className = '', type = 'button', ...rest }, ref) {
    return (
      <button ref={ref} type={type} aria-label={label} title={label} className={`btn-icon ${className}`} {...rest}>
        <Icon name={icon} spin={spin} />
      </button>
    )
  },
)

/* ================================================================ Badges */

export function Badge({ tone = 'neutral', icon, children, className = '', title }: {
  tone?: Tone; icon?: IconName; children: ReactNode; className?: string; title?: string
}) {
  const t = TONE_CLASSES[tone]
  return (
    <span className={`status-badge ${t.bg} ${t.text} ${className}`} title={title}>
      {icon && <Icon name={icon} size={14} />}
      {children}
    </span>
  )
}

/** App phase badge. Word + icon + tint: state never reads by colour alone. */
export function StatusBadge({ phase, className = '', title }: { phase?: string | null; className?: string; title?: string }) {
  const m = phaseMeta(phase)
  return (
    <Badge tone={m.tone} icon={m.icon} className={className} title={title ?? phase ?? undefined}>
      {m.label}
    </Badge>
  )
}

/* ================================================================ Panel */

export function Panel({
  title, icon, meta, actions, children, className = '', bodyClassName = '', compact, as: Tag = 'section', id,
}: {
  title?: ReactNode
  icon?: IconName
  meta?: ReactNode
  actions?: ReactNode
  children?: ReactNode
  className?: string
  bodyClassName?: string
  compact?: boolean
  as?: 'section' | 'div' | 'article'
  id?: string
}) {
  const pad = compact ? 'p-4' : 'p-5'
  return (
    <Tag className={`panel overflow-hidden ${className}`} aria-labelledby={title && id ? `${id}-title` : undefined}>
      {(title || actions) && (
        <header className={`panel-header ${compact ? 'px-4 min-h-[48px]' : ''}`}>
          <div className="flex items-center gap-3 min-w-0">
            {icon && (
              <span className="hidden sm:flex w-8 h-8 rounded-control border border-border bg-surface-3 items-center justify-center text-text-secondary shrink-0">
                <Icon name={icon} />
              </span>
            )}
            <div className="min-w-0 flex items-baseline gap-2">
              {title && <h2 id={id ? `${id}-title` : undefined} className="section-title truncate">{title}</h2>}
              {meta && <span className="text-meta text-text-tertiary truncate">{meta}</span>}
            </div>
          </div>
          {actions && <div className="flex items-center gap-2 shrink-0">{actions}</div>}
        </header>
      )}
      {children !== undefined && <div className={bodyClassName || pad}>{children}</div>}
    </Tag>
  )
}

/* ================================================================ PageHeader */

export function PageHeader({ title, meta, actions, children }: {
  title: ReactNode; meta?: ReactNode; actions?: ReactNode; children?: ReactNode
}) {
  return (
    <div className="flex flex-wrap items-start justify-between gap-x-6 gap-y-3">
      <div className="min-w-0">
        <h1 className="page-title flex items-center gap-3 flex-wrap">{title}</h1>
        {meta && <div className="mt-1 text-body text-text-secondary">{meta}</div>}
        {children}
      </div>
      {actions && <div className="flex flex-wrap items-center gap-2">{actions}</div>}
    </div>
  )
}

/* ================================================================ MetricTile */

/**
 * A summary figure. The supporting line carries context, never a fabricated trend.
 * `to` makes the whole tile a link to the matching filtered view.
 */
export function MetricTile({
  label, icon, value, unit, support, tone, to, loading, title,
}: {
  label: string
  icon?: IconName
  value: ReactNode
  unit?: ReactNode
  support?: ReactNode
  tone?: Tone
  to?: string
  loading?: boolean
  title?: string
}) {
  const valueColor = tone && tone !== 'neutral' ? TONE_CLASSES[tone].text : 'text-text-primary'
  const body = (
    <>
      <div className="flex items-center gap-2.5 px-4 pt-4">
        {icon && (
          <span className="hidden sm:flex w-7 h-7 rounded-control border border-border bg-surface-3 items-center justify-center text-text-secondary">
            <Icon name={icon} size={15} />
          </span>
        )}
        <span className="kpi-label truncate sm:whitespace-normal">{label}</span>
        {to && <Icon name="arrowRight" size={14} className="hidden sm:block ml-auto text-text-quaternary group-hover:text-text-secondary transition-colors" />}
      </div>
      <div className="px-4 pt-2 sm:pt-3 pb-3 sm:pb-4 flex items-baseline gap-1.5 min-h-[48px] sm:min-h-[56px]">
        {loading ? (
          <span className="skeleton h-7 w-16 mt-1" />
        ) : (
          <>
            <span className={`kpi-value ${valueColor}`}>{value}</span>
            {unit && <span className="text-meta text-text-tertiary">{unit}</span>}
          </>
        )}
      </div>
      <div className="mt-auto px-4 min-h-[40px] py-2.5 sm:py-0 sm:h-10 flex items-center border-t border-border bg-surface-1 text-meta text-text-secondary sm:truncate">
        {loading ? <span className="skeleton h-3 w-24" /> : support}
      </div>
    </>
  )
  const cls = 'panel flex flex-col group overflow-hidden transition-colors'
  return to ? (
    <Link to={to} className={`${cls} hover:border-border-hover hover:bg-surface-3`} title={title}>{body}</Link>
  ) : (
    <div className={cls} title={title}>{body}</div>
  )
}

/* ================================================================ SegmentedBar */

export interface Segment {
  key: string
  label: string
  value: number
  tone: Tone
  /** Overrides the tone's fill class. */
  fill?: string
  to?: string
}

/**
 * One thin composition bar. Widths are exactly proportional (never exaggerated);
 * the labelled legend is the interaction target, so tiny segments stay selectable.
 */
export function SegmentedBar({ segments, total, ariaLabel }: { segments: Segment[]; total: number; ariaLabel: string }) {
  const visible = segments.filter((s) => s.value > 0)
  return (
    <div>
      <div className="flex h-1.5 w-full rounded-full overflow-hidden bg-surface-5 gap-px" role="img" aria-label={ariaLabel}>
        {total > 0 && visible.map((s) => (
          <div
            key={s.key}
            className={`h-full min-w-[2px] ${s.fill ?? TONE_CLASSES[s.tone].fill}`}
            style={{ width: `${(s.value / total) * 100}%` }}
            title={`${s.label}: ${s.value}`}
          />
        ))}
      </div>
      <ul className="flex flex-wrap items-center gap-x-1 gap-y-1 mt-3">
        {visible.map((s) => {
          const inner = (
            <>
              <span className={`w-2 h-2 rounded-[2px] ${s.fill ?? TONE_CLASSES[s.tone].fill}`} aria-hidden="true" />
              <span className="text-text-secondary">{s.label}</span>
              <span className="text-text-primary font-medium tabular-nums">{s.value}</span>
            </>
          )
          const cls = 'inline-flex items-center gap-2 h-8 px-2 rounded-control text-meta'
          return (
            <li key={s.key}>
              {s.to ? (
                <Link to={s.to} className={`${cls} hover:bg-surface-4 transition-colors`}>{inner}</Link>
              ) : (
                <span className={cls}>{inner}</span>
              )}
            </li>
          )
        })}
      </ul>
    </div>
  )
}

/* ================================================================ states */

export function Spinner({ label = 'Loading', className = '' }: { label?: string; className?: string }) {
  return (
    <div className={`flex items-center justify-center gap-2 py-16 text-meta text-text-tertiary ${className}`} role="status">
      <Icon name="loader" spin size={16} />
      <span>{label}…</span>
    </div>
  )
}

export function Skeleton({ className = '' }: { className?: string }) {
  return <span className={`skeleton block ${className}`} aria-hidden="true" />
}

export function SkeletonRows({ rows = 4, cols = 4 }: { rows?: number; cols?: number }) {
  return (
    <div className="divide-y divide-border" aria-hidden="true">
      {Array.from({ length: rows }).map((_, i) => (
        <div key={i} className="flex items-center gap-6 px-4 h-12">
          {Array.from({ length: cols }).map((__, j) => (
            <Skeleton key={j} className={`h-3 ${j === 0 ? 'w-40' : 'w-16'}`} />
          ))}
        </div>
      ))}
    </div>
  )
}

export function EmptyState({ icon = 'apps', title, body, action, className = '' }: {
  icon?: IconName; title: string; body?: ReactNode; action?: ReactNode; className?: string
}) {
  return (
    <div className={`px-6 py-12 text-center ${className}`}>
      <span className="w-10 h-10 rounded-control border border-border bg-surface-3 flex items-center justify-center mx-auto mb-3 text-text-tertiary">
        <Icon name={icon} size={18} />
      </span>
      <p className="text-body font-medium text-text-primary">{title}</p>
      {body && <p className="text-meta text-text-tertiary mt-1 max-w-sm mx-auto">{body}</p>}
      {action && <div className="mt-4 flex justify-center">{action}</div>}
    </div>
  )
}

export function ErrorState({ title = 'Couldn’t load this', error, onRetry, className = '' }: {
  title?: string; error?: unknown; onRetry?: () => void; className?: string
}) {
  const msg = error instanceof Error ? error.message : typeof error === 'string' ? error : undefined
  return (
    <div className={`px-6 py-10 text-center ${className}`} role="alert">
      <span className="w-10 h-10 rounded-control border border-status-failed/25 bg-status-failed-bg flex items-center justify-center mx-auto mb-3 text-status-failed">
        <Icon name="alertCircle" size={18} />
      </span>
      <p className="text-body font-medium text-text-primary">{title}</p>
      {msg && <p className="text-meta text-text-tertiary mt-1 max-w-md mx-auto break-words">{msg}</p>}
      {onRetry && <Button size="sm" icon="refresh" className="mt-4" onClick={onRetry}>Retry</Button>}
    </div>
  )
}

/** Inline notice for warnings / errors inside forms and panels. */
export function Notice({ tone = 'warning', title, children, className = '' }: {
  tone?: Tone; title?: ReactNode; children?: ReactNode; className?: string
}) {
  const t = TONE_CLASSES[tone]
  const icon: IconName = tone === 'danger' ? 'alertCircle' : tone === 'success' ? 'checkCircle' : tone === 'info' || tone === 'neutral' ? 'alertCircle' : 'alert'
  return (
    <div className={`flex gap-3 rounded-control border ${t.border} ${t.bg} px-3.5 py-3 ${className}`} role={tone === 'danger' ? 'alert' : undefined}>
      <Icon name={icon} className={`${t.text} mt-0.5`} />
      <div className="min-w-0 text-meta text-text-secondary">
        {title && <p className="text-text-primary font-medium mb-0.5">{title}</p>}
        {children}
      </div>
    </div>
  )
}

/* ================================================================ copy */

export function CopyButton({ value, label = 'Copy', className = '' }: { value: string; label?: string; className?: string }) {
  const [copied, setCopied] = useState(false)
  return (
    <button
      type="button"
      onClick={async (e) => {
        e.preventDefault()
        e.stopPropagation()
        try {
          await navigator.clipboard.writeText(value)
          setCopied(true)
          setTimeout(() => setCopied(false), 1400)
        } catch { /* clipboard unavailable */ }
      }}
      aria-label={copied ? 'Copied' : label}
      title={copied ? 'Copied' : label}
      className={`inline-flex items-center justify-center w-7 h-7 rounded-badge text-text-tertiary hover:text-text-primary hover:bg-surface-4 transition-colors ${className}`}
    >
      <Icon name={copied ? 'check' : 'copy'} size={14} className={copied ? 'text-status-running' : ''} />
    </button>
  )
}

/** A technical value (image, DNS, ID) shown in mono with a copy control. */
export function TechValue({ value, display, className = '' }: { value: string; display?: string; className?: string }) {
  return (
    <span className={`inline-flex items-center gap-1 min-w-0 max-w-full ${className}`}>
      <span className="font-mono text-tech text-text-primary truncate" title={value}>{display ?? value}</span>
      <CopyButton value={value} />
    </span>
  )
}

/* ================================================================ Field */

export function Field({ label, hint, error, htmlFor, children, className = '' }: {
  label: ReactNode; hint?: ReactNode; error?: ReactNode; htmlFor?: string; children: ReactNode; className?: string
}) {
  return (
    <div className={className}>
      <label className="label" htmlFor={htmlFor}>{label}</label>
      {children}
      {error ? <p className="mt-1.5 text-meta text-status-failed">{error}</p> : hint ? <p className="mt-1.5 hint">{hint}</p> : null}
    </div>
  )
}

/* ================================================================ Kbd */

export function Kbd({ children }: { children: ReactNode }) {
  return (
    <kbd className="inline-flex items-center justify-center min-w-[20px] h-5 px-1 rounded-[4px] border border-border bg-surface-3 text-[11px] font-mono text-text-secondary">
      {children}
    </kbd>
  )
}
