import type { SVGProps } from 'react'

/**
 * One outline icon set for the whole UI. 24px grid, 1.6 stroke, round caps.
 * Use size 16 in controls and 18 in navigation (PRD §2.1).
 */
const PATHS = {
  dashboard: 'M4 5a1 1 0 011-1h4a1 1 0 011 1v5a1 1 0 01-1 1H5a1 1 0 01-1-1V5zm10 0a1 1 0 011-1h4a1 1 0 011 1v3a1 1 0 01-1 1h-4a1 1 0 01-1-1V5zM4 15a1 1 0 011-1h4a1 1 0 011 1v4a1 1 0 01-1 1H5a1 1 0 01-1-1v-4zm10-3a1 1 0 011-1h4a1 1 0 011 1v7a1 1 0 01-1 1h-4a1 1 0 01-1-1v-7z',
  projects: 'M3 7a2 2 0 012-2h4l2 2h8a2 2 0 012 2v8a2 2 0 01-2 2H5a2 2 0 01-2-2V7z',
  apps: 'M20 7l-8-4-8 4m16 0l-8 4m8-4v10l-8 4m0-10L4 7m8 4v10M4 7v10l8 4',
  secrets: 'M12 15v2m-6 4h12a2 2 0 002-2v-6a2 2 0 00-2-2H6a2 2 0 00-2 2v6a2 2 0 002 2zm10-10V7a4 4 0 00-8 0v4h8z',
  middlewares: 'M4 6h16M4 12h16M4 18h16M8 4v4M16 10v4M11 16v4',
  logDrains: 'M4 6h16M6 11h12M9 16h6M12 16v5',
  templates: 'M4 5a1 1 0 011-1h14a1 1 0 011 1v3a1 1 0 01-1 1H5a1 1 0 01-1-1V5zm0 9a1 1 0 011-1h6a1 1 0 011 1v5a1 1 0 01-1 1H5a1 1 0 01-1-1v-5zm11-1h4a1 1 0 011 1v5a1 1 0 01-1 1h-4a1 1 0 01-1-1v-5a1 1 0 011-1z',
  health: 'M3 12h4l3-8 4 16 3-8h4',
  settings: 'M10.3 4.3c.4-1.8 2.9-1.8 3.4 0a1.7 1.7 0 002.6 1c1.5-.9 3.3.8 2.3 2.4a1.7 1.7 0 001.1 2.6c1.7.4 1.7 2.9 0 3.4a1.7 1.7 0 00-1.1 2.5c1 1.6-.8 3.3-2.3 2.4a1.7 1.7 0 00-2.6 1c-.4 1.8-2.9 1.8-3.4 0a1.7 1.7 0 00-2.5-1c-1.6.9-3.3-.8-2.4-2.4a1.7 1.7 0 00-1-2.5c-1.8-.5-1.8-3 0-3.4a1.7 1.7 0 001-2.6c-.9-1.6.8-3.3 2.4-2.4a1.7 1.7 0 002.5-1zM15 12a3 3 0 11-6 0 3 3 0 016 0z',
  search: 'M21 21l-5.2-5.2M17 10.5a6.5 6.5 0 11-13 0 6.5 6.5 0 0113 0z',
  refresh: 'M4 4v5h5M20 20v-5h-5M19.4 9A8 8 0 006 6.3L4 9m16 6l-2 2.7A8 8 0 014.6 15',
  plus: 'M12 5v14M5 12h14',
  chevronDown: 'M6 9l6 6 6-6',
  chevronRight: 'M9 6l6 6-6 6',
  chevronLeft: 'M15 6l-6 6 6 6',
  chevronUpDown: 'M8 9l4-4 4 4M16 15l-4 4-4-4',
  arrowRight: 'M5 12h14M13 6l6 6-6 6',
  arrowUp: 'M12 19V5M6 11l6-6 6 6',
  arrowDown: 'M12 5v14M18 13l-6 6-6-6',
  more: 'M12 6h.01M12 12h.01M12 18h.01',
  moreH: 'M6 12h.01M12 12h.01M18 12h.01',
  close: 'M6 6l12 12M18 6L6 18',
  check: 'M5 13l4 4L19 7',
  copy: 'M9 9h10v10a1 1 0 01-1 1H10a1 1 0 01-1-1V9zM5 15H4a1 1 0 01-1-1V5a1 1 0 011-1h9a1 1 0 011 1v1',
  logs: 'M4 6h16M4 10h10M4 14h16M4 18h8',
  terminal: 'M5 8l4 4-4 4M12 16h7M4 4h16a1 1 0 011 1v14a1 1 0 01-1 1H4a1 1 0 01-1-1V5a1 1 0 011-1z',
  externalLink: 'M14 4h6v6M20 4l-9 9M18 14v5a1 1 0 01-1 1H5a1 1 0 01-1-1V7a1 1 0 011-1h5',
  rocket: 'M12 15l-3-3m3 3a17 17 0 004.5-3.3C19 9.2 20.5 6 20 4c-2-.5-5.2 1-7.7 3.5A17 17 0 009 12m3 3v4l2.5-1.5L15 13M9 12H5l1.5-2.5L11 9M5.5 16.5C4 17 3.5 20.5 3.5 20.5s3.5-.5 4-2',
  pencil: 'M16.5 3.5l4 4L8 20H4v-4L16.5 3.5z',
  trash: 'M4 7h16M10 11v6M14 11v6M9 7V4h6v3M6 7l1 13h10l1-13',
  undo: 'M4 4v5h5M4.6 9A8 8 0 1112 20',
  scale: 'M4 20V10M10 20V4M16 20v-8M22 20H2',
  key: 'M15 7a4 4 0 11-3.2 6.4L4 21H3v-3l7.6-7.8A4 4 0 0115 7z',
  stop: 'M7 7h10v10H7z',
  play: 'M7 5l12 7-12 7V5z',
  moon: 'M20 14.5A8 8 0 019.5 4 8 8 0 1020 14.5z',
  sun: 'M12 3v2M12 19v2M4.2 4.2l1.4 1.4M18.4 18.4l1.4 1.4M3 12h2M19 12h2M4.2 19.8l1.4-1.4M18.4 5.6l1.4-1.4M16 12a4 4 0 11-8 0 4 4 0 018 0z',
  alert: 'M12 9v4M12 17h.01M10.3 3.9L2.4 18a2 2 0 001.7 3h15.8a2 2 0 001.7-3L13.7 3.9a2 2 0 00-3.4 0z',
  alertCircle: 'M12 8v4M12 16h.01M21 12a9 9 0 11-18 0 9 9 0 0118 0z',
  checkCircle: 'M9 12l2 2 4-4M21 12a9 9 0 11-18 0 9 9 0 0118 0z',
  xCircle: 'M15 9l-6 6M9 9l6 6M21 12a9 9 0 11-18 0 9 9 0 0118 0z',
  clock: 'M12 7v5l3 3M21 12a9 9 0 11-18 0 9 9 0 0118 0z',
  pause: 'M10 9v6M14 9v6M21 12a9 9 0 11-18 0 9 9 0 0118 0z',
  stopCircle: 'M9 9h6v6H9zM21 12a9 9 0 11-18 0 9 9 0 0118 0z',
  loader: 'M12 3a9 9 0 109 9',
  sidebar: 'M4 4h16a1 1 0 011 1v14a1 1 0 01-1 1H4a1 1 0 01-1-1V5a1 1 0 011-1zM9 4v16',
  menu: 'M4 6h16M4 12h16M4 18h16',
  logout: 'M15 16l4-4-4-4M19 12H9M12 20H6a2 2 0 01-2-2V6a2 2 0 012-2h6',
  grid: 'M4 4h6v6H4zM14 4h6v6h-6zM4 14h6v6H4zM14 14h6v6h-6z',
  list: 'M8 6h12M8 12h12M8 18h12M4 6h.01M4 12h.01M4 18h.01',
  filter: 'M4 5h16l-6 7v6l-4 2v-8L4 5z',
  globe: 'M21 12a9 9 0 11-18 0 9 9 0 0118 0zM3 12h18M12 3a14 14 0 010 18M12 3a14 14 0 000 18',
  server: 'M4 5h16v6H4zM4 13h16v6H4zM8 8h.01M8 16h.01',
  pods: 'M12 3l8 4.5v9L12 21l-8-4.5v-9L12 3z',
  restart: 'M4 4v5h5M20 20v-5h-5M20 9A8 8 0 006.3 5.7M4 15a8 8 0 0013.7 3.3',
  image: 'M21 16V8a2 2 0 00-1-1.7l-7-4a2 2 0 00-2 0l-7 4A2 2 0 003 8v8a2 2 0 001 1.7l7 4a2 2 0 002 0l7-4a2 2 0 001-1.7zM3.3 7L12 12l8.7-5M12 22V12',
  lock: 'M7 11V7a5 5 0 0110 0v4M5 11h14v10H5z',
  shield: 'M12 3l8 3v6c0 5-3.5 8-8 9-4.5-1-8-4-8-9V6l8-3z',
  user: 'M16 7a4 4 0 11-8 0 4 4 0 018 0zM4 21a8 8 0 0116 0',
  users: 'M17 20a5 5 0 00-10 0M12 11a4 4 0 100-8 4 4 0 000 8zM21 20a4 4 0 00-3-3.9M17 3.1a4 4 0 010 7.8M3 20a4 4 0 013-3.9M7 3.1a4 4 0 000 7.8',
  calendar: 'M4 6h16v14H4zM4 10h16M8 3v4M16 3v4',
  git: 'M6 3v12M18 9a3 3 0 11-6 0 3 3 0 016 0zM6 21a3 3 0 100-6 3 3 0 000 6zM15 9c0 5-9 4-9 9',
  link: 'M10 14a4 4 0 005.7 0l3-3a4 4 0 00-5.7-5.7l-1 1M14 10a4 4 0 00-5.7 0l-3 3a4 4 0 005.7 5.7l1-1',
  eye: 'M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12zM15 12a3 3 0 11-6 0 3 3 0 016 0z',
  eyeOff: 'M3 3l18 18M10.6 10.6a3 3 0 004.2 4.2M9.9 5.1A10 10 0 0112 5c6.5 0 10 7 10 7a17 17 0 01-3.2 4.2M6.6 6.6C3.9 8.4 2 12 2 12s3.5 7 10 7c1.7 0 3.2-.4 4.5-1.1',
  download: 'M12 4v12M6 10l6 6 6-6M4 20h16',
  upload: 'M12 20V8M6 14l6-6 6 6M4 4h16',
  file: 'M14 3H7a2 2 0 00-2 2v14a2 2 0 002 2h10a2 2 0 002-2V8l-5-5zM14 3v5h5',
  folder: 'M3 7a2 2 0 012-2h4l2 2h8a2 2 0 012 2v8a2 2 0 01-2 2H5a2 2 0 01-2-2V7z',
  cpu: 'M9 9h6v6H9zM4 9h2M4 15h2M18 9h2M18 15h2M9 4v2M15 4v2M9 18v2M15 18v2M6 6h12v12H6z',
  activity: 'M3 12h4l3-8 4 16 3-8h4',
} as const

export type IconName = keyof typeof PATHS

export interface IconProps extends Omit<SVGProps<SVGSVGElement>, 'name'> {
  name: IconName
  size?: number
  strokeWidth?: number
  /** Spinning loader. */
  spin?: boolean
}

// Dot glyphs need a heavier stroke to read at 16px.
const HEAVY = new Set<IconName>(['more', 'moreH'])

export function Icon({ name, size = 16, strokeWidth, spin, className = '', ...rest }: IconProps) {
  strokeWidth ??= HEAVY.has(name) ? 2.6 : 1.6
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={strokeWidth}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      focusable="false"
      className={`shrink-0 ${spin ? 'animate-spin' : ''} ${className}`}
      {...rest}
    >
      <path d={PATHS[name]} />
    </svg>
  )
}
