import { Outlet, NavLink, Link, useNavigate, useLocation, matchPath } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { useCallback, useEffect, useState } from 'react'
import UpdateBanner from './UpdateBanner'
import { CommandSearch, SEARCH_SHORTCUT } from './CommandSearch'
import { Icon, Kbd, Menu, Tooltip, type IconName } from './ui'
import { useUserRole } from '../lib/useRole'
import { useMediaQuery } from '../lib/useMediaQuery'
import { api } from '../lib/api'

interface NavItem { to: string; label: string; icon: IconName }

// Order is fixed by the PRD (§2.2) and matches the existing product.
const mainNavItems: NavItem[] = [
  { to: '/', label: 'Dashboard', icon: 'dashboard' },
  { to: '/projects', label: 'Projects', icon: 'projects' },
  { to: '/apps', label: 'Apps', icon: 'apps' },
  { to: '/secrets', label: 'Secrets', icon: 'secrets' },
  { to: '/middlewares', label: 'Middlewares', icon: 'middlewares' },
  { to: '/log-drains', label: 'Log Drains', icon: 'logDrains' },
  { to: '/templates', label: 'Templates', icon: 'templates' },
  { to: '/health', label: 'Health', icon: 'health' },
  { to: '/cluster', label: 'Cluster', icon: 'server' },
]
const settingsItem: NavItem = { to: '/settings', label: 'Settings', icon: 'settings' }
const allNavItems = [...mainNavItems, settingsItem]

// The release workflow passes the git tag as APP_VERSION, which already carries a
// leading "v" -- prefixing another one rendered "vv0.6.1".
const rawVersion = import.meta.env.VITE_APP_VERSION || 'dev'
const appVersion = /^\d/.test(rawVersion) ? `v${rawVersion}` : rawVersion

// Pages that render their own PageHeader. Every other page gets a title from the shell.
const SELF_TITLED = ['/', '/apps', '/apps/:appId', '/projects', '/projects/:projectId', '/secrets', '/middlewares', '/log-drains', '/templates', '/health', '/cluster', '/settings']

const collapseKey = (user?: string) => `vesta-sidebar-collapsed:${user || 'anon'}`

export default function Layout() {
  const navigate = useNavigate()
  const location = useLocation()
  const [user, setUser] = useState<{ username?: string; email?: string } | null>(null)
  const [roleOverride, setRoleOverride] = useState<string | null>(null)
  const storedRole = useUserRole()
  const role = roleOverride ?? storedRole

  // ≥1280: 240px sidebar, user may collapse to a 64px rail (persisted per user).
  // 1024–1279: rail by default. <1024: off-canvas drawer.
  const isXL = useMediaQuery('(min-width: 1280px)')
  const isLG = useMediaQuery('(min-width: 1024px)')
  const [collapsedPref, setCollapsedPref] = useState(false)
  const [lgExpanded, setLgExpanded] = useState(false)
  const [navOpen, setNavOpen] = useState(false)
  const [searchOpen, setSearchOpen] = useState(false)
  useEffect(() => { setNavOpen(false); setLgExpanded(false) }, [location.pathname])

  const collapsed = isXL ? collapsedPref : isLG ? !lgExpanded : false

  useEffect(() => {
    try { setCollapsedPref(localStorage.getItem(collapseKey(user?.username)) === '1') } catch { /* ignore */ }
  }, [user?.username])

  const toggleCollapsed = () => {
    if (!isXL) { setLgExpanded((v) => !v); return }
    const next = !collapsedPref
    setCollapsedPref(next)
    try { localStorage.setItem(collapseKey(user?.username), next ? '1' : '0') } catch { /* ignore */ }
  }

  useEffect(() => {
    const token = localStorage.getItem('vesta-token')
    if (!token) {
      navigate('/login')
      return
    }
    const stored = localStorage.getItem('vesta-user')
    if (stored) {
      try { setUser(JSON.parse(stored)) } catch { /* ignore */ }
    }
    // Refresh user profile from API to ensure role is up to date
    api.getCurrentUser()
      .then((u) => {
        const updated = { username: u.username, email: u.email, role: u.role }
        setUser(updated)
        setRoleOverride(u.role)
        localStorage.setItem('vesta-user', JSON.stringify(updated))
      })
      .catch(() => { /* token may be invalid, auth guard will handle */ })
  }, [navigate])

  // ⌘K / Ctrl+K opens app search.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        setSearchOpen((o) => !o)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])
  const closeSearch = useCallback(() => setSearchOpen(false), [])

  const handleLogout = () => {
    localStorage.removeItem('vesta-token')
    localStorage.removeItem('vesta-user')
    navigate('/login')
  }

  const visibleMain = mainNavItems.filter((item) => !(role === 'viewer' && item.to === '/secrets') && !(role !== 'admin' && item.to === '/cluster'))
  const showSettings = role !== 'viewer'
  const selfTitled = SELF_TITLED.some((p) => matchPath(p, location.pathname))
  const pageTitle = allNavItems.find(
    (item) => item.to === '/' ? location.pathname === '/' : location.pathname.startsWith(item.to),
  )?.label || 'Vesta'

  const sidebarW = collapsed ? 'lg:w-16' : 'lg:w-60'

  return (
    <div className="h-[100dvh] flex bg-surface-0 overflow-hidden">
      {navOpen && (
        <div className="fixed inset-0 z-30 bg-black/60 lg:hidden" onClick={() => setNavOpen(false)} aria-hidden="true" />
      )}

      {/* ------------------------------------------------------------- sidebar */}
      <aside
        aria-label="Primary"
        className={`fixed inset-y-0 left-0 z-40 w-60 ${sidebarW} bg-surface-1 border-r border-border flex flex-col shrink-0
 transition-[transform,width] duration-150 lg:relative lg:z-auto lg:translate-x-0
 ${navOpen ? 'translate-x-0' : '-translate-x-full'}`}
      >
        <div className={`flex items-center h-14 shrink-0 ${collapsed ? 'justify-center px-0' : 'justify-between px-4'}`}>
          <Link to="/" className="flex items-center gap-2.5 min-w-0" aria-label="Vesta home">
            <span className="w-7 h-7 rounded-control bg-accent flex items-center justify-center shrink-0" aria-hidden="true">
              <span className="w-2.5 h-2.5 rounded-[2px] bg-black" />
            </span>
            {!collapsed && <span className="text-[15px] font-semibold tracking-[-0.01em] text-text-primary">Vesta</span>}
          </Link>
          {!collapsed && (
            <button
              type="button"
              onClick={isLG ? toggleCollapsed : () => setNavOpen(false)}
              className="btn-ghost w-8 h-8 px-0"
              aria-label={isLG ? 'Collapse sidebar' : 'Close navigation'}
              title={isLG ? 'Collapse sidebar' : 'Close navigation'}
            >
              <Icon name={isLG ? 'sidebar' : 'close'} />
            </button>
          )}
        </div>

        <nav className="flex-1 min-h-0 overflow-y-auto px-3 pt-2 pb-3" aria-label="Main">
          {!collapsed && <p className="px-3 pt-2 pb-2 text-[12px] font-medium text-text-tertiary">Platform</p>}
          <ul className="space-y-0.5">
            {visibleMain.map((item) => (
              <li key={item.to}><SideLink item={item} collapsed={collapsed} /></li>
            ))}
          </ul>
        </nav>

        <div className="shrink-0 px-3 pb-3 pt-2 border-t border-border space-y-0.5">
          {collapsed && (
            <Tooltip content="Expand sidebar" side="right">
              <button type="button" onClick={toggleCollapsed} className="flex items-center justify-center w-10 h-10 rounded-control text-text-secondary hover:text-text-primary hover:bg-surface-4" aria-label="Expand sidebar">
                <Icon name="sidebar" size={18} />
              </button>
            </Tooltip>
          )}
          {showSettings && <SideLink item={settingsItem} collapsed={collapsed} />}
          <div className="pt-2">
            <Menu
              label="Account"
              align="start"
              items={[
                ...(user?.email ? [{ type: 'label' as const, label: user.email }] : []),
                ...(showSettings ? [{ label: 'Settings', icon: 'settings' as IconName, to: '/settings' }] : []),
                { type: 'divider' as const },
                { label: 'Sign out', icon: 'logout', onSelect: handleLogout, danger: true },
              ]}
              triggerClassName={`flex items-center gap-2.5 w-full rounded-control border border-border bg-surface-2 hover:bg-surface-4 transition-colors text-left
                ${collapsed ? 'justify-center h-10 px-0 border-transparent bg-transparent' : 'h-12 px-2.5'}`}
              trigger={
                <>
                  <span className="w-7 h-7 rounded-full bg-surface-5 flex items-center justify-center text-[12px] font-semibold text-text-primary shrink-0">
                    {(user?.username || '?').charAt(0).toUpperCase()}
                  </span>
                  {!collapsed && (
                    <>
                      <span className="min-w-0 flex-1">
                        <span className="block text-meta font-medium text-text-primary truncate">{user?.username || 'Account'}</span>
                        {user?.email && <span className="block text-[12px] text-text-tertiary truncate">{user.email}</span>}
                      </span>
                      <Icon name="chevronUpDown" size={14} className="text-text-tertiary" />
                    </>
                  )}
                  {collapsed && <span className="sr-only">Account</span>}
                </>
              }
            />
          </div>
        </div>
      </aside>

      {/* ------------------------------------------------------------ main */}
      <div className="flex-1 min-w-0 h-full flex flex-col">
        <header className="h-14 shrink-0 flex items-center gap-3 px-4 md:px-6 xl:px-8 border-b border-border bg-surface-0">
          <button
            type="button"
            onClick={() => setNavOpen(true)}
            className="lg:hidden btn-ghost w-9 px-0 -ml-1.5"
            aria-label="Open navigation"
          >
            <Icon name="menu" size={18} />
          </button>
          <Breadcrumbs pathname={location.pathname} />
          <div className="ml-auto flex items-center gap-2">
            <button
              type="button"
              onClick={() => setSearchOpen(true)}
              className="flex items-center gap-2 h-9 w-9 md:w-64 justify-center md:justify-start md:px-3 rounded-control border border-border bg-surface-2 text-text-tertiary hover:text-text-secondary hover:border-border-hover transition-colors"
              aria-label="Search apps"
              aria-keyshortcuts="Meta+K Control+K"
            >
              <Icon name="search" />
              <span className="hidden md:inline text-body flex-1 text-left">Search apps</span>
              <span className="hidden md:inline-flex"><Kbd>{SEARCH_SHORTCUT}</Kbd></span>
            </button>
            <span className="hidden sm:inline text-[12px] font-mono text-text-tertiary pl-2" title="Vesta version">{appVersion}</span>
          </div>
        </header>

        <main id="main" className="flex-1 min-h-0 overflow-y-auto overflow-x-hidden">
          <div className="px-4 py-5 md:px-6 md:py-6 xl:px-8 xl:pt-6 xl:pb-10 animate-fade-in">
            <UpdateBanner />
            {!selfTitled && (
              <h1 className="page-title mb-5">{pageTitle}</h1>
            )}
            <Outlet />
          </div>
        </main>
      </div>

      <CommandSearch open={searchOpen} onClose={closeSearch} />
    </div>
  )
}

function SideLink({ item, collapsed }: { item: NavItem; collapsed: boolean }) {
  const link = (
    <NavLink
      to={item.to}
      end={item.to === '/'}
      aria-label={collapsed ? item.label : undefined}
      className={({ isActive }) =>
        `relative flex items-center gap-3 h-9 rounded-control text-body font-medium transition-colors
        ${collapsed ? 'justify-center w-10 px-0' : 'px-3'}
        ${isActive ? 'bg-surface-3 text-text-primary' : 'text-text-secondary hover:text-text-primary hover:bg-surface-4'}`
      }
    >
      {({ isActive }) => (
        <>
          {isActive && <span className={`absolute top-1.5 bottom-1.5 w-[3px] rounded-r-full bg-accent -left-3`} aria-hidden="true" />}
          <Icon name={item.icon} size={18} className={isActive ? 'text-text-primary' : 'text-text-tertiary'} />
          {!collapsed && <span className="truncate">{item.label}</span>}
        </>
      )}
    </NavLink>
  )
  return collapsed ? <Tooltip content={item.label} side="right">{link}</Tooltip> : link
}

/* ------------------------------------------------------------ breadcrumbs */

function Breadcrumbs({ pathname }: { pathname: string }) {
  const appMatch = matchPath('/apps/:appId', pathname)
  const projectMatch = matchPath('/projects/:projectId', pathname)
  const appId = appMatch?.params.appId
  const projectId = projectMatch?.params.projectId

  // Shares the detail pages' cache entries, so this adds no requests.
  const { data: app } = useQuery({ queryKey: ['app', appId], queryFn: () => api.getApp(appId!), enabled: !!appId })
  const { data: project } = useQuery({ queryKey: ['project', projectId], queryFn: () => api.getProject(projectId!), enabled: !!projectId })

  const crumbs: { label: string; to?: string }[] = []
  if (appId) {
    crumbs.push({ label: 'Apps', to: '/apps' })
    const pName = app?.projectName || app?.project
    if (pName) crumbs.push({ label: pName, to: app?.projectId ? `/projects/${app.projectId}` : undefined })
    crumbs.push({ label: app?.name || '…' })
  } else if (projectId) {
    crumbs.push({ label: 'Projects', to: '/projects' })
    crumbs.push({ label: project?.displayName || project?.name || '…' })
  } else {
    const item = allNavItems.find((i) => (i.to === '/' ? pathname === '/' : pathname.startsWith(i.to)))
    crumbs.push({ label: item?.label || 'Vesta' })
  }

  return (
    <nav aria-label="Breadcrumb" className="min-w-0">
      <ol className="flex items-center gap-1.5 text-body min-w-0">
        {crumbs.map((c, i) => {
          const last = i === crumbs.length - 1
          return (
            <li key={i} className={`flex items-center gap-1.5 min-w-0 ${!last ? 'hidden sm:flex' : ''}`}>
              {c.to && !last ? (
                <Link to={c.to} className="text-text-tertiary hover:text-text-primary transition-colors truncate">{c.label}</Link>
              ) : (
                <span className={`truncate ${last && crumbs.length > 1 ? 'text-text-primary font-medium' : 'text-text-tertiary'}`} aria-current={last ? 'page' : undefined}>{c.label}</span>
              )}
              {!last && <Icon name="chevronRight" size={14} className="text-text-quaternary" />}
            </li>
          )
        })}
      </ol>
    </nav>
  )
}
