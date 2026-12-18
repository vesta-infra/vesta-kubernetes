import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Link, useSearchParams } from 'react-router-dom'
import { api } from '../lib/api'
import {
  Button, DataTable, EmptyState, ErrorState, Icon, MetricTile, PageHeader, Panel,
  SegmentedBar, SkeletonRows, StatusBadge, Tooltip, type Column, type IconName, type Segment,
} from '../components/ui'
import { PHASE_ORDER, PROBLEM_PHASES, clockTime, exactTime, isProblem, phaseMeta, timeAgo } from '../lib/status'

/**
 * Fleet overview.
 *
 * Every figure comes from one of three existing endpoints, all scoped the same way:
 *   GET /apps?project=            — the app list (identity and count, same as Apps)
 *   GET /health/dashboard?projectId= — per-app phase, pods, restarts, last deploy
 *   GET /activity?projectId=      — audit events
 *
 * There is no backend "needs attention" classification, so the attention figure is
 * the confirmed problem subset (Failed, CrashLoopBackOff, Degraded) and is labelled
 * as such. Restarts are a cumulative counter with no known window: shown as a
 * reported count, with no trend.
 */
export default function DashboardPage() {
  const [searchParams, setSearchParams] = useSearchParams()
  const project = searchParams.get('project') || ''
  const scopeQS = project ? `project=${encodeURIComponent(project)}` : ''

  // Scope is part of every query key, so switching scope never shows another scope's data.
  const appsQ = useQuery({
    queryKey: project ? ['apps', project, ''] : ['apps'],
    queryFn: () => api.listApps(project ? { project } : undefined),
    refetchInterval: 30000,
  })
  const projectsQ = useQuery({ queryKey: ['projects'], queryFn: () => api.listProjects() })
  const healthQ = useQuery({
    queryKey: ['healthDashboard', project],
    queryFn: () => api.getHealthDashboard(project ? { projectId: project } : undefined),
    refetchInterval: 30000,
  })
  const activityQ = useQuery({
    queryKey: ['activity', project],
    queryFn: () => api.getActivityFeed({ limit: 8, projectId: project || undefined }),
    refetchInterval: 30000,
  })

  const appItems: any[] = appsQ.data?.items ?? []
  const healthApps: any[] = healthQ.data?.apps ?? []
  const healthById = useMemo(() => new Map(healthApps.map((a) => [a.id, a])), [healthApps])
  const hasHealth = !!healthQ.data

  // Phase per app: the health snapshot is authoritative, the app's own status is the fallback.
  const rows = useMemo(() => appItems.map((a) => {
    const h = healthById.get(a.id)
    return {
      ...a,
      phase: (h?.phase || a.status?.phase || 'Pending') as string,
      health: h,
      envs: (a.environments || []).map((e: any) => (typeof e === 'string' ? e : e.name)) as string[],
      projectLabel: (a.projectName || a.project || h?.project || '') as string,
    }
  }), [appItems, healthById])

  const total = appsQ.data?.total ?? appItems.length
  const counts = useMemo(() => {
    const c: Record<string, number> = {}
    for (const r of rows) c[r.phase] = (c[r.phase] ?? 0) + 1
    return c
  }, [rows])
  const running = counts.Running ?? 0
  const problems = PROBLEM_PHASES.reduce((s, p) => s + (counts[p] ?? 0), 0)
  const projectCount = new Set(rows.map((r) => r.projectLabel).filter(Boolean)).size

  const reporting = rows.filter((r) => r.health).length
  const partial = hasHealth && reporting < rows.length
  const readyPods = healthApps.reduce((s, a) => s + (a.readyPods ?? 0), 0)
  const desiredPods = healthApps.reduce((s, a) => s + (a.totalPods ?? 0), 0)
  const restarts = healthApps.reduce((s, a) => s + (a.restarts ?? 0), 0)

  // Known phases in display order, then any phase the operator reports that we don't know yet.
  const phaseKeys = [...PHASE_ORDER, ...Object.keys(counts).filter((k) => !PHASE_ORDER.includes(k))]
  const segments: Segment[] = phaseKeys
    .filter((p) => (counts[p] ?? 0) > 0)
    .map((p) => ({
      key: p,
      label: phaseMeta(p).label,
      value: counts[p],
      tone: phaseMeta(p).tone,
      fill: phaseMeta(p).fill,
      to: `/apps?${new URLSearchParams({ ...(project ? { project } : {}), status: p })}`,
    }))

  // Affected apps first, then most recently deployed, then name; stable on id.
  const topApps = useMemo(() => [...rows].sort((a, b) => {
    const pa = isProblem(a.phase) ? 0 : 1
    const pb = isProblem(b.phase) ? 0 : 1
    if (pa !== pb) return pa - pb
    const ta = Date.parse(a.health?.lastDeployedAt || '') || 0
    const tb = Date.parse(b.health?.lastDeployedAt || '') || 0
    if (ta !== tb) return tb - ta
    return (a.name || '').localeCompare(b.name || '') || String(a.id).localeCompare(String(b.id))
  }).slice(0, 8), [rows])

  const initialLoading = appsQ.isLoading
  const isFetching = appsQ.isFetching || healthQ.isFetching || activityQ.isFetching
  const lastSuccess = Math.max(appsQ.dataUpdatedAt || 0, healthQ.dataUpdatedAt || 0)
  const refreshFailed = (appsQ.isError && !!appsQ.data) || (healthQ.isError && !!healthQ.data)

  const refresh = () => {
    appsQ.refetch(); healthQ.refetch(); activityQ.refetch(); projectsQ.refetch()
  }

  const setProject = (value: string) => {
    const next = new URLSearchParams(searchParams)
    if (value) next.set('project', value); else next.delete('project')
    setSearchParams(next)
  }

  const projects: any[] = projectsQ.data?.items ?? []
  const scopeName = project ? (projects.find((p) => p.name === project)?.displayName || project) : 'All projects'

  /* -------------------------------------------------------------- render */

  const appColumns: Column<any>[] = [
    {
      key: 'name',
      header: 'App',
      cell: (r) => (
        <div className="min-w-0">
          <Link to={`/apps/${r.id}`} className="block text-body font-medium text-text-primary hover:underline underline-offset-4 decoration-border-strong truncate">
            {r.name}
          </Link>
          <span className="block font-mono text-[12px] text-text-tertiary truncate">{r.projectLabel || '—'}</span>
        </div>
      ),
    },
    {
      key: 'env',
      header: 'Environment',
      className: 'hidden md:table-cell',
      cell: (r) => r.envs.length ? (
        <div className="flex flex-wrap gap-1">{r.envs.slice(0, 3).map((e: string) => <span key={e} className="chip">{e}</span>)}{r.envs.length > 3 && <span className="chip">+{r.envs.length - 3}</span>}</div>
      ) : <Missing why="No environments" />,
    },
    {
      key: 'status',
      header: 'Status',
      cell: (r) => (
        <div className="flex flex-col items-start gap-0.5">
          <StatusBadge phase={r.phase} />
          {r.health?.reason && isProblem(r.phase) && (
            <span className="font-mono text-[12px] text-status-failed truncate max-w-[180px]" title={r.health.message || r.health.reason}>{r.health.reason}</span>
          )}
        </div>
      ),
    },
    {
      key: 'ready',
      header: 'Ready pods',
      align: 'right',
      className: 'hidden sm:table-cell w-28',
      cell: (r) => <ReadyCell health={r.health} loaded={hasHealth} />,
    },
    {
      key: 'logs',
      header: <span className="sr-only">Logs</span>,
      align: 'right',
      className: 'w-12 sm:w-20',
      cell: (r) => (
        <Link
          to={`/apps/${r.id}?tab=logs`}
          className="inline-flex items-center gap-1.5 h-8 px-2.5 rounded-control text-meta text-text-secondary hover:text-text-primary hover:bg-surface-4 transition-colors"
          aria-label={`Logs for ${r.name}`}
        >
          <Icon name="logs" size={14} />
          <span className="hidden sm:inline">Logs</span>
        </Link>
      ),
    },
  ]

  return (
    <div className="space-y-4">
      <PageHeader
        title="Dashboard"
        meta={
          <span className="inline-flex items-center gap-2 flex-wrap" aria-live="off">
            <span>{scopeName}</span>
            <span className="text-text-quaternary" aria-hidden="true">·</span>
            {refreshFailed ? (
              <span className="inline-flex items-center gap-1.5 text-status-pending">
                <Icon name="alert" size={14} />
                Update failed{lastSuccess ? ` · showing data from ${clockTime(lastSuccess)}` : ''}
                <button type="button" onClick={refresh} className="underline underline-offset-4 hover:text-text-primary">Retry</button>
              </span>
            ) : lastSuccess ? (
              <span title={exactTime(lastSuccess)}>Updated {clockTime(lastSuccess)}</span>
            ) : (
              <span>Loading…</span>
            )}
          </span>
        }
        actions={
          <>
            <label className="sr-only" htmlFor="dash-project">Project</label>
            <select
              id="dash-project"
              value={project}
              onChange={(e) => setProject(e.target.value)}
              className="input-field w-auto min-w-[160px] max-w-[220px]"
            >
              <option value="">All projects</option>
              {projects.map((p) => (
                <option key={p.id || p.name} value={p.name}>{p.displayName || p.name}</option>
              ))}
            </select>
            <Button icon="refresh" onClick={refresh} loading={isFetching && !initialLoading} aria-label="Refresh">
              <span className="hidden sm:inline">Refresh</span>
            </Button>
            <Link to="/health" className="btn-secondary">
              <Icon name="health" />
              <span className="hidden sm:inline">View health</span>
            </Link>
          </>
        }
      />

      {appsQ.isError && !appsQ.data ? (
        <Panel><ErrorState title="Couldn’t load apps" error={appsQ.error} onRetry={refresh} /></Panel>
      ) : !initialLoading && total === 0 ? (
        <Panel>
          <EmptyState
            title={project ? 'No apps in this project' : 'No apps yet'}
            body={project ? 'Choose another project or create an app here.' : 'Create a project, then deploy your first app from an image or a git push.'}
            action={<Link to={project ? `/apps?${scopeQS}` : '/projects'} className="btn-primary"><Icon name="plus" />{project ? 'Create app' : 'Create a project'}</Link>}
          />
        </Panel>
      ) : (
        <>
          {/* ------------------------------------------------ summary */}
          <div className="grid grid-cols-2 lg:grid-cols-4 gap-3 sm:gap-4">
            <MetricTile
              label="Reported problems"
              icon="alert"
              loading={initialLoading}
              value={problems}
              tone={problems > 0 ? 'danger' : 'neutral'}
              support={problems > 0
                ? `${problems} app${problems === 1 ? '' : 's'} failed, crash-looping or degraded`
                : partial ? 'None reported · partial coverage' : 'No apps report a problem'}
              to={`/apps?${new URLSearchParams({ ...(project ? { project } : {}), status: 'problems' })}`}
              title="Apps in Failed, CrashLoopBackOff or Degraded"
            />
            <MetricTile
              label="Pods ready"
              icon="pods"
              loading={healthQ.isLoading}
              value={!hasHealth ? '—' : desiredPods === 0 ? '0' : <>{readyPods}<span className="text-text-tertiary font-normal"> / {desiredPods}</span></>}
              tone={hasHealth && desiredPods > 0 && readyPods < desiredPods ? 'warning' : 'neutral'}
              support={!hasHealth ? 'Unavailable' : desiredPods === 0 ? 'No pods requested' : partial ? `Ready / desired · ${reporting} of ${rows.length} apps reporting` : 'Ready / desired'}
              to={`/health${scopeQS ? `?${scopeQS}` : ''}`}
            />
            <MetricTile
              label="Running apps"
              icon="apps"
              loading={initialLoading}
              value={<>{running}<span className="text-text-tertiary font-normal"> / {total}</span></>}
              support={`${projectCount} project${projectCount === 1 ? '' : 's'}`}
              to={`/apps?${new URLSearchParams({ ...(project ? { project } : {}), status: 'Running' })}`}
            />
            <MetricTile
              label="Restarts"
              icon="restart"
              loading={healthQ.isLoading}
              value={hasHealth ? restarts : '—'}
              support={hasHealth ? 'Reported count · all containers' : 'Unavailable'}
              to={`/health${scopeQS ? `?${scopeQS}` : ''}`}
              title="Cumulative container restart counter as reported by Kubernetes. No time window is known."
            />
          </div>

          {/* ------------------------------------------------ states */}
          <Panel compact bodyClassName="px-4 pt-3 pb-2">
            <div className="flex items-baseline justify-between gap-3 mb-3">
              <h2 className="text-body font-semibold text-text-primary">App states</h2>
              <span className="text-meta text-text-tertiary tabular-nums">
                {initialLoading ? '' : `${total} app${total === 1 ? '' : 's'}${partial ? ` · health reported for ${reporting}` : ''}`}
              </span>
            </div>
            {initialLoading ? (
              <div className="space-y-3 pb-2"><span className="skeleton block h-1.5 w-full" /><span className="skeleton block h-4 w-72" /></div>
            ) : (
              <SegmentedBar
                segments={segments}
                total={total}
                ariaLabel={`App states: ${segments.map((s) => `${s.value} ${s.label}`).join(', ')}`}
              />
            )}
          </Panel>

          {/* ------------------------------------------------ lower */}
          <div className="grid grid-cols-1 xl:grid-cols-3 gap-4 items-start">
            <Panel
              className="xl:col-span-2"
              title="Applications"
              icon="apps"
              meta={!initialLoading && total > topApps.length ? `${topApps.length} of ${total}` : undefined}
              actions={
                <Link to={`/apps${scopeQS ? `?${scopeQS}` : ''}`} className="btn-ghost btn-sm">
                  View all <Icon name="arrowRight" size={14} />
                </Link>
              }
              bodyClassName="p-0"
            >
              {initialLoading ? <SkeletonRows rows={6} cols={4} /> : (
                <DataTable columns={appColumns} rows={topApps} rowKey={(r) => r.id} caption="Applications, problems first" />
              )}
            </Panel>

            <Panel title="Recent activity" icon="activity" bodyClassName="p-0">
              {activityQ.isLoading ? <SkeletonRows rows={6} cols={2} /> : activityQ.isError && !activityQ.data ? (
                <ErrorState title="Couldn’t load activity" error={activityQ.error} onRetry={() => activityQ.refetch()} />
              ) : !activityQ.data?.items?.length ? (
                <EmptyState icon="activity" title="No recent activity" body="Deploys, scales and rollbacks appear here." />
              ) : (
                <ol className="divide-y divide-border">
                  {activityQ.data.items.slice(0, 8).map((entry: any) => <ActivityEntry key={entry.id} entry={entry} />)}
                </ol>
              )}
            </Panel>
          </div>
        </>
      )}
    </div>
  )
}

/* ---------------------------------------------------------------- cells */

function Missing({ why }: { why: string }) {
  return <span className="text-text-tertiary" title={why} aria-label={why}>—</span>
}

function ReadyCell({ health, loaded }: { health?: any; loaded: boolean }) {
  if (!loaded || !health) return <Missing why="Readiness unavailable" />
  const ready = health.readyPods ?? 0
  const desired = health.totalPods ?? 0
  if (desired === 0) return <span className="text-meta text-text-tertiary">None requested</span>
  const full = ready >= desired
  return (
    <span className="tabular-nums whitespace-nowrap" aria-label={`${ready} of ${desired} pods ready`}>
      <span className={full ? 'text-text-primary' : ready === 0 ? 'text-status-failed' : 'text-status-pending'}>{ready}</span>
      <span className="text-text-tertiary">/{desired}</span>
    </span>
  )
}

/* ---------------------------------------------------------------- activity */

const ACTION_ICON: Record<string, IconName> = {
  created: 'plus', updated: 'pencil', deleted: 'trash', deployed: 'rocket', redeployed: 'rocket',
  rolled_back: 'undo', restarted: 'restart', scaled: 'scale', cloned: 'copy', stopped: 'stop',
  started: 'play', slept: 'moon', woken: 'sun',
}

function ActivityEntry({ entry }: { entry: any }) {
  const [group, verbRaw] = String(entry.action || 'unknown').split('.')
  const words = (verbRaw || group || '').replace(/_/g, ' ')
  const verb = words.charAt(0).toUpperCase() + words.slice(1)
  const icon = ACTION_ICON[verbRaw] ?? (group === 'secret' ? 'key' : 'activity')
  const destructive = verbRaw === 'deleted'
  return (
    <li className="flex gap-3 px-4 py-3">
      <span className={`mt-0.5 w-7 h-7 rounded-control border border-border bg-surface-3 flex items-center justify-center shrink-0 ${destructive ? 'text-status-failed' : 'text-text-secondary'}`}>
        <Icon name={icon} size={14} />
      </span>
      <div className="min-w-0 flex-1">
        <div className="flex items-start justify-between gap-3">
          <p className="text-body text-text-primary min-w-0">
            <span>{verb}</span>{' '}
            {entry.resourceName && <span className="font-medium break-words">{entry.resourceName}</span>}
          </p>
          {entry.createdAt && (
            <Tooltip content={exactTime(entry.createdAt)}>
              <time tabIndex={0} dateTime={entry.createdAt} className="shrink-0 text-meta text-text-tertiary whitespace-nowrap rounded focus-visible:text-text-primary">
                {timeAgo(entry.createdAt)}
              </time>
            </Tooltip>
          )}
        </div>
        <p className="mt-0.5 flex items-center gap-1.5 flex-wrap text-meta text-text-tertiary">
          <span className="capitalize">{group}</span>
          {entry.username && <><span aria-hidden="true">·</span><span>{entry.username}</span></>}
          {entry.environment && <span className="chip">{entry.environment}</span>}
        </p>
      </div>
    </li>
  )
}
