import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Link, useLocation, useNavigate, useSearchParams } from 'react-router-dom'
import { api } from '../lib/api'
import { CreateAppForm } from '../components/CreateAppForm'
import { useUserRole } from '../lib/useRole'
import { matchApp, searchTerm } from '../lib/appSearch'
import {
  Button, DataTable, EmptyState, ErrorState, Icon, Menu, Notice, PageHeader, Pagination, Panel,
  SkeletonRows, Spinner, StatusBadge, Tooltip, type Column,
} from '../components/ui'
import { PHASE_ORDER, exactTime, isProblem, phaseMeta, timeAgo } from '../lib/status'

type SortKey = 'name' | 'restarts' | 'deployed'
const SIZES = [25, 50, 100]

/**
 * All apps the user can list, with search, filters, sort and pagination.
 *
 * GET /apps returns the full scoped result set, so sorting, filtering and paging all
 * run over every app before slicing (a match beyond page one is always found).
 * Every view setting lives in the URL so Back and shared links restore the view.
 */
export default function AppsPage() {
  const [searchParams, setSearchParams] = useSearchParams()
  const location = useLocation()
  const navigate = useNavigate()
  const role = useUserRole()

  const projectFilter = searchParams.get('project') || ''
  const envFilter = searchParams.get('environment') || ''
  const statusFilter = searchParams.get('status') || ''
  const q = searchParams.get('q') || ''
  const view = searchParams.get('view') === 'grid' ? 'grid' : 'table'
  const sortParam = searchParams.get('sort') || 'name'
  const sortDir: 'asc' | 'desc' = sortParam.startsWith('-') ? 'desc' : 'asc'
  const sortKey = (sortParam.replace(/^-/, '') as SortKey) || 'name'
  const pageSize = SIZES.includes(Number(searchParams.get('size'))) ? Number(searchParams.get('size')) : 25
  const page = Math.max(1, Number(searchParams.get('page')) || 1)

  const [showCreateApp, setShowCreateApp] = useState(false)

  // Search input is local for responsiveness; it commits to the URL after 200ms.
  const [searchDraft, setSearchDraft] = useState(q)
  useEffect(() => { setSearchDraft(q) }, [q])
  useEffect(() => {
    if (searchDraft === q) return
    const t = setTimeout(() => update({ q: searchDraft }), 200)
    return () => clearTimeout(t)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [searchDraft])

  const { data, isLoading, isError, error, refetch } = useQuery({
    queryKey: ['apps', projectFilter, ''],
    queryFn: () => api.listApps(projectFilter ? { project: projectFilter } : undefined),
  })
  const { data: projects } = useQuery({ queryKey: ['projects'], queryFn: () => api.listProjects() })
  const { data: health } = useQuery({
    queryKey: ['healthDashboard', projectFilter],
    queryFn: () => api.getHealthDashboard(projectFilter ? { projectId: projectFilter } : undefined),
    refetchInterval: 30000,
  })

  const healthById = useMemo(() => new Map<string, any>((health?.apps ?? []).map((a: any) => [a.id, a])), [health])

  const rows = useMemo(() => (data?.items ?? []).map((a: any) => {
    const h = healthById.get(a.id)
    return {
      ...a,
      phase: (h?.phase || a.status?.phase || 'Pending') as string,
      health: h,
      envs: (a.environments || []).map((e: any) => (typeof e === 'string' ? e : e.name)) as string[],
      projectLabel: (a.projectName || a.project || '') as string,
      deployedAt: Date.parse(h?.lastDeployedAt || '') || null,
    }
  }), [data?.items, healthById])

  const allEnvironments = useMemo(() => {
    const s = new Set<string>()
    rows.forEach((r: any) => r.envs.forEach((e: string) => s.add(e)))
    return Array.from(s).sort((a, b) => a.localeCompare(b))
  }, [rows])
  const presentPhases = useMemo(() => {
    const s = new Set<string>(rows.map((r: any) => r.phase))
    return [...PHASE_ORDER.filter((p) => s.has(p)), ...[...s].filter((p) => !PHASE_ORDER.includes(p))]
  }, [rows])

  // Filters combine with AND. The API ignores ?environment, so it is applied here.
  const filtered = useMemo(() => {
    const term = searchTerm(q)
    return rows.flatMap((r: any) => {
      const match = matchApp(r, term)
      return match ? [{ ...r, matchedDomain: match.domain }] : []
    }).filter((r: any) =>
      (!envFilter || r.envs.includes(envFilter)) &&
      (!statusFilter || (statusFilter === 'problems' ? isProblem(r.phase) : r.phase === statusFilter)))
  }, [rows, q, envFilter, statusFilter])

  // Stable sort with an id tie-breaker; unknown values always sort last.
  const sorted = useMemo(() => {
    const dir = sortDir === 'asc' ? 1 : -1
    const val = (r: any): number | string | null =>
      sortKey === 'restarts' ? (r.health ? r.health.restarts ?? 0 : null)
      : sortKey === 'deployed' ? r.deployedAt
      : (r.name || '').toLowerCase()
    return [...filtered].sort((a, b) => {
      const va = val(a), vb = val(b)
      if (va === null && vb !== null) return 1
      if (vb === null && va !== null) return -1
      if (va !== null && vb !== null && va !== vb) return (va < vb ? -1 : 1) * dir
      return String(a.id).localeCompare(String(b.id))
    })
  }, [filtered, sortKey, sortDir])

  const pages = Math.max(1, Math.ceil(sorted.length / pageSize))
  const safePage = Math.min(page, pages)
  const pageRows = sorted.slice((safePage - 1) * pageSize, safePage * pageSize)

  /** Writes params; any filter change resets to page one. */
  function update(patch: Record<string, string | number | null>, keepPage = false) {
    const next = new URLSearchParams(searchParams)
    for (const [k, v] of Object.entries(patch)) {
      if (v === null || v === '' || v === undefined) next.delete(k)
      else next.set(k, String(v))
    }
    if (!keepPage && !('page' in patch)) next.delete('page')
    // Changing project clears an environment that may not exist there.
    if ('project' in patch) next.delete('environment')
    setSearchParams(next, { replace: 'q' in patch })
  }

  const onSort = (key: string) => {
    const k = key as SortKey
    // Numeric/time columns start descending (largest/newest first); names start ascending.
    const nextDir = sortKey === k ? (sortDir === 'asc' ? 'desc' : 'asc') : k === 'name' ? 'asc' : 'desc'
    const value = (nextDir === 'desc' ? '-' : '') + k
    update({ sort: value === 'name' ? null : value }) // ascending name is the default
  }

  const hasActiveFilters = !!(projectFilter || envFilter || statusFilter || q)
  const clearFilters = () => {
    const next = new URLSearchParams()
    if (view === 'grid') next.set('view', 'grid')
    setSearchParams(next)
    setSearchDraft('')
  }

  // Back from detail restores scroll position for this exact view.
  const scrollKey = `vesta-apps-scroll:${location.search}`
  const restored = useRef(false)
  useLayoutEffect(() => {
    if (restored.current || isLoading) return
    restored.current = true
    const y = Number(sessionStorage.getItem(scrollKey) || 0)
    const main = document.getElementById('main')
    if (main && y) main.scrollTop = y
  }, [isLoading, scrollKey])
  useEffect(() => () => {
    const main = document.getElementById('main')
    if (main) sessionStorage.setItem(scrollKey, String(main.scrollTop))
  }, [scrollKey])

  const detailHref = (id: string) => ({ pathname: `/apps/${id}`, search: searchParams.toString() ? `?${searchParams}` : '' })
  const statusLabel = statusFilter === 'problems' ? 'Reported problems' : statusFilter ? phaseMeta(statusFilter).label : ''

  /* ------------------------------------------------------------ columns */

  const columns: Column<any>[] = [
    {
      key: 'name',
      header: 'App',
      sortable: true,
      cell: (r) => (
        <>
          <Link to={detailHref(r.id)} className="block min-w-0 max-w-[280px] text-body font-medium text-text-primary hover:underline underline-offset-4 decoration-border-strong truncate" title={r.name}>
            {r.name}
          </Link>
          <MatchedDomain domain={r.matchedDomain} />
        </>
      ),
    },
    { key: 'project', header: 'Project', className: 'hidden lg:table-cell', cell: (r) => <span className="font-mono text-tech text-text-secondary">{r.projectLabel || <Missing why="No project" />}</span> },
    {
      key: 'env',
      header: 'Environment',
      cell: (r) => r.envs.length ? (
        <div className="flex flex-wrap gap-1">{r.envs.map((e: string) => <span key={e} className="chip">{e}</span>)}</div>
      ) : <Missing why="No environments" />,
    },
    {
      key: 'status',
      header: 'Status',
      cell: (r) => (
        <div className="flex flex-col items-start gap-0.5">
          <StatusBadge phase={r.phase} />
          {r.status?.reason && isProblem(r.phase) && (
            <span className="font-mono text-[12px] text-status-failed truncate max-w-[200px]" title={r.status.message || r.status.reason}>{r.status.reason}</span>
          )}
        </div>
      ),
    },
    { key: 'ready', header: 'Ready pods', align: 'right', className: 'hidden md:table-cell', cell: (r) => <Ready health={r.health} loaded={!!health} /> },
    {
      key: 'restarts', header: 'Restarts', align: 'right', sortable: true, className: 'hidden xl:table-cell',
      cell: (r) => r.health ? <span className={r.health.restarts > 0 ? 'text-text-primary' : 'text-text-tertiary'}>{r.health.restarts ?? 0}</span> : <Missing why="Restart count unavailable" />,
    },
    {
      key: 'deployed', header: 'Last deployed', align: 'right', sortable: true, className: 'hidden lg:table-cell',
      cell: (r) => r.deployedAt ? (
        <Tooltip content={exactTime(r.deployedAt)}>
          <time tabIndex={0} dateTime={new Date(r.deployedAt).toISOString()} className="text-text-secondary whitespace-nowrap">{timeAgo(r.deployedAt)}</time>
        </Tooltip>
      ) : <Missing why="Never deployed or unknown" />,
    },
    {
      key: 'menu', header: <span className="sr-only">Actions</span>, align: 'right', className: 'w-14',
      cell: (r) => (
        <Menu
          label={`Actions for ${r.name}`}
          triggerClassName="btn-ghost w-8 h-8 px-0"
          items={[
            { label: 'Open', icon: 'arrowRight', onSelect: () => navigate(detailHref(r.id)) },
            { label: 'Logs', icon: 'logs', to: `/apps/${r.id}?tab=logs` },
            { label: 'Builds', icon: 'rocket', to: `/apps/${r.id}?tab=builds` },
            { label: 'Metrics', icon: 'activity', to: `/apps/${r.id}?tab=metrics` },
          ]}
        />
      ),
    },
  ]

  return (
    <div className="space-y-4">
      <PageHeader
        title={<>Apps <span className="text-text-tertiary font-normal tabular-nums">{isLoading ? '' : filtered.length === rows.length ? rows.length : `${filtered.length} of ${rows.length}`}</span></>}
        actions={role !== 'viewer' && (
          <Button variant="primary" icon={showCreateApp ? 'close' : 'plus'} onClick={() => setShowCreateApp((s) => !s)} aria-expanded={showCreateApp}>
            {showCreateApp ? 'Cancel' : 'Create app'}
          </Button>
        )}
      />

      {showCreateApp && <CreateAppInline onClose={() => setShowCreateApp(false)} />}

      {/* ------------------------------------------------------ toolbar */}
      <div className="flex flex-wrap items-center gap-2">
        <div className="relative w-full sm:w-auto sm:flex-1 sm:min-w-[200px] sm:max-w-sm">
          <Icon name="search" className="absolute left-3 top-1/2 -translate-y-1/2 text-text-tertiary pointer-events-none" />
          <label htmlFor="apps-search" className="sr-only">Search apps</label>
          <input
            id="apps-search"
            type="search"
            value={searchDraft}
            onChange={(e) => setSearchDraft(e.target.value)}
            placeholder="Search by name, project or domain"
            className="input-field pl-9"
          />
        </div>
        <FilterSelect label="Project" value={projectFilter} onChange={(v) => update({ project: v })}
          options={[{ value: '', label: 'All projects' }, ...(projects?.items ?? []).map((p: any) => ({ value: p.name, label: p.displayName || p.name }))]} />
        <FilterSelect label="Environment" value={envFilter} onChange={(v) => update({ environment: v })}
          options={[{ value: '', label: 'All environments' }, ...allEnvironments.map((e) => ({ value: e, label: e }))]} />
        <FilterSelect label="Status" value={statusFilter} onChange={(v) => update({ status: v })}
          options={[
            { value: '', label: 'All statuses' },
            { value: 'problems', label: 'Reported problems' },
            ...presentPhases.map((p) => ({ value: p, label: phaseMeta(p).label })),
            ...(statusFilter && statusFilter !== 'problems' && !presentPhases.includes(statusFilter) ? [{ value: statusFilter, label: phaseMeta(statusFilter).label }] : []),
          ]} />
        {hasActiveFilters && <Button variant="ghost" icon="close" onClick={clearFilters}>Clear filters</Button>}
        <div className="ml-auto flex items-center rounded-control border border-border bg-surface-2 p-0.5" role="group" aria-label="View">
          {(['table', 'grid'] as const).map((v) => (
            <button
              key={v}
              type="button"
              onClick={() => update({ view: v === 'table' ? null : v }, true)}
              aria-pressed={view === v}
              aria-label={v === 'table' ? 'Table view' : 'Grid view'}
              title={v === 'table' ? 'Table view' : 'Grid view'}
              className={`w-8 h-8 inline-flex items-center justify-center rounded-[6px] transition-colors ${view === v ? 'bg-surface-4 text-text-primary' : 'text-text-tertiary hover:text-text-primary'}`}
            >
              <Icon name={v === 'table' ? 'list' : 'grid'} />
            </button>
          ))}
        </div>
      </div>

      {/* ------------------------------------------------------ results */}
      {isError && !data ? (
        <Panel><ErrorState title="Couldn’t load apps" error={error} onRetry={() => refetch()} /></Panel>
      ) : isLoading ? (
        view === 'table' ? <Panel bodyClassName="p-0"><SkeletonRows rows={8} cols={5} /></Panel> : <Spinner label="Loading apps" />
      ) : filtered.length === 0 ? (
        <Panel>
          {rows.length === 0 && !hasActiveFilters ? (
            <EmptyState
              title="No apps yet"
              body="Create an app inside a project to deploy it."
              action={role !== 'viewer' ? <Button variant="primary" icon="plus" onClick={() => setShowCreateApp(true)}>Create app</Button> : undefined}
            />
          ) : (
            <EmptyState
              icon="search"
              title="No matching apps"
              body={<>Nothing matches{q ? <> “{q}”</> : null}{statusLabel ? <> with status {statusLabel.toLowerCase()}</> : null}{envFilter ? <> in {envFilter}</> : null}. Try a broader search or clear the filters.</>}
              action={<Button onClick={clearFilters}>Clear filters</Button>}
            />
          )}
        </Panel>
      ) : view === 'table' ? (
        <Panel bodyClassName="p-0">
          {/* Narrow screens: stacked summaries (name, environment, status, readiness). */}
          <ul className="md:hidden divide-y divide-border">
            {pageRows.map((r: any) => (
              <li key={r.id}>
                <Link to={detailHref(r.id)} className="flex items-start gap-3 px-4 py-3 min-h-[56px] hover:bg-surface-3 transition-colors">
                  <div className="min-w-0 flex-1">
                    <p className="text-body font-medium text-text-primary truncate">{r.name}</p>
                    <MatchedDomain domain={r.matchedDomain} />
                    <p className="mt-1 flex flex-wrap gap-1">{r.envs.length ? r.envs.map((e: string) => <span key={e} className="chip">{e}</span>) : <span className="text-meta text-text-tertiary">No environments</span>}</p>
                  </div>
                  <div className="flex flex-col items-end gap-1 shrink-0">
                    <StatusBadge phase={r.phase} />
                    <span className="text-meta"><Ready health={r.health} loaded={!!health} /></span>
                  </div>
                </Link>
              </li>
            ))}
          </ul>
          <div className="hidden md:block">
            <DataTable
              columns={columns}
              rows={pageRows}
              rowKey={(r) => r.id}
              sort={{ key: sortKey, dir: sortDir }}
              onSort={onSort}
              caption="Apps"
            />
          </div>
          <Pagination
            page={safePage}
            pageSize={pageSize}
            total={sorted.length}
            onPage={(p) => { update({ page: p > 1 ? p : null }); document.getElementById('main')?.scrollTo({ top: 0 }) }}
            onPageSize={(s) => update({ size: s === 25 ? null : s })}
            noun="apps"
          />
        </Panel>
      ) : (
        <>
          <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-4">
            {pageRows.map((r: any) => <AppCard key={r.id} app={r} to={detailHref(r.id)} health={health ? r.health : undefined} />)}
          </div>
          <Panel bodyClassName="p-0">
            <Pagination page={safePage} pageSize={pageSize} total={sorted.length} onPage={(p) => update({ page: p > 1 ? p : null })} onPageSize={(s) => update({ size: s === 25 ? null : s })} noun="apps" />
          </Panel>
        </>
      )}
    </div>
  )
}

/* ---------------------------------------------------------------- parts */

function FilterSelect({ label, value, onChange, options }: {
  label: string; value: string; onChange: (v: string) => void; options: { value: string; label: string }[]
}) {
  return (
    <label className="relative flex-1 min-w-[120px] sm:flex-none">
      <span className="sr-only">{label}</span>
      <select value={value} onChange={(e) => onChange(e.target.value)} className={`input-field sm:w-auto sm:min-w-[150px] sm:max-w-[200px] ${value ? 'border-accent/60' : ''}`}>
        {options.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
      </select>
    </label>
  )
}

/** Says why an app is listed when neither its name nor its project matches the search. */
function MatchedDomain({ domain }: { domain?: string }) {
  if (!domain) return null
  return <p className="font-mono text-[12px] text-text-tertiary truncate max-w-[280px]" title={domain}>{domain}</p>
}

function Missing({ why }: { why: string }) {
  return <span className="text-text-tertiary" title={why} aria-label={why}>—</span>
}

function Ready({ health, loaded }: { health?: any; loaded: boolean }) {
  if (!loaded || !health) return <Missing why="Readiness unavailable" />
  const ready = health.readyPods ?? 0
  const desired = health.totalPods ?? 0
  if (desired === 0) return <span className="text-text-tertiary whitespace-nowrap">None requested</span>
  return (
    <span className="tabular-nums whitespace-nowrap" aria-label={`${ready} of ${desired} pods ready`}>
      <span className={ready >= desired ? 'text-text-primary' : ready === 0 ? 'text-status-failed' : 'text-status-pending'}>{ready}</span>
      <span className="text-text-tertiary">/{desired}</span>
    </span>
  )
}

function AppCard({ app, to, health }: { app: any; to: any; health?: any }) {
  const image: string | undefined = app.status?.currentImage
  return (
    <Link to={to} className="card-hover p-4 flex flex-col gap-3 group">
      <div className="flex items-start justify-between gap-3">
        <div className="min-w-0">
          <h3 className="text-body font-semibold text-text-primary truncate" title={app.name}>{app.name}</h3>
          <p className="font-mono text-[12px] text-text-tertiary truncate">{app.projectLabel || '—'}</p>
          <MatchedDomain domain={app.matchedDomain} />
        </div>
        <StatusBadge phase={app.phase} />
      </div>
      {app.envs.length > 0 && (
        <div className="flex flex-wrap gap-1">{app.envs.map((e: string) => <span key={e} className="chip">{e}</span>)}</div>
      )}
      <dl className="mt-auto grid grid-cols-2 gap-3 pt-3 border-t border-border text-meta">
        <div>
          <dt className="text-text-tertiary">Ready pods</dt>
          <dd className="mt-0.5"><Ready health={health} loaded={!!health} /></dd>
        </div>
        <div>
          <dt className="text-text-tertiary">Last deployed</dt>
          <dd className="mt-0.5 text-text-secondary" title={app.deployedAt ? exactTime(app.deployedAt) : undefined}>{app.deployedAt ? timeAgo(app.deployedAt) : '—'}</dd>
        </div>
      </dl>
      {app.status?.reason && isProblem(app.phase) ? (
        <p className="font-mono text-[12px] text-status-failed truncate" title={app.status.message || app.status.reason}>{app.status.reason}</p>
      ) : image ? (
        <p className="font-mono text-[12px] text-text-tertiary truncate" title={image}>{image}</p>
      ) : null}
    </Link>
  )
}

/* ── Create App (inline on Apps page). Workflow unchanged. ── */

function CreateAppInline({ onClose }: { onClose: () => void }) {
  const [selectedProject, setSelectedProject] = useState('')

  const { data: projects } = useQuery({
    queryKey: ['projects'],
    queryFn: () => api.listProjects(),
  })

  const { data: environments } = useQuery({
    queryKey: ['environments', selectedProject],
    queryFn: () => api.listEnvironments(selectedProject),
    enabled: !!selectedProject,
  })

  const hasEnvs = (environments?.items?.length ?? 0) > 0

  return (
    <Panel title="Create app" icon="plus" className="animate-fade-in">
      <div className="space-y-4">
        <div className="max-w-sm">
          <label className="label" htmlFor="create-app-project">Project</label>
          <select
            id="create-app-project"
            value={selectedProject}
            onChange={(e) => setSelectedProject(e.target.value)}
            className="input-field"
          >
            <option value="">Select a project…</option>
            {projects?.items?.map((p: any) => (
              <option key={p.id || p.name} value={p.id || p.name}>{p.displayName || p.name}</option>
            ))}
          </select>
        </div>

        {selectedProject && environments && !hasEnvs && (
          <Notice tone="warning" title="This project has no environments">
            Add an environment to the project before creating an app.{' '}
            <Link to={`/projects/${selectedProject}`} className="link">Go to project</Link>
          </Notice>
        )}

        {selectedProject && hasEnvs && (
          <CreateAppForm
            projectId={selectedProject}
            environments={environments?.items || []}
            onClose={onClose}
          />
        )}

        {!selectedProject && (
          <div className="flex gap-2 pt-1">
            <Button variant="ghost" onClick={onClose}>Cancel</Button>
          </div>
        )}
      </div>
    </Panel>
  )
}
