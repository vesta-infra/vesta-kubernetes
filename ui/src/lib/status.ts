import type { IconName } from '../components/ui/Icon'

/**
 * The single source of truth for how an app phase is presented.
 *
 * Every phase the operator can report is listed. An unknown phase is preserved as
 * text with a neutral tone rather than being folded into "Pending", which used to
 * mislabel crash-looping apps as merely starting up.
 *
 * Sleeping and Stopped are neutral: scale-to-zero is usually intentional and is not
 * by itself a problem (PRD §3 health rules).
 */
export type Tone = 'success' | 'warning' | 'danger' | 'degraded' | 'neutral' | 'info'

export interface PhaseMeta {
  label: string
  tone: Tone
  icon: IconName
  /** A confirmed problem state. Used for the "Reported problems" subset. */
  problem: boolean
  /** Optional bar fill when two states share a tone (e.g. Sleeping vs Stopped). */
  fill?: string
}

export const PHASES: Record<string, PhaseMeta> = {
  Running: { label: 'Running', tone: 'success', icon: 'checkCircle', problem: false },
  Deploying: { label: 'Deploying', tone: 'info', icon: 'loader', problem: false },
  Building: { label: 'Building', tone: 'info', icon: 'loader', problem: false },
  Pending: { label: 'Pending', tone: 'warning', icon: 'clock', problem: false },
  Degraded: { label: 'Degraded', tone: 'degraded', icon: 'alert', problem: true },
  CrashLoopBackOff: { label: 'Crash loop', tone: 'danger', icon: 'xCircle', problem: true },
  Failed: { label: 'Failed', tone: 'danger', icon: 'xCircle', problem: true },
  Sleeping: { label: 'Sleeping', tone: 'neutral', icon: 'moon', problem: false, fill: 'bg-[#5C5C5C]' },
  Stopped: { label: 'Stopped', tone: 'neutral', icon: 'stopCircle', problem: false, fill: 'bg-[#D4D4D4]' },
}

/** Display order for state breakdowns. */
export const PHASE_ORDER = ['Running', 'Deploying', 'Building', 'Pending', 'Degraded', 'CrashLoopBackOff', 'Failed', 'Sleeping', 'Stopped']

export const PROBLEM_PHASES = Object.entries(PHASES).filter(([, m]) => m.problem).map(([k]) => k)

export function phaseMeta(phase?: string | null): PhaseMeta {
  if (!phase) return { label: 'Unknown', tone: 'neutral', icon: 'alertCircle', problem: false }
  return PHASES[phase] ?? { label: phase, tone: 'neutral', icon: 'alertCircle', problem: false }
}

export function isProblem(phase?: string | null): boolean {
  return !!phase && PROBLEM_PHASES.includes(phase)
}

export const TONE_CLASSES: Record<Tone, { text: string; bg: string; fill: string; border: string }> = {
  success: { text: 'text-status-running', bg: 'bg-status-running-bg', fill: 'bg-status-running', border: 'border-status-running/25' },
  warning: { text: 'text-status-pending', bg: 'bg-status-pending-bg', fill: 'bg-status-pending', border: 'border-status-pending/25' },
  danger: { text: 'text-status-failed', bg: 'bg-status-failed-bg', fill: 'bg-status-failed', border: 'border-status-failed/25' },
  degraded: { text: 'text-status-degraded', bg: 'bg-status-degraded-bg', fill: 'bg-status-degraded', border: 'border-status-degraded/25' },
  info: { text: 'text-status-info', bg: 'bg-status-info-bg', fill: 'bg-status-info', border: 'border-status-info/25' },
  neutral: { text: 'text-text-secondary', bg: 'bg-surface-4', fill: 'bg-[#5C5C5C]', border: 'border-border' },
}

/* ------------------------------------------------------------------ time */

export function timeAgo(dateStr?: string | number | null): string {
  if (!dateStr) return ''
  const t = typeof dateStr === 'number' ? dateStr : new Date(dateStr).getTime()
  if (Number.isNaN(t)) return ''
  const secs = Math.floor((Date.now() - t) / 1000)
  if (secs < 45) return 'just now'
  const mins = Math.floor(secs / 60)
  if (mins < 60) return `${Math.max(1, mins)}m ago`
  const hours = Math.floor(mins / 60)
  if (hours < 24) return `${hours}h ago`
  const days = Math.floor(hours / 24)
  if (days < 30) return `${days}d ago`
  return new Date(t).toLocaleDateString(undefined, { month: 'short', day: 'numeric', year: 'numeric' })
}

/** Exact timestamp with the viewer's timezone, for tooltips and titles. */
export function exactTime(dateStr?: string | number | null): string {
  if (!dateStr) return ''
  const d = new Date(dateStr)
  if (Number.isNaN(d.getTime())) return ''
  return d.toLocaleString(undefined, {
    year: 'numeric', month: 'short', day: 'numeric',
    hour: '2-digit', minute: '2-digit', second: '2-digit', timeZoneName: 'short',
  })
}

export function clockTime(ms: number): string {
  return new Date(ms).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit', second: '2-digit' })
}

/** The tag portion of an image reference: registry/repo:tag@sha -> tag (or short digest). */
export function imageTag(ref?: string | null): string {
  if (!ref) return ''
  const at = ref.indexOf('@')
  if (at >= 0) return ref.slice(at + 1, at + 1 + 19)
  const slash = ref.lastIndexOf('/')
  const colon = ref.lastIndexOf(':')
  return colon > slash ? ref.slice(colon + 1) : 'latest'
}

export function imageRepo(ref?: string | null): string {
  if (!ref) return ''
  const at = ref.indexOf('@')
  const base = at >= 0 ? ref.slice(0, at) : ref
  const slash = base.lastIndexOf('/')
  const colon = base.lastIndexOf(':')
  return colon > slash ? base.slice(0, colon) : base
}
