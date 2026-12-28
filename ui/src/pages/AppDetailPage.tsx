import { useState, useRef, useEffect, useMemo, useCallback } from 'react'
import { useParams, Link, useNavigate, useLocation, useSearchParams } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { XAxis, YAxis, Tooltip, ResponsiveContainer, Area, AreaChart } from 'recharts'
import MiddlewareAttachSection from '../components/MiddlewareAttachSection'
import { api } from '../lib/api'
import { useUserRole, useIsProjectOwner } from '../lib/useRole'
import { parseEnvContent, secretKeyError, truncateSecretKey } from '../lib/secretKeys'
import CopyEnvButton from '../components/CopyEnvButton'
import RevealableInput from '../components/RevealableInput'
import AppDiagnostics from '../components/AppDiagnostics'
import CertificateStatus from '../components/CertificateStatus'
import { ImageRepositoryInput, ImageTagInput } from '../components/RegistryPicker'
import { BranchPicker } from '../components/BranchPicker'
import { PodLogs, PodTerminal, type PodSource } from '../components/PodViewers'
import { DeployDrawer } from '../components/DeployDrawer'
import { ConfigSourceNote } from '../components/ConfigSourcesSection'
import {
  Button, CopyButton, Dialog, EmptyState, Field, Icon, Menu, Notice, PageHeader, Panel, Spinner, StatusBadge,
  TechValue, type MenuItem,
} from '../components/ui'
import { exactTime, imageTag, timeAgo } from '../lib/status'
import { CLUSTER_ISSUER_ANNOTATION, environmentToSave, type EnvironmentForm } from '../lib/appEnvironments'

const TAB_LABELS: Record<string, string> = {
  overview: 'Overview', builds: 'Builds', secrets: 'Secrets', cronjobs: 'CronJobs', logs: 'Logs',
  terminal: 'Terminal', metrics: 'Metrics', files: 'Files', schedule: 'Schedule',
}

// The domain → port-name map in force for an environment: its own, else the app-level one.
// The operator never merges the two -- an environment map replaces the app's -- so neither
// does this.
function effectiveDomainPorts(envIngress: any, appIngress: any): Record<string, string> {
  return envIngress?.domainPorts ?? appIngress?.domainPorts ?? {}
}

// Case-insensitive lookup, matching how the operator compares hosts.
function domainPortFor(map: Record<string, string>, domain: string): string {
  const d = domain.trim().toLowerCase()
  for (const [k, v] of Object.entries(map)) {
    if (k.trim().toLowerCase() === d) return v
  }
  return ''
}

// What the Configuration card shows under "Certificate". A lock icon that says only
// "Enabled" hides the thing an operator actually needs when a certificate fails to issue:
// which issuer was asked for.
function certificateSourceLabel(ingress: any): string {
  if (ingress?.tlsMode === 'custom-annotations') return 'Managed by annotations'
  if (ingress?.tlsSecretName) return ingress.tlsSecretName
  if (ingress?.tlsMode === 'manual') return 'Manual (no secret set)'
  if (ingress?.clusterIssuer) return ingress.clusterIssuer
  const legacy = ingress?.annotations?.[CLUSTER_ISSUER_ANNOTATION]
  if (legacy) return `${legacy} (from annotation)`
  return 'Instance default'
}

export default function AppDetailPage() {
  const { appId } = useParams<{ appId: string }>()
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const location = useLocation()
  const appsPath = `/apps${location.search}`

  const { data: app, isLoading } = useQuery({
    queryKey: ['app', appId],
    queryFn: () => api.getApp(appId!),
    enabled: !!appId,
    // Sleeping, waking, stopping and starting take a moment to show. Without this the page
    // keeps saying what the app was before the button was pressed.
    refetchInterval: (query) => {
      const phase = query.state.data?.status?.phase
      const wantsRest = ['sleeping', 'stopped'].includes(query.state.data?.spec?.desiredState)
      const resting = phase === 'Sleeping' || phase === 'Stopped'
      if (phase && (wantsRest !== resting || phase === 'Deploying')) return 3000
      // Something is wrong or not up yet. Keep looking, or the page still says so after the
      // app has recovered.
      return phase === 'Running' || resting ? false : 10000
    },
  })

  const { data: deployments } = useQuery({
    queryKey: ['deployments', appId],
    queryFn: () => api.listDeployments(appId!),
    enabled: !!appId,
  })


  // The credential the tag picker lists through. Taken from the app's own pull secrets
  // rather than inferred from the image's host, which would mean a second copy of the host
  // normalisation rule living in TypeScript.
  const appPullSecret: string | undefined =
    app?.spec?.image?.imagePullSecrets?.[0]?.name
  const [deployOpen, setDeployOpen] = useState(false)
  const deployBtnRef = useRef<HTMLButtonElement>(null)
  const [confirmStop, setConfirmStop] = useState(false)
  const [confirmSleep, setConfirmSleep] = useState(false)
  const [confirmRestart, setConfirmRestart] = useState(false)
  const [confirmDelete, setConfirmDelete] = useState(false)
  const [deleteText, setDeleteText] = useState('')
  const [secretEnv, setSecretEnv] = useState('')
  const [editing, setEditing] = useState(false)
  const [searchParams, setSearchParams] = useSearchParams()
  const validTabs = ['overview', 'builds', 'secrets', 'logs', 'terminal', 'metrics', 'cronjobs', 'files', 'schedule'] as const
  type TabType = typeof validTabs[number]
  const tabParam = searchParams.get('tab') as TabType | null
  const activeTab: TabType = tabParam && validTabs.includes(tabParam) ? tabParam : 'overview'
  const setActiveTab = useCallback((tab: TabType) => {
    setSearchParams(prev => { prev.set('tab', tab); return prev }, { replace: true })
  }, [setSearchParams])
  const envParam = searchParams.get('env') || ''
  const selectedEnv = envParam
  const setSelectedEnv = useCallback((env: string) => {
    setSearchParams(prev => { prev.set('env', env); return prev }, { replace: true })
  }, [setSearchParams])
  const [showCloneModal, setShowCloneModal] = useState(false)
  const [historyEnvFilter, setHistoryEnvFilter] = useState('')
  const role = useUserRole()

  const projectId = app?.project || app?.spec?.project
  const rawEnvs = app?.environments || app?.spec?.environments || []
  const appEnvironments: string[] = rawEnvs.map((e: any) => typeof e === 'string' ? e : e.name)

  // Default selectors to first environment
  useEffect(() => {
    if (appEnvironments.length > 0) {
      if (!secretEnv) setSecretEnv(appEnvironments[0])
      if (!selectedEnv) setSelectedEnv(appEnvironments[0])
    }
  }, [appEnvironments.join(',')])

  const { data: projectEnvs } = useQuery({
    queryKey: ['environments', projectId],
    queryFn: () => api.listEnvironments(projectId),
    enabled: !!projectId,
  })

  const availableEnvs = (projectEnvs?.items || [])
    .map((e: any) => e.name)
    .filter((name: string) => !appEnvironments.includes(name))

  // Shares the dashboard's unscoped health snapshot (ready pods, restarts); no extra per-app call.
  const { data: healthAll } = useQuery({
    queryKey: ['healthDashboard', ''],
    queryFn: () => api.getHealthDashboard(),
    refetchInterval: 30000,
  })

  const restartMutation = useMutation({
    mutationFn: async (env: string) => {
      const result = await api.restart(appId!, env)
      await queryClient.invalidateQueries({ queryKey: ['app', appId] })
      return result
    },
  })

  const rollbackMutation = useMutation({
    mutationFn: async ({ version, environment }: { version: number; environment: string }) => {
      const result = await api.rollback(appId!, version, environment)
      await queryClient.invalidateQueries({ queryKey: ['app', appId] })
      await queryClient.invalidateQueries({ queryKey: ['deployments', appId] })
      return result
    },
  })

  const deleteMutation = useMutation({
    mutationFn: () => api.deleteApp(appId!),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['apps'] })
      navigate(appsPath)
    },
  })

  const cloneMutation = useMutation({
    mutationFn: (data: { name: string; project?: string }) => api.cloneApp(appId!, data),
    onSuccess: (res) => {
      setShowCloneModal(false)
      queryClient.invalidateQueries({ queryKey: ['apps'] })
      if (res?.id) navigate(`/apps/${res.id}`)
    },
  })

  const wakeMutation = useMutation({
    mutationFn: () => api.wakeApp(appId!),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['app', appId] }),
  })

  const sleepMutation = useMutation({
    mutationFn: () => api.sleepApp(appId!),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['app', appId] }),
  })

  const stopMutation = useMutation({
    mutationFn: () => api.stopApp(appId!),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['app', appId] }),
  })

  const startMutation = useMutation({
    mutationFn: () => api.startApp(appId!),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['app', appId] }),
  })

  const addEnvMutation = useMutation({
    mutationFn: (envName: string) => {
      const currentEnvs = rawEnvs.map((e: any) => typeof e === 'string' ? { name: e } : e)
      return api.updateApp(appId!, { environments: [...currentEnvs, { name: envName }] })
    },
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['app', appId] }),
  })

  const removeEnvMutation = useMutation({
    mutationFn: (envName: string) => {
      const currentEnvs = rawEnvs
        .map((e: any) => typeof e === 'string' ? { name: e } : e)
        .filter((e: any) => e.name !== envName)
      return api.updateApp(appId!, { environments: currentEnvs })
    },
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['app', appId] }),
  })

  if (isLoading) return <Spinner label="Loading app" />

  if (!app) {
    return (
      <Panel>
        <EmptyState
          title="App not found"
          body="It may have been deleted, or you may not have access to it."
          action={<Link to={appsPath} className="btn-secondary"><Icon name="chevronLeft" />Back to apps</Link>}
        />
      </Panel>
    )
  }

  const phase = app.status?.phase || 'Pending'
  const canMutate = role !== 'viewer'
  const projectLabel: string = app.projectName || app.project || app.spec?.project || ''
  const healthEntry = (healthAll?.apps ?? []).find((a: any) => a.id === appId)
  const tabsForRole: TabType[] = ['overview', 'builds', ...(canMutate ? ['secrets', 'cronjobs', 'logs', 'terminal'] as TabType[] : ['logs'] as TabType[]), 'metrics', 'files', 'schedule']
  // On narrow screens the less-used tabs move into a labelled More menu.
  const MOBILE_TABS: TabType[] = ['overview', 'logs', 'builds', 'metrics']
  const overflowTabs = tabsForRole.filter((t) => !MOBILE_TABS.includes(t))

  const menuItems: MenuItem[] = canMutate ? [
    { label: editing ? 'Close editor' : 'Edit', icon: 'pencil', onSelect: () => setEditing((v) => !v) },
    { label: 'Clone', icon: 'copy', onSelect: () => setShowCloneModal(true) },
    { type: 'divider' },
    ...(phase === 'Running' ? [{ label: 'Stop…', icon: 'stop' as const, danger: true, onSelect: () => setConfirmStop(true) }] : []),
    { label: 'Delete…', icon: 'trash', danger: true, onSelect: () => { setDeleteText(''); setConfirmDelete(true) } },
  ] : [
    { label: 'Logs', icon: 'logs', onSelect: () => setActiveTab('logs') },
  ]

  return (
    <div className="space-y-5">
      <PageHeader
        title={<><span className="truncate max-w-full">{app.name}</span><StatusBadge phase={phase} /></>}
        meta={
          <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
            {app.projectId ? (
              <Link to={`/projects/${app.projectId}`} className="font-mono text-tech text-text-secondary hover:text-text-primary">{projectLabel || app.projectId}</Link>
            ) : projectLabel ? (
              <span className="font-mono text-tech text-text-secondary">{projectLabel}</span>
            ) : null}
            {appEnvironments.length > 0 && (
              <label className="inline-flex items-center gap-2">
                <span className="text-meta text-text-tertiary">Environment</span>
                <select
                  value={selectedEnv}
                  onChange={(e) => setSelectedEnv(e.target.value)}
                  className="input-field h-8 w-auto min-w-[140px] text-meta"
                  aria-label="Environment"
                >
                  {appEnvironments.map((env) => <option key={env} value={env}>{env}</option>)}
                </select>
              </label>
            )}
            {app.status?.reason && (
              <span className="font-mono text-[12px] text-status-failed" title={app.status.message || app.status.reason}>{app.status.reason}</span>
            )}
          </span>
        }
        actions={
          <>
            {/* Not tied to spec.sleep.enabled: the API sets that itself. */}
            {canMutate && phase === 'Running' && (
              <Button icon="moon" onClick={() => setConfirmSleep(true)}>Sleep</Button>
            )}
            {canMutate && phase === 'Sleeping' && (
              <Button icon="sun" onClick={() => wakeMutation.mutate()} loading={wakeMutation.isPending}>
                {wakeMutation.isPending ? 'Waking…' : 'Wake up'}
              </Button>
            )}
            {canMutate && phase === 'Stopped' && (
              <Button icon="play" onClick={() => startMutation.mutate()} loading={startMutation.isPending}>
                {startMutation.isPending ? 'Starting…' : 'Start'}
              </Button>
            )}
            {/* Offered while failing too: that is when it is reached for. */}
            {canMutate && selectedEnv && phase !== 'Sleeping' && phase !== 'Stopped' && (
              <Button icon="restart" onClick={() => { restartMutation.reset(); setConfirmRestart(true) }}>Restart</Button>
            )}
            {canMutate && appEnvironments.length > 0 && (
              <Button ref={deployBtnRef} variant="primary" icon="rocket" onClick={() => setDeployOpen(true)}>Deploy</Button>
            )}
            <Menu label="More actions" items={menuItems} />
          </>
        }
      />

      {projectId && <ConfigSourceNote projectId={projectId} appName={app.name} />}

      {canMutate && phase === 'Stopped' && (
        <Notice tone="info" title="This app is stopped">
          Add the secrets, volumes and addons it needs, then press Start. Deploying sets the image but does not start it.
        </Notice>
      )}

      {(stopMutation.isError || deleteMutation.isError || wakeMutation.isError || startMutation.isError || sleepMutation.isError || restartMutation.isError || rollbackMutation.isError) && (
        <Notice tone="danger" title="That action failed">
          {((stopMutation.error || deleteMutation.error || wakeMutation.error || startMutation.error || sleepMutation.error || restartMutation.error || rollbackMutation.error) as Error)?.message}
        </Notice>
      )}

      {restartMutation.isSuccess && (
        <Notice tone="info" title={`Restarting ${app.name} in ${restartMutation.variables}`}>
          {app.spec?.runtime?.volumes?.length > 0
            ? 'The old pods stop before the new ones start, because this app has a volume.'
            : 'New pods start before the old ones stop.'}
        </Notice>
      )}

      {showCloneModal && (
        <CloneAppModal
          appName={app.name}
          isPending={cloneMutation.isPending}
          error={cloneMutation.error}
          onClone={(data) => cloneMutation.mutate(data)}
          onClose={() => setShowCloneModal(false)}
        />
      )}

      <Dialog
        open={confirmSleep}
        onClose={() => setConfirmSleep(false)}
        title={`Put ${app.name} to sleep?`}
        size="sm"
        footer={
          <>
            <Button variant="ghost" onClick={() => setConfirmSleep(false)}>Cancel</Button>
            <Button variant="primary" icon="moon" loading={sleepMutation.isPending} onClick={() => sleepMutation.mutate(undefined, { onSettled: () => setConfirmSleep(false) })}>Put to sleep</Button>
          </>
        }
      >
        <div className="space-y-3 text-body text-text-secondary">
          <p>This scales <span className="text-text-primary font-medium">{app.name}</span> to zero in <span className="text-text-primary font-medium">every environment</span>:</p>
          <div className="flex flex-wrap gap-1">{appEnvironments.map((e) => <span key={e} className="chip">{e}</span>)}</div>
          <p className="text-meta text-text-tertiary">
            {app.spec?.sleep?.wakeOnTraffic
              ? 'It is set to wake on the next request to its domain. You can also wake it from this page.'
              : 'It stays down until you wake it from this page. To have visitors wake it, turn on “Wake on the next request” under Edit, Scale to zero.'}
          </p>
        </div>
      </Dialog>

      <Dialog
        open={confirmRestart}
        onClose={() => setConfirmRestart(false)}
        title={`Restart ${app.name}?`}
        size="sm"
        footer={
          <>
            <Button variant="ghost" onClick={() => setConfirmRestart(false)}>Cancel</Button>
            <Button variant="primary" icon="restart" loading={restartMutation.isPending} onClick={() => restartMutation.mutate(selectedEnv, { onSettled: () => setConfirmRestart(false) })}>Restart</Button>
          </>
        }
      >
        <div className="space-y-3 text-body text-text-secondary">
          <p>This replaces the pods of <span className="text-text-primary font-medium">{app.name}</span> in <span className="chip">{selectedEnv}</span> with new ones, on the same image and settings.</p>
          {app.spec?.runtime?.volumes?.length > 0 && (
            <Notice tone="warning" title="It will be down for a moment">
              This app has a volume, so its old pods stop before the new ones start.
            </Notice>
          )}
          {appEnvironments.length > 1 && <p className="text-meta text-text-tertiary">Other environments are not touched. Choose one with the Environment menu at the top.</p>}
        </div>
      </Dialog>

      <Dialog
        open={confirmStop}
        onClose={() => setConfirmStop(false)}
        title={`Stop ${app.name}?`}
        size="sm"
        footer={
          <>
            <Button variant="ghost" onClick={() => setConfirmStop(false)}>Cancel</Button>
            <Button variant="danger" icon="stop" loading={stopMutation.isPending} onClick={() => stopMutation.mutate(undefined, { onSettled: () => setConfirmStop(false) })}>Stop app</Button>
          </>
        }
      >
        <div className="space-y-3 text-body text-text-secondary">
          <p>This scales <span className="text-text-primary font-medium">{app.name}</span> to zero in <span className="text-text-primary font-medium">every environment</span>:</p>
          <div className="flex flex-wrap gap-1">{appEnvironments.map((e) => <span key={e} className="chip">{e}</span>)}</div>
          <p className="text-meta text-text-tertiary">Configuration is kept. Start the app again from this page.</p>
        </div>
      </Dialog>

      <Dialog
        open={confirmDelete}
        onClose={() => setConfirmDelete(false)}
        title={`Delete ${app.name}?`}
        footer={
          <>
            <Button variant="ghost" onClick={() => setConfirmDelete(false)}>Cancel</Button>
            <Button variant="danger" icon="trash" loading={deleteMutation.isPending} disabled={deleteText !== app.name} onClick={() => deleteMutation.mutate()}>Delete app</Button>
          </>
        }
      >
        <div className="space-y-4 text-body text-text-secondary">
          <Notice tone="danger" title="This cannot be undone">
            Deletes the app and its workloads in every environment
            {appEnvironments.length > 0 && <> ({appEnvironments.join(', ')})</>}{projectLabel && <> of project <span className="font-mono">{projectLabel}</span></>}.
          </Notice>
          <Field label={<>Type <span className="font-mono text-text-primary">{app.name}</span> to confirm</>} htmlFor="delete-confirm">
            <input id="delete-confirm" value={deleteText} onChange={(e) => setDeleteText(e.target.value)} className="input-field font-mono" autoComplete="off" spellCheck={false} data-autofocus />
          </Field>
        </div>
      </Dialog>

      <DeployDrawer
        open={deployOpen}
        onClose={() => { setDeployOpen(false); requestAnimationFrame(() => deployBtnRef.current?.focus()) }}
        app={app}
        appId={appId!}
        projectLabel={projectLabel}
        environments={appEnvironments}
        envConfigs={projectEnvs?.items || []}
        initialEnv={selectedEnv}
        pullSecret={appPullSecret}
      />

      {editing && (
        <EditAppForm appId={appId!} app={app} onClose={() => setEditing(false)} />
      )}

      <div className="flex items-center border-b border-border" role="tablist" aria-label="App sections">
        <div className="flex min-w-0 overflow-x-auto scrollbar-none">
          {tabsForRole.map((tab) => {
            const active = activeTab === tab
            return (
              <button
                key={tab}
                role="tab"
                aria-selected={active}
                onClick={() => setActiveTab(tab)}
                className={`relative shrink-0 whitespace-nowrap h-11 px-3 text-body font-medium transition-colors
 ${!MOBILE_TABS.includes(tab) && !active ? 'hidden md:block' : ''}
 ${active ? 'text-text-primary' : 'text-text-tertiary hover:text-text-primary'}`}
              >
                {TAB_LABELS[tab]}
                {active && <span className="absolute left-3 right-3 -bottom-px h-0.5 bg-accent rounded-full" aria-hidden="true" />}
              </button>
            )
          })}
        </div>
        {overflowTabs.length > 0 && (
          <div className="md:hidden ml-auto pl-2">
            <Menu
              label="More sections"
              triggerClassName="btn-ghost btn-sm"
              trigger={<>More<Icon name="chevronDown" size={14} /></>}
              items={overflowTabs.map((t) => ({ label: TAB_LABELS[t], onSelect: () => setActiveTab(t), hint: activeTab === t ? 'Current' : undefined }))}
            />
          </div>
        )}
      </div>

      {activeTab === 'overview' && (
        <div className="space-y-4">
          {/* ---------------------------------------------------- summary strip */}
          <section className="panel grid grid-cols-2 md:grid-cols-3 xl:grid-cols-6 divide-border [&>*]:border-border" aria-label="Current state">
            <SummaryCell label="Current image" className="col-span-2 md:col-span-3 xl:col-span-2 border-b xl:border-b-0 xl:border-r">
              {app.status?.currentImage ? (
                <ImageRef value={app.status.currentImage} />
              ) : <span className="text-text-tertiary">Not deployed</span>}
            </SummaryCell>
            <SummaryCell label="Last deployed" className="border-r border-b md:border-b xl:border-b-0">
              {app.status?.lastDeployedAt || healthEntry?.lastDeployedAt ? (
                <span title={exactTime(app.status?.lastDeployedAt || healthEntry?.lastDeployedAt)}>{timeAgo(app.status?.lastDeployedAt || healthEntry?.lastDeployedAt)}</span>
              ) : <span className="text-text-tertiary">—</span>}
            </SummaryCell>
            <SummaryCell label="Ready / desired pods" className="border-b md:border-r xl:border-b-0">
              {healthEntry ? (
                healthEntry.totalPods === 0 ? <span className="text-text-tertiary">No pods requested</span> : (
                  <span className="tabular-nums">
                    <span className={healthEntry.readyPods >= healthEntry.totalPods ? '' : healthEntry.readyPods === 0 ? 'text-status-failed' : 'text-status-pending'}>{healthEntry.readyPods}</span>
                    <span className="text-text-tertiary"> / {healthEntry.totalPods}</span>
                  </span>
                )
              ) : <span className="text-text-tertiary">Unavailable</span>}
            </SummaryCell>
            <SummaryCell label="Restarts" className="border-r md:border-b-0 xl:border-r" title="Cumulative container restart counter. No time window is known.">
              {healthEntry ? <span className="tabular-nums">{healthEntry.restarts ?? 0}</span> : <span className="text-text-tertiary">—</span>}
            </SummaryCell>
            <SummaryCell label="Service URL" className="md:col-span-2 xl:col-span-1">
              {app.status?.url ? (
                <a href={app.status.url} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 min-w-0 max-w-full font-mono text-tech text-text-primary hover:underline underline-offset-4 decoration-border-strong">
                  <span className="truncate">{app.status.url.replace(/^https?:\/\//, '')}</span>
                  <Icon name="externalLink" size={12} className="text-text-tertiary" />
                </a>
              ) : <span className="text-text-tertiary" title="No public URL is reported. This alone does not mean the service is internal.">None reported</span>}
            </SummaryCell>
          </section>

          <div className="grid grid-cols-1 lg:grid-cols-3 gap-4 items-start">
          <div className="lg:col-span-2 space-y-4 min-w-0">
            <AppDiagnostics appId={appId!} phase={phase} />

            {/* Domains */}
            {rawEnvs.some((e: any) => {
              const env = typeof e === 'string' ? { name: e } : e
              return env.ingress?.domains?.length > 0 || env.ingress?.domain || env.ingress?.redirectDomains?.length > 0
            }) && (
              <Panel title="Domains" icon="globe" bodyClassName="divide-y divide-border">
                {rawEnvs.map((e: any) => {
                  const env = typeof e === 'string' ? { name: e } : e
                  const envDomains = env.ingress?.domains || (env.ingress?.domain ? [env.ingress.domain] : [])
                  const redirectDomains = env.ingress?.redirectDomains || []
                  if (envDomains.length === 0 && redirectDomains.length === 0) return null
                  const tlsEnabled = env.ingress?.tls ?? app.spec?.ingress?.tls
                  const scheme = tlsEnabled ? 'https' : 'http'
                  const targetDomain = env.ingress?.redirectTarget || envDomains[0] || ''
                  return (
                    <div key={env.name} className="px-5 py-4">
                      <div className="mb-2.5">
                        <span className="chip">{env.name}</span>
                      </div>
                      {envDomains.length > 0 && (
                        <div className="flex flex-wrap gap-1.5">
                          {envDomains.map((d: string) => {
                            const port = domainPortFor(effectiveDomainPorts(env.ingress, app.spec?.ingress), d)
                            return (
                              <a
                                key={d}
                                href={`${scheme}://${d}`}
                                target="_blank"
                                rel="noopener noreferrer"
                                className="inline-flex items-center gap-1.5 h-7 px-2.5 bg-surface-3 border border-border rounded-badge font-mono text-[12px] text-text-primary hover:border-border-hover hover:bg-surface-4 transition-colors"
                              >
                                {d}
                                {port && <span className="text-text-tertiary" title="Routed to this service port instead of the default">→ {port}</span>}
                                <Icon name="externalLink" size={12} className="text-text-tertiary" />
                              </a>
                            )
                          })}
                        </div>
                      )}
                      {redirectDomains.length > 0 && (
                        <div className="flex flex-wrap gap-1.5 mt-1.5">
                          {redirectDomains.map((d: string) => (
                            <a
                              key={d}
                              href={`${scheme}://${d}`}
                              target="_blank"
                              rel="noopener noreferrer"
                              className="inline-flex items-center gap-1.5 h-7 px-2.5 border border-border rounded-badge font-mono text-[12px] text-text-secondary hover:border-border-hover transition-colors"
                            >
                              {d} <span className="text-text-tertiary">→</span> <span className="text-text-primary">{targetDomain}</span>
                            </a>
                          ))}
                        </div>
                      )}
                      {tlsEnabled && <div className="mt-2.5"><CertificateStatus appId={appId!} environment={env.name} /></div>}
                    </div>
                  )
                })}
              </Panel>
            )}

            {appEnvironments.length > 0 && (
              <Panel title="Service discovery" icon="server" meta="In-cluster addresses" bodyClassName="divide-y divide-border">
                {appEnvironments.map((env: string) => {
                  const namespace = `${projectId}-${env}`
                  const svcName = app.name || appId
                  // Callers reach the Service on its `port`, never the container's
                  // targetPort: multi-port apps expose spec.service.ports (which an
                  // environment may override), and legacy single-port apps are always
                  // published on 80 regardless of runtime.port.
                  const envCfg = rawEnvs.find((e: any) => typeof e !== 'string' && e.name === env)
                  const specPorts: any[] = envCfg?.service?.ports?.length
                    ? envCfg.service.ports
                    : (app.spec?.service?.ports || [])
                  const svcPorts: { name?: string; port: number }[] = specPorts.length > 0
                    ? specPorts
                        .filter((p: any) => p.port > 0)
                        .filter((p: any, i: number, arr: any[]) => arr.findIndex((o: any) => o.port === p.port) === i)
                        .map((p: any) => ({ name: p.name, port: p.port }))
                    : app.spec?.runtime?.port ? [{ port: 80 }] : []
                  const dnsRows = svcPorts.length > 0
                    ? svcPorts.map(p => ({ key: `${p.port}`, name: svcPorts.length > 1 ? p.name : '', value: `${svcName}.${namespace}.svc.cluster.local:${p.port}` }))
                    : [{ key: 'default', name: '', value: `${svcName}.${namespace}.svc.cluster.local` }]
                  return (
                    <div key={env} className="px-5 py-3.5">
                      <span className="chip mb-2">{env}</span>
                      <dl className="space-y-1">
                        <DnsRow label="Service" value={svcName} />
                        <DnsRow label="Namespace DNS" value={`${svcName}.${namespace}`} />
                        {dnsRows.map((row, i) => (
                          <DnsRow key={row.key} label={i === 0 ? 'Cluster DNS' : ''} value={row.value} note={row.name} />
                        ))}
                      </dl>
                    </div>
                  )
                })}
              </Panel>
            )}

            {appEnvironments.length > 0 && (
              <RateLimitSection appId={appId!} environments={appEnvironments} role={role} />
            )}

            {appEnvironments.length > 0 && (
              <section className="panel p-5">
                <MiddlewareAttachSection appId={appId!} project={projectId ?? ''} environments={appEnvironments} role={role} />
              </section>
            )}

            <Panel
              title="Environments"
              icon="projects"
              actions={availableEnvs.length > 0 && canMutate ? (
                <select
                  value=""
                  onChange={(e) => { if (e.target.value) addEnvMutation.mutate(e.target.value) }}
                  className="input-field h-8 w-auto text-meta"
                  disabled={addEnvMutation.isPending}
                  aria-label="Add environment"
                >
                  <option value="">Add environment…</option>
                  {availableEnvs.map((name: string) => (
                    <option key={name} value={name}>{name}</option>
                  ))}
                </select>
              ) : undefined}
            >
              {appEnvironments.length === 0 ? (
                <p className="text-body text-text-tertiary">No environments assigned{availableEnvs.length > 0 && canMutate ? '. Add one to deploy this app.' : '.'}</p>
              ) : (
                <div className="space-y-2">
                  {appEnvironments.map((env: string) => {
                    const envConfig = (projectEnvs?.items || []).find((e: any) => e.name === env)
                    return (
                      <EnvironmentRow
                        key={env}
                        env={env}
                        envConfig={envConfig}
                        appEnvConfig={rawEnvs.find((e: any) => (typeof e === 'string' ? e : e.name) === env)}
                        appImage={app.spec?.image}
                        projectId={projectId}
                        appGitRepo={app.spec?.git?.repository || ''}
                        canRemove={appEnvironments.length > 1}
                        role={role}
                        onRestart={() => restartMutation.mutate(env)}
                        onRemove={() => removeEnvMutation.mutate(env)}
                        restartPending={restartMutation.isPending}
                        removePending={removeEnvMutation.isPending}
                      />
                    )
                  })}
                </div>
              )}
            </Panel>

            <Panel
              title="Deployment history"
              icon="clock"
              bodyClassName="p-0"
              actions={appEnvironments.length > 1 ? (
                <select
                  value={historyEnvFilter}
                  onChange={(e) => setHistoryEnvFilter(e.target.value)}
                  className="input-field h-8 w-auto text-meta"
                  aria-label="Filter history by environment"
                >
                  <option value="">All environments</option>
                  {appEnvironments.map((env: string) => (
                    <option key={env} value={env}>{env}</option>
                  ))}
                </select>
              ) : undefined}
            >
              {(!deployments?.items || deployments.items.length === 0) ? (
                <p className="px-5 py-4 text-body text-text-tertiary">No deployments yet</p>
              ) : (
                <ul className="divide-y divide-border">
                  {deployments.items
                    .filter((d: any) => !historyEnvFilter || d.environment === historyEnvFilter)
                    .map((d: any, i: number) => (
                    <li key={i} className="flex items-center justify-between gap-4 px-5 min-h-[48px] py-2.5">
                      <div className="flex items-center gap-3 min-w-0">
                        <span className="shrink-0 inline-flex items-center justify-center min-w-[32px] h-6 px-1.5 rounded-badge bg-surface-3 border border-border font-mono text-[12px] text-text-secondary">
                          v{d.version}
                        </span>
                        <div className="min-w-0">
                          <span className="block font-mono text-tech text-text-primary truncate" title={d.image}>{d.image ? imageTag(d.image) : '—'}</span>
                          <span className="block text-meta text-text-tertiary truncate">
                            {d.deployedBy || 'unknown'}
                            {d.commitSHA && <> · <span className="font-mono">{d.commitSHA.slice(0, 7)}</span></>}
                          </span>
                        </div>
                        {d.environment && <span className="chip shrink-0">{d.environment}</span>}
                      </div>
                      {d.version && canMutate && (
                        <Button
                          size="sm"
                          variant="ghost"
                          icon="undo"
                          onClick={() => {
                            if (confirm(`Roll back to version ${d.version}?`)) {
                              const env = d.environment || prompt('Which environment?', appEnvironments[0] || '')
                              if (env) rollbackMutation.mutate({ version: d.version, environment: env })
                            }
                          }}
                        >
                          Roll back
                        </Button>
                      )}
                    </li>
                  ))}
                  {deployments.items.filter((d: any) => !historyEnvFilter || d.environment === historyEnvFilter).length === 0 && (
                    <li className="px-5 py-4 text-body text-text-tertiary">No deployments for this environment</li>
                  )}
                </ul>
              )}
            </Panel>
          </div>

          <div className="space-y-4 min-w-0">
            <Panel title="Runtime" icon="cpu">
              <dl className="divide-y divide-border -my-2">
                {app.spec?.sleep?.enabled && (
                  <div className="py-2.5">
                    <ConfigItem
                      label="Sleep mode"
                      value={phase === 'Sleeping' ? 'Sleeping' : app.spec.sleep.autoSleep ? `Auto · idle ${app.spec.sleep.inactivityTimeout || '30m'}` : 'Manual'}
                    />
                    {/*
                      Why it is or is not sleeping, written by the sweeper on every pass.
                      Without it the feature is invisible while idle.
                    */}
                    {app.status?.sleepReason && <p className="mt-1 text-meta text-text-tertiary break-words">{app.status.sleepReason}</p>}
                  </div>
                )}
                <ConfigItem label="Replicas" value={app.spec?.scaling?.replicas || app.status?.scaling?.currentReplicas || 1} />
                <ConfigItem label="Autoscale" value={app.spec?.scaling?.autoscale?.enabled ? 'Enabled' : 'Disabled'} />
                <div className="py-2.5 empty:hidden"><AppSecurityProfile appId={appId!} app={app} role={role} /></div>
              </dl>
            </Panel>

            <Panel title="Configuration" icon="settings">
              <dl className="divide-y divide-border -my-2">
                {app.spec?.git?.repository && (
                  <>
                    <ConfigItem label="Repository" value={app.spec.git.repository} mono />
                    <ConfigItem label="Branch" value={app.spec.git.branch || 'main'} mono />
                    <ConfigItem label="Auto-deploy" value={app.spec.git.autoDeployOnPush ? 'Enabled' : 'Disabled'} />
                    {app.spec?.build?.strategy && <ConfigItem label="Build strategy" value={app.spec.build.strategy} mono />}
                    {app.status?.lastCommitSHA && <ConfigItem label="Last commit" value={app.status.lastCommitSHA.slice(0, 8)} mono />}
                  </>
                )}
                <ConfigItem label="Image repository" value={app.spec?.image?.repository} mono copy />
                {app.spec?.service?.ports?.length > 0 ? (
                  <>
                    <ConfigItem label="Service type" value={app.spec.service.type || 'ClusterIP'} />
                    <div className="py-2.5">
                      <dt className="text-meta text-text-tertiary mb-1.5">Ports</dt>
                      <dd className="flex flex-wrap gap-1">
                        {app.spec.service.ports.map((p: any) => (
                          <span key={p.name} className="chip">
                            {p.name}: {p.port}→{p.targetPort || p.port}{p.nodePort ? ` (node:${p.nodePort})` : ''} {p.protocol !== 'TCP' ? p.protocol : ''}
                          </span>
                        ))}
                      </dd>
                    </div>
                  </>
                ) : (
                  <ConfigItem label="Port" value={app.spec?.runtime?.port} />
                )}
                {app.spec?.ingress?.domain && <ConfigItem label="Domain" value={app.spec.ingress.domain} mono />}
                {app.spec?.ingress?.tls !== undefined && <ConfigItem label="TLS" value={app.spec.ingress.tls ? 'Enabled' : 'Disabled'} />}
                {app.spec?.ingress?.tls && (
                  <ConfigItem
                    label="Certificate"
                    value={certificateSourceLabel(app.spec.ingress)}
                    mono={!!app.spec.ingress.clusterIssuer || !!app.spec.ingress.tlsSecretName}
                  />
                )}
              </dl>
            </Panel>

            {rawEnvs.length > 0 && (
              <Panel title="Image per environment" icon="image" bodyClassName="divide-y divide-border">
                {rawEnvs.map((e: any) => {
                  const env = typeof e === 'string' ? { name: e } : e
                  const repo = env.image?.repository || app.spec?.image?.repository
                  const tag = env.image?.tag || app.spec?.image?.tag || 'latest'
                  return (
                    <div key={env.name} className="flex items-center justify-between gap-3 px-5 py-2.5 min-h-[44px]">
                      <span className="chip shrink-0">{env.name}</span>
                      {repo ? <TechValue value={`${repo}:${tag}`} display={tag} className="justify-end" /> : <span className="text-text-tertiary">—</span>}
                    </div>
                  )
                })}
              </Panel>
            )}

            {app.spec?.cronjobs?.length > 0 && (
              <Panel title="Cron jobs" icon="calendar" bodyClassName="divide-y divide-border">
                {app.spec.cronjobs.map((cj: any) => (
                  <div key={cj.name} className={`px-5 py-3 ${cj.enabled === false ? 'opacity-60' : ''}`}>
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="font-mono text-tech text-text-primary">{cj.name}</span>
                      <span className="chip">{cj.schedule}</span>
                    </div>
                    <div className="mt-1 flex items-center gap-2">
                      <span className="font-mono text-[12px] text-text-tertiary truncate" title={cj.command}>{cj.command}</span>
                      {cj.resources?.size && <span className="chip">{cj.resources.size}</span>}
                      {cj.enabled === false && <span className="chip text-status-failed">disabled</span>}
                    </div>
                    {cj.environments?.length > 0 && (
                      <div className="mt-2 flex flex-wrap gap-1">
                        {cj.environments.map((envOvr: any) => (
                          <span key={envOvr.name} className={`chip ${envOvr.enabled === false ? 'line-through text-status-failed' : ''}`}>
                            {envOvr.name}{envOvr.enabled === false ? ' (disabled)' : ''}{envOvr.schedule ? `: ${envOvr.schedule}` : ''}
                          </span>
                        ))}
                      </div>
                    )}
                  </div>
                ))}
              </Panel>
            )}
          </div>
          </div>
        </div>
      )}

      {activeTab === 'secrets' && (
        <div className="space-y-4">
          {appEnvironments.length > 0 ? (
            <>
              <section className="card p-5">
                <h3 className="section-title mb-4">Per-Environment Variables</h3>
                <p className="text-[11px] text-text-tertiary mb-3">Non-sensitive configuration. Values are visible to all team members.</p>
                <div className="mb-3">
                  <label className="label">Select Environment</label>
                  <select
                    value={secretEnv}
                    onChange={(e) => setSecretEnv(e.target.value)}
                    className="input-field w-48"
                  >
                    <option value="">Choose...</option>
                    {appEnvironments.map((env: string) => (
                      <option key={env} value={env}>{env}</option>
                    ))}
                  </select>
                </div>
                {secretEnv && (
                  <EnvVarsSection appId={appId!} env={secretEnv} />
                )}
              </section>

              <section className="card p-5">
                <h3 className="section-title mb-4">Per-Environment Secrets</h3>
                <p className="text-[11px] text-text-tertiary mb-3">Sensitive configuration. Values are hidden and can only be revealed by admins or project owners.</p>
                {secretEnv ? (
                  <EnvSecrets appId={appId!} env={secretEnv} projectId={projectId} />
                ) : (
                  <p className="text-xs text-text-tertiary">Select an environment above to manage secrets.</p>
                )}
              </section>
            </>
          ) : (
            <div className="card p-5">
              <p className="text-sm text-text-tertiary">No environments configured</p>
            </div>
          )}

          {projectId && (
            <SharedSecretBindings appId={appId!} projectId={projectId} environments={appEnvironments} />
          )}
        </div>
      )}

      {activeTab === 'logs' && (
        <div>
          {appEnvironments.length > 0 ? (
            <AppLogs appId={appId!} environments={appEnvironments} selectedEnv={selectedEnv} onEnvChange={setSelectedEnv} />
          ) : (
            <div className="card p-5">
              <p className="text-sm text-text-tertiary">No environments configured</p>
            </div>
          )}
        </div>
      )}

      {activeTab === 'terminal' && (
        <div>
          {appEnvironments.length > 0 ? (
            <AppTerminal appId={appId!} environments={appEnvironments} selectedEnv={selectedEnv} onEnvChange={setSelectedEnv} />
          ) : (
            <div className="card p-5">
              <p className="text-sm text-text-tertiary">No environments configured</p>
            </div>
          )}
        </div>
      )}

      {activeTab === 'metrics' && (
        <div>
          {appEnvironments.length > 0 ? (
            <AppMetrics appId={appId!} environments={appEnvironments} selectedEnv={selectedEnv} onEnvChange={setSelectedEnv} />
          ) : (
            <div className="card p-5">
              <p className="text-sm text-text-tertiary">No environments configured</p>
            </div>
          )}
        </div>
      )}

      {activeTab === 'cronjobs' && (
        <AppCronjobs appId={appId!} app={app} environments={appEnvironments} />
      )}

      {activeTab === 'builds' && (
        <AppBuilds appId={appId!} environments={appEnvironments} gitRepo={app?.spec?.git?.repository || ''} deployments={deployments} role={role} onRollback={(version, env) => rollbackMutation.mutate({ version, environment: env })} />
      )}

      {activeTab === 'files' && (
        <PodFileBrowser appId={appId!} environments={appEnvironments} selectedEnv={selectedEnv} onEnvChange={setSelectedEnv} />
      )}

      {activeTab === 'schedule' && (
        <ScheduledDeploymentsTab appId={appId!} projectId={app?.spec?.project || app?.metadata?.labels?.['kubernetes.getvesta.sh/project'] || ''} environments={appEnvironments} pullSecret={appPullSecret} appRepository={app?.spec?.image?.repository} />
      )}
    </div>
  )
}

/**
 * This app's hardening profile.
 *
 * The override is what makes "restricted" usable as a platform setting at all: without it,
 * one image that writes to its own filesystem forces the entire instance back down to the
 * weakest profile. Shown only once the platform has been hardened, because on a legacy
 * instance there is nothing here to override and the control would be noise.
 */
function AppSecurityProfile({ appId, app, role }: { appId: string; app: any; role: string }) {
  const queryClient = useQueryClient()

  const { data: posture } = useQuery({
    queryKey: ['securityPosture'],
    queryFn: () => api.getSecurityPosture(),
    // Every viewer can read the app page; only an admin can read the platform posture, and
    // a 403 here is expected rather than a problem worth reporting.
    retry: false,
  })

  const projectId = app?.spec?.project
  const { data: project } = useQuery({
    queryKey: ['project', projectId],
    queryFn: () => api.getProject(projectId),
    enabled: !!projectId,
    retry: false,
  })

  const update = useMutation({
    mutationFn: (profile: string) => api.updateApp(appId, { securityProfile: profile || null }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['app', appId] }),
  })

  const platform = posture?.profile ?? 'legacy'
  const own = app?.spec?.securityProfile ?? ''
  const ofProject = project?.spec?.securityProfile ?? ''
  const inherited = ofProject || platform
  const source = ofProject ? 'Project' : 'Platform'
  const effective = own || inherited

  // Nothing to say where nothing has been hardened.
  if (platform === 'legacy' && !ofProject && !own) return null

  return (
    <InfoItem label="Security">
      <div className="min-w-0">
        {role === 'viewer' ? (
          <span className="text-xs font-mono text-text-secondary">{effective}</span>
        ) : (
          <select
            value={own}
            onChange={e => update.mutate(e.target.value)}
            disabled={update.isPending}
            className="input-field text-xs py-1"
          >
            <option value="">{source} default ({inherited})</option>
            <option value="legacy">Legacy — no hardening</option>
            <option value="baseline">Baseline</option>
            <option value="restricted">Restricted</option>
          </select>
        )}
        {effective === 'restricted' && (
          <p className="text-[11px] text-text-tertiary mt-0.5">
            Runs as a non-root user with a read-only filesystem. /tmp and /var/run are
            writable; anywhere else needs a volume.
          </p>
        )}
        {own && own !== inherited && (
          <p className="text-[11px] text-text-tertiary mt-0.5">
            Overrides the {source.toLowerCase()} default of {inherited}.
          </p>
        )}
      </div>
    </InfoItem>
  )
}

function EnvironmentRow({ env, envConfig, appEnvConfig, appImage, projectId, appGitRepo, canRemove, role, onRestart, onRemove, restartPending, removePending }: {
  env: string; envConfig: any; appEnvConfig: any; appImage: any; projectId: string; appGitRepo: string; canRemove: boolean; role: string
  onRestart: () => void; onRemove: () => void; restartPending: boolean; removePending: boolean
}) {
  const queryClient = useQueryClient()
  const [editing, setEditing] = useState(false)
  const [branch, setBranch] = useState(envConfig?.branch || '')
  const [autoDeploy, setAutoDeploy] = useState(envConfig?.autoDeploy || false)

  const updateMutation = useMutation({
    mutationFn: () => api.updateEnvironment(projectId, env, { branch, autoDeploy }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['environments', projectId] })
      setEditing(false)
    },
  })

  return (
    <div className="bg-surface-1 border border-border rounded-lg group">
      <div className="flex items-center justify-between px-4 py-3">
        <div className="flex items-center gap-3 min-w-0">
          <span className="text-sm font-mono text-text-secondary">{env}</span>
          {(() => {
            const repo = appEnvConfig?.image?.repository || appImage?.repository
            const tag = appEnvConfig?.image?.tag || appImage?.tag
            return repo ? (
              <span className="text-[11px] font-mono text-text-tertiary bg-surface-3 px-1.5 py-0.5 rounded truncate max-w-[280px]" title={`${repo}:${tag || 'latest'}`}>
                {repo.split('/').pop()}:{tag || 'latest'}
              </span>
            ) : null
          })()}
          {envConfig?.branch && (
            <span className="text-[11px] font-mono text-text-tertiary bg-surface-3 px-1.5 py-0.5 rounded">
              {envConfig.branch}
            </span>
          )}
          {envConfig?.autoDeploy && (
            <span className="text-[11px] font-mono text-text-primary bg-surface-4 px-1.5 py-0.5 rounded">auto-deploy</span>
          )}
        </div>
        <div className="flex items-center gap-3 opacity-0 group-hover:opacity-100 transition-opacity flex-shrink-0">
          {role !== 'viewer' && (
            <button
              onClick={() => setEditing(!editing)}
              className="text-xs text-text-tertiary hover:text-text-primary transition-colors"
            >
              {editing ? 'Cancel' : 'Configure'}
            </button>
          )}
          {role !== 'viewer' && (
            <button
              onClick={onRestart}
              disabled={restartPending}
              className="text-xs text-text-tertiary hover:text-text-primary transition-colors"
            >
              Restart
            </button>
          )}
          {canRemove && role !== 'viewer' && (
            <button
              onClick={onRemove}
              disabled={removePending}
              className="text-xs text-text-tertiary hover:text-status-failed transition-colors"
            >
              Remove
            </button>
          )}
        </div>
      </div>
      {editing && (
        <div className="px-4 pb-3 pt-1 border-t border-border-subtle">
          <div className="flex items-end gap-3">
            <div className="flex-1">
              <label className="text-[11px] text-text-tertiary mb-1 block">Branch</label>
              <BranchPicker
                repository={appGitRepo}
                value={branch}
                onChange={setBranch}
              />
            </div>
            <label className="flex items-center gap-2 cursor-pointer pb-1.5">
              <input
                type="checkbox"
                checked={autoDeploy}
                onChange={(e) => setAutoDeploy(e.target.checked)}
                className="w-4 h-4 rounded border-border bg-surface-1 text-text-primary focus:ring-accent/20"
              />
              <span className="text-xs text-text-secondary whitespace-nowrap">Auto-deploy on push</span>
            </label>
            <button
              onClick={() => updateMutation.mutate()}
              disabled={updateMutation.isPending}
              className="btn-primary text-xs whitespace-nowrap"
            >
              {updateMutation.isPending ? 'Saving...' : 'Save'}
            </button>
          </div>
          {updateMutation.isError && (
            <p className="text-xs text-status-failed mt-2">{(updateMutation.error as Error).message}</p>
          )}
        </div>
      )}
    </div>
  )
}

function EditAppForm({ appId, app, onClose }: { appId: string; app: any; onClose: () => void }) {
  const queryClient = useQueryClient()
  const [imageRepo, setImageRepo] = useState(app.spec?.image?.repository || '')
  const [pullPolicy, setPullPolicy] = useState(app.spec?.image?.pullPolicy || 'IfNotPresent')
  const [startCommand, setStartCommand] = useState(app.spec?.runtime?.command || '')
  const [startArgs, setStartArgs] = useState<string>((app.spec?.runtime?.args || []).join('\n'))
  // The app-level domain is no longer editable here: domains belong to environments, which
  // is where every app that has more than one already sets them. It is still read, because
  // the operator honours it as the last fallback before an app gets no ingress at all --
  // below the domain template, so on an instance with a template it never applies — and
  // dropping it from the patch would take the ingress away from an app relying on it.
  const existingDomain: string = app.spec?.ingress?.domain || ''
  // Removing the app-level domain needs an explicit act, because the field itself is gone.
  // Without this there was no way to clear one: the value rides through on the spread, so
  // an app that had a URL could never stop having it.
  const [removeAppDomain, setRemoveAppDomain] = useState(false)
  const appDomain = removeAppDomain ? '' : existingDomain
  // Read only: configured per environment now, kept here so an app that already has TLS
  // keeps its ingress block when something unrelated is saved.
  const existingTls: boolean = app.spec?.ingress?.tls || false
  const [ingressAnnotations, setIngressAnnotations] = useState<{ key: string; value: string }[]>(() => {
    const a = app.spec?.ingress?.annotations || {}
    // The issuer annotation is surfaced through the provider selector instead, so it is
    // filtered out of the raw editor. Saving writes it back as ingress.clusterIssuer.
    const entries = Object.entries(a).filter(([key]) => key !== CLUSTER_ISSUER_ANNOTATION)
    return entries.length > 0 ? entries.map(([key, value]) => ({ key, value: value as string })) : []
  })

  // Certificate provider. Before the selector existed, the only way to choose an issuer was
  // a raw cert-manager.io/cluster-issuer annotation, so seed from that when no field is set
  // — the form must show what the app is actually using, not an inherited default it is not.
  const legacyIssuerAnnotation: string = app.spec?.ingress?.annotations?.[CLUSTER_ISSUER_ANNOTATION] || ''

  const { data: sslProviderData } = useQuery({
    queryKey: ['ssl-providers'],
    queryFn: api.listSSLProviders,
    retry: false,
  })
  const sslProviders = sslProviderData?.providers || []

  // Service config (multi-port + service type)
  const [serviceType, setServiceType] = useState<string>(app.spec?.service?.type || 'ClusterIP')
  const [servicePorts, setServicePorts] = useState<{ name: string; port: string; targetPort: string; protocol: string; nodePort: string }[]>(() => {
    const ports = app.spec?.service?.ports
    if (ports && ports.length > 0) {
      return ports.map((p: any) => ({
        name: p.name || '',
        port: String(p.port || ''),
        targetPort: String(p.targetPort || ''),
        protocol: p.protocol || 'TCP',
        nodePort: String(p.nodePort || ''),
      }))
    }
    // An app with no service.ports is published by the operator on 80 -> runtime.port.
    // Show that mapping as a row instead of hiding it behind a single "Port" field, so
    // the 80 is visible and saving unchanged keeps the Service exactly as it was.
    return [{ name: 'http', port: '80', targetPort: String(app.spec?.runtime?.port || 3000), protocol: 'TCP', nodePort: '' }]
  })

  // Kubernetes rejects a Deployment whose container ports repeat a name, and it
  // does so in the operator's reconcile loop -- far from this form. Catch it here.
  const servicePortErrors = useMemo(() => {
    const nameAt = new Map<string, number>()
    const portAt = new Map<string, number>()
    return servicePorts.map((sp, i) => {
      const name = sp.name.trim()
      if (name) {
        if (nameAt.has(name)) return `Duplicate name: already used by port ${nameAt.get(name)! + 1}`
        if (!/^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/.test(name)) return 'Lowercase letters, numbers and - only'
        if (name.length > 15) return 'Max 15 characters'
        if (!/[a-z]/.test(name)) return 'Must contain a letter'
        nameAt.set(name, i)
      } else if (servicePorts.length > 1) {
        return 'Name is required when there is more than one port'
      }
      if (sp.port) {
        const key = `${sp.port}/${sp.protocol || 'TCP'}`
        if (portAt.has(key)) return `Port ${sp.port} is already exposed by port ${portAt.get(key)! + 1}`
        portAt.set(key, i)
      }
      return ''
    })
  }, [servicePorts])
  const hasServicePortErrors = servicePortErrors.some(Boolean)

  // The port the ingress routes to (named "http", else the first -- same rule as the
  // operator). Its container port doubles as runtime.port, which the operator uses as
  // the health-check port when none is set; writing 0 there silently dropped probes.
  // Column template for the ports grid from sm up. Spelled out in full so Tailwind's
  // scanner sees each class.
  const portGridCols = serviceType === 'NodePort'
    ? 'sm:grid-cols-[1.2fr_1fr_1fr_88px_1fr_40px]'
    : 'sm:grid-cols-[1.2fr_1fr_1fr_88px_40px]'
  const primaryPort = servicePorts.find(p => p.name.trim() === 'http') || servicePorts[0]
  const primaryTargetPort = primaryPort ? (primaryPort.targetPort || primaryPort.port) : ''

  // Health check config
  const [hcEnabled, setHcEnabled] = useState(!!app.spec?.healthCheck)
  const [hcType, setHcType] = useState(app.spec?.healthCheck?.type || 'http')
  const [hcPath, setHcPath] = useState(app.spec?.healthCheck?.path || '/')
  const [hcPort, setHcPort] = useState(String(app.spec?.healthCheck?.port || ''))
  const [hcCommand, setHcCommand] = useState(app.spec?.healthCheck?.command || '')
  const [hcInitialDelay, setHcInitialDelay] = useState(String(app.spec?.healthCheck?.initialDelaySeconds || 0))
  const [hcPeriod, setHcPeriod] = useState(String(app.spec?.healthCheck?.periodSeconds || 10))
  const [hcTimeout, setHcTimeout] = useState(String(app.spec?.healthCheck?.timeoutSeconds || 1))
  const [hcFailureThreshold, setHcFailureThreshold] = useState(String(app.spec?.healthCheck?.failureThreshold || 3))

  // Image pull secrets (app-level override)
  const { data: registrySecrets } = useQuery({
    queryKey: ['registrySecrets'],
    queryFn: () => api.listRegistrySecrets(),
  })
  const [pullSecrets, setPullSecrets] = useState<string[]>(() => {
    return (app.spec?.image?.imagePullSecrets || []).map((s: any) => s.name)
  })

  // Per-environment config
  const rawEnvs = app.environments || app.spec?.environments || []
  const [envConfigs, setEnvConfigs] = useState<Record<string, EnvironmentForm>>(() => {
    const configs: Record<string, EnvironmentForm> = {}
    for (const e of rawEnvs) {
      const env = typeof e === 'string' ? { name: e } : e
      const envDomains = env.ingress?.domains || (env.ingress?.domain ? [env.ingress.domain] : [])
      configs[env.name] = {
        replicas: env.replicas ?? 1,
        podSize: env.resources?.size || '',
        autoscaleEnabled: env.autoscale?.enabled || false,
        minReplicas: env.autoscale?.minReplicas || 1,
        maxReplicas: env.autoscale?.maxReplicas || 5,
        targetCPU: env.autoscale?.metrics?.find((m: any) => m.type === 'cpu')?.targetAverageUtilization || 80,
        imageRepo: env.image?.repository || '',
        // Seed the tag a deploy pinned to this environment — submitting the form
        // rewrites spec.environments, so an empty value here would drop the tag
        // and silently roll the environment back to the app-level default.
        imageTag: env.image?.tag || '',
        cpuRequest: env.resources?.requests?.cpu || '',
        cpuLimit: env.resources?.limits?.cpu || '',
        memoryRequest: env.resources?.requests?.memory || '',
        memoryLimit: env.resources?.limits?.memory || '',
        domains: envDomains,
        // Inherited from the app when the environment does not say, so show what is in force.
        tls: env.ingress?.tls ?? existingTls,
        // Same legacy path as the app level: a raw annotation was the only way to vary
        // the issuer per environment before this selector existed.
        clusterIssuer: env.ingress?.clusterIssuer
          || env.ingress?.annotations?.[CLUSTER_ISSUER_ANNOTATION] || '',
        redirectDomains: env.ingress?.redirectDomains || [],
        redirectTarget: env.ingress?.redirectTarget || '',
        // Seeded with what is in force, inherited or not, so each dropdown shows where its
        // domain actually goes. Sent back only once edited: an untouched environment that
        // inherits the app-level map keeps inheriting it.
        domainPorts: Object.fromEntries(envDomains
          .map((d: string) => [d, domainPortFor(effectiveDomainPorts(env.ingress, app.spec?.ingress), d)])
          .filter(([, v]: string[]) => v)),
        domainPortsTouched: false,
      }
    }
    return configs
  })
  // As first shown, to tell on saving what was edited.
  const [loadedEnvConfigs] = useState(envConfigs)

  // The ports each environment's Service is built from: its own override, else the ports
  // in this form. Ports without a name cannot be chosen, since domainPorts refers by name.
  const envServicePorts = useMemo(() => {
    const out: Record<string, { name: string; port: string }[]> = {}
    for (const e of rawEnvs) {
      const env = typeof e === 'string' ? { name: e } : e
      const override = env.service?.ports
      out[env.name] = (override?.length
        ? override.map((p: any) => ({ name: p.name || '', port: String(p.port || '') }))
        : servicePorts.map(p => ({ name: p.name.trim(), port: p.port }))
      ).filter((p: { name: string }) => p.name)
    }
    return out
  }, [rawEnvs, servicePorts])

  // A domain pointed at a port that no longer exists (renamed or removed above) would fail
  // the operator's reconcile, so it is caught here instead.
  const domainPortErrors = useMemo(() => {
    const errs: Record<string, string> = {}
    for (const [envName, cfg] of Object.entries(envConfigs)) {
      const names = new Set((envServicePorts[envName] || []).map(p => p.name))
      for (const d of cfg.domains) {
        const want = cfg.domainPorts[d]
        if (d.trim() && want && !names.has(want)) {
          errs[`${envName}/${d}`] = `Port "${want}" no longer exists`
        }
      }
    }
    return errs
  }, [envConfigs, envServicePorts])
  const hasDomainPortErrors = Object.keys(domainPortErrors).length > 0

  const { data: podSizes } = useQuery({
    queryKey: ['podSizes'],
    queryFn: () => api.listPodSizes(),
  })

  // Custom labels and annotations
  const [labels, setLabels] = useState<{ key: string; value: string }[]>(() => {
    const l = app.spec?.customConfig?.labels || {}
    const entries = Object.entries(l)
    return entries.length > 0 ? entries.map(([key, value]) => ({ key, value: value as string })) : []
  })
  const [annotations, setAnnotations] = useState<{ key: string; value: string }[]>(() => {
    const a = app.spec?.customConfig?.annotations || {}
    const entries = Object.entries(a)
    return entries.length > 0 ? entries.map(([key, value]) => ({ key, value: value as string })) : []
  })

  // Volumes (PVC mounts)
  const [volumes, setVolumes] = useState<{ name: string; mountPath: string; claimName: string }[]>(() => {
    return (app.spec?.runtime?.volumes || []).map((v: any) => ({
      name: v.name || '',
      mountPath: v.mountPath || '',
      claimName: v.persistentVolumeClaim?.claimName || '',
    }))
  })

  // Git source
  const [gitProvider, setGitProvider] = useState(app.spec?.git?.provider || 'github')
  const [gitRepo, setGitRepo] = useState(app.spec?.git?.repository || '')
  const [gitBranch, setGitBranch] = useState(app.spec?.git?.branch || '')
  const [gitAutoDeploy, setGitAutoDeploy] = useState(app.spec?.git?.autoDeployOnPush || false)
  const [gitTokenSecret, setGitTokenSecret] = useState(app.spec?.git?.tokenSecret || '')

  const { data: accessibleRepos } = useQuery({
    queryKey: ['accessibleRepos'],
    queryFn: () => api.listAccessibleRepos(),
    staleTime: 60_000,
  })
  const repos = accessibleRepos?.repos || []

  const { data: ghStatus } = useQuery({
    queryKey: ['github-app-status'],
    queryFn: () => api.getGitHubAppStatus(),
    staleTime: 60_000,
  })

  // Build config
  const [buildStrategy, setBuildStrategy] = useState(app.spec?.build?.strategy || '')
  const [buildDockerfile, setBuildDockerfile] = useState(app.spec?.build?.dockerfile || 'Dockerfile')

  // Sleep / Scale-to-Zero
  const [sleepEnabled, setSleepEnabled] = useState(app.spec?.sleep?.enabled || false)
  const [sleepTimeout, setSleepTimeout] = useState(app.spec?.sleep?.inactivityTimeout || '30m')
  const [autoSleep, setAutoSleep] = useState(app.spec?.sleep?.autoSleep ?? false)
  const [wakeOnTraffic, setWakeOnTraffic] = useState(app.spec?.sleep?.wakeOnTraffic ?? false)
  const [minAwake, setMinAwake] = useState(app.spec?.sleep?.minAwake || '5m')
  const [noWakePaths, setNoWakePaths] = useState((app.spec?.sleep?.noWakePaths || []).join('\n'))

  const mutation = useMutation({
    mutationFn: async (data: any) => {
      const result = await api.updateApp(appId, data)
      await queryClient.invalidateQueries({ queryKey: ['app', appId] })
      return result
    },
    onSuccess: () => {
      onClose()
    },
  })

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault()
    const patch: any = {}

    // Image
    if (imageRepo) {
      // No tag: this form does not deploy. The backend keeps the tag currently on
      // the app, which may have moved since this page was loaded.
      patch.image = {
        repository: imageRepo,
        pullPolicy,
        ...(pullSecrets.length > 0 && { imagePullSecrets: pullSecrets.map(n => ({ name: n })) }),
      }
    }

    // Volumes
    const validVolumes = volumes.filter(v => v.name && v.mountPath && v.claimName).map(v => ({
      name: v.name,
      mountPath: v.mountPath,
      persistentVolumeClaim: {
        // The size is not shown here, but belongs to the claim.
        ...app.spec?.runtime?.volumes?.find((old: any) => old.persistentVolumeClaim?.claimName === v.claimName)?.persistentVolumeClaim,
        claimName: v.claimName,
      },
    }))

    // Runtime & Service — carry forward existing runtime fields not managed by the form
    const existingRuntime = app.spec?.runtime || {}
    const preservedRuntime: Record<string, unknown> = {}
    for (const key of ['env']) {
      if (existingRuntime[key] != null) preservedRuntime[key] = existingRuntime[key]
    }

    // Start command / args (form-managed). Explicit null clears the field on the
    // backend deep-merge; a non-empty command with args runs in exec form.
    const argsList = startArgs.split('\n').map(s => s.trim()).filter(Boolean)
    const commandFields = {
      command: startCommand.trim() || null,
      args: argsList.length > 0 ? argsList : null,
    }

    patch.runtime = { ...preservedRuntime, ...commandFields, port: Number.parseInt(primaryTargetPort) || 3000,
      // null, not an absent key: the backend keeps any runtime field the patch leaves out,
      // so omitting volumes after removing the last one saved and changed nothing.
      volumes: validVolumes.length > 0 ? validVolumes : null }
    patch.service = {
      type: serviceType,
      ports: servicePorts.filter(p => p.name && p.port).map(p => ({
        name: p.name,
        port: parseInt(p.port),
        ...(p.targetPort && { targetPort: parseInt(p.targetPort) }),
        protocol: p.protocol || 'TCP',
        ...(serviceType === 'NodePort' && p.nodePort && { nodePort: parseInt(p.nodePort) }),
      })),
    }

    // Ingress
    const ingressAnns: Record<string, string> = {}
    ingressAnnotations.forEach(a => { if (a.key) ingressAnns[a.key] = a.value })
    // Under "custom annotations" the user drives TLS themselves, so their issuer annotation
    // is written through untouched rather than dropped. Read from the spec now that the
    // mode is not edited here.
    if (app.spec?.ingress?.tlsMode === 'custom-annotations' && legacyIssuerAnnotation
        && !ingressAnns[CLUSTER_ISSUER_ANNOTATION]) {
      ingressAnns[CLUSTER_ISSUER_ANNOTATION] = legacyIssuerAnnotation
    }

    // removeAppDomain is its own reason to send the block. Without it, an app whose ingress
    // held only a domain plus a certificate issuer fell through both branches below, sent no
    // ingress at all, and the API kept the old domain -- so "Remove" saved and did nothing.
    if (appDomain || Object.keys(ingressAnns).length > 0 || existingTls || removeAppDomain) {
      const existingIngress = app.spec?.ingress || {}
      patch.ingress = {
        // The spread carries the stored domain and TLS settings through untouched. Neither
        // is edited here any more -- both belong with the environments they apply to -- and
        // re-sending them from state nothing updates would write back whatever the form
        // happened to load with.
        ...existingIngress,
        annotations: Object.keys(ingressAnns).length > 0 ? ingressAnns : undefined,
      }
      // Remove undefined keys so they don't serialize as null
      if (!patch.ingress.annotations) delete patch.ingress.annotations
      // Dropping the key is what removes it: the API preserves fields a patch leaves out,
      // but domain is not on that list, so an omitted one is gone. A null would be a string
      // field set to null, which the schema does not accept.
      if (removeAppDomain) delete patch.ingress.domain
    } else if (!appDomain && !app.spec?.ingress?.clusterIssuer && !app.spec?.ingress?.ingressClassName) {
      patch.ingress = null
    }

    // Health check
    if (hcEnabled) {
      patch.healthCheck = {
        type: hcType,
        ...(hcType === 'http' && { path: hcPath }),
        ...(hcType !== 'exec' && hcPort && { port: parseInt(hcPort) }),
        ...(hcType === 'exec' && { command: hcCommand }),
        initialDelaySeconds: parseInt(hcInitialDelay) || 0,
        periodSeconds: parseInt(hcPeriod) || 10,
        timeoutSeconds: parseInt(hcTimeout) || 1,
        failureThreshold: parseInt(hcFailureThreshold) || 3,
        ...(app.spec?.healthCheck?.successThreshold && { successThreshold: app.spec.healthCheck.successThreshold }),
      }
    } else {
      patch.healthCheck = null
    }

    // Environments
    const envArray = rawEnvs.map((e: any) => {
      const stored = typeof e === 'string' ? { name: e } : e
      const form = envConfigs[stored.name]
      // One added since the form was opened is not in it, and stays as it is.
      return form ? environmentToSave(stored, loadedEnvConfigs[stored.name], form) : stored
    })
    if (envArray.length > 0) {
      patch.environments = envArray
    }

    // Custom labels/annotations
    const customLabels: Record<string, string> = {}
    labels.forEach(l => { if (l.key) customLabels[l.key] = l.value })
    const customAnnotations: Record<string, string> = {}
    annotations.forEach(a => { if (a.key) customAnnotations[a.key] = a.value })
    // Pod and container overrides live here too and are not shown.
    const { labels: _labels, annotations: _annotations, ...otherCustomConfig } = app.spec?.customConfig || {}
    if (app.spec?.customConfig || Object.keys(customLabels).length > 0 || Object.keys(customAnnotations).length > 0) {
      patch.customConfig = {
        ...otherCustomConfig,
        ...(Object.keys(customLabels).length > 0 && { labels: customLabels }),
        ...(Object.keys(customAnnotations).length > 0 && { annotations: customAnnotations }),
      }
    }

    // Git source
    if (gitRepo) {
      const { host, connectionId } = app.spec?.git || {}
      const sameRepo = gitRepo === app.spec?.git?.repository && gitProvider === (app.spec?.git?.provider || 'github')
      patch.git = {
        // Which server and credentials it is read with. Another repository may need others.
        ...(sameRepo && host && { host }),
        ...(sameRepo && connectionId && { connectionId }),
        provider: gitProvider,
        repository: gitRepo,
        branch: gitBranch || 'main',
        autoDeployOnPush: gitAutoDeploy,
        ...(gitTokenSecret && { tokenSecret: gitTokenSecret }),
      }
    } else {
      patch.git = null
    }

    // Build config
    if (buildStrategy && buildStrategy !== 'image') {
      patch.build = {
        strategy: buildStrategy,
        ...(buildStrategy === 'dockerfile' && buildDockerfile !== 'Dockerfile' && { dockerfile: buildDockerfile }),
      }
    } else if (buildStrategy === 'image' || !buildStrategy) {
      patch.build = null
    }

    // Sleep / Scale-to-Zero
    if (sleepEnabled) {
      patch.sleep = {
        enabled: true,
        inactivityTimeout: sleepTimeout,
        // Sent explicitly rather than omitted when false: these are pointers on the server
        // so that absent means "never opted in", and omitting them on save would leave an
        // app that turned one off looking like one that never chose.
        autoSleep,
        wakeOnTraffic,
        minAwake,
        noWakePaths: noWakePaths.split('\n').map((p: string) => p.trim()).filter(Boolean),
      }
    } else {
      patch.sleep = { enabled: false }
    }

    mutation.mutate(patch)
  }

  // Rendered in both the simple-port and service-config layouts. Defined once here rather
  // than duplicated in each branch, which is how the two TLS checkboxes drifted apart before.

  return (
    <form onSubmit={handleSubmit} className="card p-5 space-y-5">
      <h3 className="section-title">Edit App</h3>

      <div className="grid grid-cols-1 sm:grid-cols-3 gap-4">
        <div className="sm:col-span-2">
          <label className="label">Image Repository</label>
          <ImageRepositoryInput
            secretName={pullSecrets[0]}
            value={imageRepo}
            onChange={setImageRepo}
            className="input-field"
            placeholder="registry/org/app"
          />
        </div>
        <div>
          <label className="label">Pull Policy</label>
          <select value={pullPolicy} onChange={e => setPullPolicy(e.target.value)} className="input-field">
            <option value="IfNotPresent">IfNotPresent</option>
            <option value="Always">Always</option>
            <option value="Never">Never</option>
          </select>
        </div>
      </div>

      {/* Belongs with the image whose entrypoint it overrides, not with Networking, where it
          sat between the heading and the port. Open when something is set, so an app that
          overrides its command still shows that at a glance. */}
      <details open={!!(startCommand || startArgs)} className="rounded-lg border border-border bg-surface-1 p-3">
        <summary className="text-xs text-text-secondary cursor-pointer">
          Start command
          <span className="text-text-quaternary ml-2 font-mono">
            {startCommand || startArgs ? (startCommand || 'image default') : 'image default'}
          </span>
        </summary>
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-4 mt-3">
          <div>
            <label className="label">Start command</label>
            <input value={startCommand} onChange={e => setStartCommand(e.target.value)} className="input-field font-mono" placeholder="e.g. blnk  or  npm start" />
            <p className="text-[10px] text-text-tertiary mt-1">Overrides the image entrypoint. Leave blank to use the image default. With no arguments below, it runs via <code>/bin/sh -c</code>.</p>
          </div>
          <div>
            <label className="label">Arguments <span className="text-text-tertiary font-normal">(one per line)</span></label>
            <textarea value={startArgs} onChange={e => setStartArgs(e.target.value)} className="input-field font-mono h-[38px]" rows={1} placeholder="start" />
            <p className="text-[10px] text-text-tertiary mt-1">When set, the command runs in exec form (no shell) — works on distroless images and forwards signals for graceful shutdown.</p>
          </div>
        </div>
      </details>

      <div className="space-y-3">
        <div>
          <label className="label mb-0">Networking</label>
          <p className="text-[11px] text-text-tertiary mt-1">
            <span className="text-text-secondary">Port</span> is what other services and the ingress connect to;{' '}
            <span className="text-text-secondary">Target Port</span> is what your container listens on.
            The ingress uses the port named <code>http</code>, or the first port. Domains and TLS are set per environment below.
          </p>
        </div>

        {/* The app-level domain is no longer editable — domains belong to environments —
            but one already set has to be removable, or an app that has a URL can never stop
            having it. Shown only when there is one, so it does not clutter the common case. */}
        {existingDomain && (
          <div className="rounded-lg border border-border bg-surface-1 p-3">
            <div className="flex items-center justify-between gap-3">
              <div className="min-w-0">
                <p className="text-xs text-text-secondary">
                  App-level domain{' '}
                  <span className={`font-mono ${removeAppDomain ? 'line-through text-text-quaternary' : 'text-text-primary'}`}>
                    {existingDomain}
                  </span>
                </p>
                <p className="text-[11px] text-text-tertiary mt-0.5">
                  {removeAppDomain
                    ? 'Will be removed when you save. Environments with their own domains are unaffected.'
                    : 'Used by environments that set no domain of their own. Set domains per environment instead.'}
                </p>
              </div>
              <button
                type="button"
                onClick={() => setRemoveAppDomain(v => !v)}
                className={`text-xs whitespace-nowrap ${removeAppDomain ? 'text-text-tertiary hover:text-text-primary' : 'text-status-failed hover:text-red-300'}`}
              >
                {removeAppDomain ? 'Keep it' : 'Remove'}
              </button>
            </div>
          </div>
        )}

            <div className="grid grid-cols-1 sm:grid-cols-3 gap-4">
              <div>
                <label className="label">Service Type</label>
                <select value={serviceType} onChange={e => setServiceType(e.target.value)} className="input-field">
                  <option value="ClusterIP">ClusterIP</option>
                  <option value="NodePort">NodePort</option>
                  <option value="LoadBalancer">LoadBalancer</option>
                </select>
              </div>
            </div>

            {/* A grid rather than a table: on a phone each port becomes a labelled 2-column
                card, so Port and Target Port -- the mapping this section exists to show --
                stay side by side instead of scrolling out of view. From sm up it is one row
                per port under a shared header. */}
            <div className="border border-border rounded-lg text-xs divide-y divide-border">
              <div className={`hidden sm:grid ${portGridCols} gap-2 px-3 py-2 bg-surface-1 text-text-tertiary font-medium rounded-t-lg`}>
                <span>Name</span>
                <span>Port</span>
                <span>Target Port</span>
                <span>Protocol</span>
                {serviceType === 'NodePort' && <span>Node Port</span>}
                <span />
              </div>
              {servicePorts.map((sp, i) => {
                const set = (field: keyof typeof sp) => (e: { target: { value: string } }) => {
                  const u = [...servicePorts]; u[i] = { ...sp, [field]: e.target.value }; setServicePorts(u)
                }
                return (
                  <div key={i} className="px-2 py-2 sm:py-1">
                    <div className={`grid grid-cols-2 ${portGridCols} gap-2 items-start`}>
                      <div className="col-span-2 sm:col-span-1">
                        <span className="sm:hidden block text-[10px] text-text-tertiary mb-1">Name</span>
                        <input
                          value={sp.name}
                          onChange={set('name')}
                          className={`input-field text-xs ${servicePortErrors[i] ? '!border-status-failed/60 focus:!border-status-failed/60 focus:!ring-status-failed/10' : ''}`}
                          placeholder="http"
                          aria-label="Name"
                          aria-invalid={!!servicePortErrors[i]}
                        />
                      </div>
                      <div>
                        <span className="sm:hidden block text-[10px] text-text-tertiary mb-1">Port</span>
                        <input type="number" value={sp.port} onChange={set('port')} className="input-field text-xs" placeholder="80" aria-label="Port" />
                      </div>
                      <div>
                        <span className="sm:hidden block text-[10px] text-text-tertiary mb-1">Target Port</span>
                        <input type="number" value={sp.targetPort} onChange={set('targetPort')} className="input-field text-xs" placeholder="3000" aria-label="Target Port" />
                      </div>
                      <div>
                        <span className="sm:hidden block text-[10px] text-text-tertiary mb-1">Protocol</span>
                        <select value={sp.protocol} onChange={set('protocol')} className="input-field text-xs" aria-label="Protocol">
                          <option value="TCP">TCP</option>
                          <option value="UDP">UDP</option>
                        </select>
                      </div>
                      {serviceType === 'NodePort' && (
                        <div>
                          <span className="sm:hidden block text-[10px] text-text-tertiary mb-1">Node Port</span>
                          <input type="number" value={sp.nodePort} onChange={set('nodePort')} className="input-field text-xs" placeholder="30000-32767" aria-label="Node Port" />
                        </div>
                      )}
                      <div className={`flex justify-end sm:justify-center sm:pt-2 ${serviceType === 'NodePort' ? 'col-span-2' : ''} sm:col-span-1`}>
                        {servicePorts.length > 1 && (
                          <button type="button" onClick={() => setServicePorts(servicePorts.filter((_, j) => j !== i))} className="text-text-tertiary hover:text-status-failed transition-colors" aria-label={`Remove port ${i + 1}`}>
                            <span className="sm:hidden">Remove</span><span className="hidden sm:inline">×</span>
                          </button>
                        )}
                      </div>
                    </div>
                    {servicePortErrors[i] && (
                      <p className="text-[11px] text-status-failed px-1 pt-1">{servicePortErrors[i]}</p>
                    )}
                  </div>
                )
              })}
            </div>
            <button
              type="button"
              onClick={() => {
                // Suggest a free name so adding a port doesn't invite a duplicate.
                const taken = new Set(servicePorts.map(p => p.name.trim()))
                let suggested = 'port-2'
                for (let n = servicePorts.length + 1; taken.has(suggested); n++) suggested = `port-${n}`
                setServicePorts([...servicePorts, { name: suggested, port: '', targetPort: '', protocol: 'TCP', nodePort: '' }])
              }}
              className="btn-ghost text-xs"
            >
              + Add Port
            </button>
      </div>

      <div>
        <label className="flex items-center gap-2 cursor-pointer">
          <input
            type="checkbox"
            checked={hcEnabled}
            onChange={(e) => setHcEnabled(e.target.checked)}
            className="w-4 h-4 rounded border-border bg-surface-1 text-text-primary focus:ring-accent/20"
          />
          <span className="label mb-0">Health Check</span>
        </label>
        {hcEnabled && (
          <div className="mt-3 pl-6 space-y-3">
            <div className="flex items-center gap-4 flex-wrap">
              <div>
                <label className="text-xs text-text-tertiary">Type</label>
                <select value={hcType} onChange={(e) => setHcType(e.target.value)} className="input-field w-28 mt-1">
                  <option value="http">HTTP</option>
                  <option value="tcp">TCP</option>
                  <option value="exec">Exec</option>
                </select>
              </div>
              {hcType === 'http' && (
                <div>
                  <label className="text-xs text-text-tertiary">Path</label>
                  <input value={hcPath} onChange={(e) => setHcPath(e.target.value)} className="input-field w-32 mt-1" placeholder="/healthz" />
                </div>
              )}
              {hcType !== 'exec' && (
                <div>
                  <label className="text-xs text-text-tertiary">Port</label>
                  <input type="number" value={hcPort} onChange={(e) => setHcPort(e.target.value)} className="input-field w-20 mt-1" placeholder={primaryTargetPort} />
                </div>
              )}
              {hcType === 'exec' && (
                <div className="flex-1">
                  <label className="text-xs text-text-tertiary">Command</label>
                  <input value={hcCommand} onChange={(e) => setHcCommand(e.target.value)} className="input-field mt-1 font-mono text-xs" placeholder="cat /tmp/healthy" />
                </div>
              )}
            </div>
            <div className="flex items-center gap-4 flex-wrap">
              <div>
                <label className="text-xs text-text-tertiary">Initial Delay (s)</label>
                <input type="number" min="0" value={hcInitialDelay} onChange={(e) => setHcInitialDelay(e.target.value)} className="input-field w-20 mt-1" />
              </div>
              <div>
                <label className="text-xs text-text-tertiary">Period (s)</label>
                <input type="number" min="1" value={hcPeriod} onChange={(e) => setHcPeriod(e.target.value)} className="input-field w-20 mt-1" />
              </div>
              <div>
                <label className="text-xs text-text-tertiary">Timeout (s)</label>
                <input type="number" min="1" value={hcTimeout} onChange={(e) => setHcTimeout(e.target.value)} className="input-field w-20 mt-1" />
              </div>
              <div>
                <label className="text-xs text-text-tertiary">Failure Threshold</label>
                <input type="number" min="1" value={hcFailureThreshold} onChange={(e) => setHcFailureThreshold(e.target.value)} className="input-field w-20 mt-1" />
              </div>
            </div>
          </div>
        )}
      </div>

      <div>
        <div className="flex items-center justify-between mb-2">
          <label className="label">Volumes</label>
          <button type="button" onClick={() => setVolumes(prev => [...prev, { name: '', mountPath: '', claimName: '' }])} className="text-xs text-text-primary hover:underline underline-offset-4">+ Add</button>
        </div>
        <p className="text-[11px] text-text-tertiary mb-2">
          Mount existing PersistentVolumeClaims into the container.
        </p>
        {volumes.map((v, i) => (
          <div key={i} className="flex gap-2 mb-2">
            <input value={v.name} onChange={e => { const u = [...volumes]; u[i] = { ...v, name: e.target.value }; setVolumes(u) }} placeholder="volume name" className="input-field flex-1 font-mono text-xs" />
            <input value={v.mountPath} onChange={e => { const u = [...volumes]; u[i] = { ...v, mountPath: e.target.value }; setVolumes(u) }} placeholder="/data" className="input-field flex-1 font-mono text-xs" />
            <input value={v.claimName} onChange={e => { const u = [...volumes]; u[i] = { ...v, claimName: e.target.value }; setVolumes(u) }} placeholder="pvc-name" className="input-field flex-1 font-mono text-xs" />
            <button type="button" onClick={() => setVolumes(prev => prev.filter((_, j) => j !== i))} className="text-text-tertiary hover:text-status-failed text-xs px-2">&times;</button>
          </div>
        ))}
      </div>

      {Object.keys(envConfigs).length > 0 && (
        <div>
          <label className="label">Per-Environment Config</label>
          <div className="space-y-3">
            {Object.entries(envConfigs).map(([envName, cfg]) => (
              <div key={envName} className="rounded-lg border border-border bg-surface-1 p-3">
                <span className="text-sm font-mono text-text-primary">{envName}</span>
                <div className="mt-3 mb-2 p-2.5 rounded-md border border-border-hover bg-surface-4">
                  <label className="text-xs font-medium text-text-primary">Image Tag</label>
                  <div className="flex flex-col sm:flex-row gap-2 mt-1.5">
                    <div className="flex-1 min-w-0">
                      <ImageRepositoryInput
                        secretName={pullSecrets[0]}
                        value={cfg.imageRepo}
                        onChange={v => setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], imageRepo: v } }))}
                        className="input-field w-full font-mono text-xs"
                        placeholder={imageRepo || 'repository (inherits from app)'}
                      />
                    </div>
                    <div className="w-full sm:w-44">
                      {/* Tags come from this environment's own repository when it overrides
                          one, and from the app's otherwise -- which is what the field
                          inherits when left blank. */}
                      <ImageTagInput
                        secretName={pullSecrets[0]}
                        repository={cfg.imageRepo || imageRepo}
                        value={cfg.imageTag}
                        onChange={v => setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], imageTag: v } }))}
                        className="input-field w-full font-mono text-xs"
                        placeholder={app.spec?.image?.tag || 'tag (inherits)'}
                      />
                    </div>
                  </div>
                </div>
                <div className="mt-2 mb-2 p-2.5 rounded-md border border-border bg-surface-2">
                  <div className="flex items-center justify-between mb-1">
                    <label className="text-xs font-medium text-text-secondary">Domains</label>
                    <div className="flex items-center gap-3">
                      <label className="flex items-center gap-1.5 cursor-pointer">
                        <input
                          type="checkbox"
                          checked={cfg.tls}
                          onChange={e => setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], tls: e.target.checked } }))}
                          className="w-3.5 h-3.5 rounded border-border bg-surface-1 text-text-primary focus:ring-accent/20"
                        />
                        <span className="text-[10px] text-text-secondary">TLS</span>
                      </label>
                      {cfg.tls && (
                        <select
                          value={cfg.clusterIssuer}
                          onChange={e => setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], clusterIssuer: e.target.value } }))}
                          className="input-field !py-1 !text-[10px] w-44"
                          title="Certificate provider for this environment. Inherit uses the app-level selection."
                        >
                          <option value="">Inherit</option>
                          {sslProviders.map(p => (
                            <option key={p.name} value={p.name}>{p.name}</option>
                          ))}
                        </select>
                      )}
                      <button
                        type="button"
                        onClick={() => setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], domains: [...prev[envName].domains, ''] } }))}
                        className="text-[10px] text-text-primary hover:underline underline-offset-4"
                      >+ Add Domain</button>
                    </div>
                  </div>
                  {cfg.domains.length === 0 && (
                    <p className="text-[10px] text-text-tertiary">
                      {appDomain
                        ? `Falls back to the app-level domain: ${appDomain}`
                        : 'No domain configured — this environment gets no ingress unless a domain template is set.'}
                    </p>
                  )}
                  {cfg.domains.map((d, di) => {
                    const ports = envServicePorts[envName] || []
                    const defaultPort = ports.find(p => p.name === 'http') || ports[0]
                    const chosen = cfg.domainPorts[d] || ''
                    const portError = domainPortErrors[`${envName}/${d}`]
                    return (
                    <div key={di} className="mb-1.5">
                    <div className="flex gap-2 items-center">
                      <input
                        value={d}
                        onChange={e => {
                          const updated = [...cfg.domains]
                          updated[di] = e.target.value
                          // The port choice is keyed by domain, so it moves with the rename.
                          const dp = { ...cfg.domainPorts }
                          if (dp[d] !== undefined) { dp[e.target.value] = dp[d]; delete dp[d] }
                          setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], domains: updated, domainPorts: dp } }))
                        }}
                        className="input-field flex-1 font-mono text-xs"
                        placeholder={`${envName}.example.com`}
                      />
                      {ports.length > 1 && (
                        <select
                          value={chosen}
                          onChange={e => setEnvConfigs(prev => ({ ...prev, [envName]: {
                            ...prev[envName],
                            domainPorts: { ...prev[envName].domainPorts, [d]: e.target.value },
                            domainPortsTouched: true,
                          } }))}
                          className={`input-field !py-1 !text-[10px] w-40 ${portError ? '!border-status-failed' : ''}`}
                          title="Service port this domain is routed to"
                          aria-label={`Service port for ${d || 'this domain'}`}
                        >
                          <option value="">Default{defaultPort ? ` (${defaultPort.name}${defaultPort.port ? ` · ${defaultPort.port}` : ''})` : ''}</option>
                          {ports.map(p => (
                            <option key={p.name} value={p.name}>{p.name}{p.port ? ` · ${p.port}` : ''}</option>
                          ))}
                          {chosen && !ports.some(p => p.name === chosen) && (
                            <option value={chosen}>{chosen} (missing)</option>
                          )}
                        </select>
                      )}
                      <button
                        type="button"
                        onClick={() => {
                          const updated = cfg.domains.filter((_, j) => j !== di)
                          setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], domains: updated, domainPortsTouched: prev[envName].domainPortsTouched || !!prev[envName].domainPorts[d] } }))
                        }}
                        className="text-text-tertiary hover:text-status-failed text-xs px-1"
                      >&times;</button>
                    </div>
                    {portError && <p className="text-[10px] text-status-failed mt-0.5">{portError}</p>}
                    </div>
                    )
                  })}
                </div>
                <div className="mt-2 mb-2 p-2.5 rounded-md border border-border bg-surface-2">
                  <div className="flex items-center justify-between mb-1">
                    <label className="text-xs font-medium text-text-secondary">Redirect Domains</label>
                    <button
                      type="button"
                      onClick={() => setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], redirectDomains: [...prev[envName].redirectDomains, ''] } }))}
                      className="text-[10px] text-text-primary hover:underline underline-offset-4"
                    >+ Add Redirect</button>
                  </div>
                  <p className="text-[10px] text-text-tertiary mb-1.5">Domains that 301-redirect to the primary domain. Works with Traefik and NGINX.</p>
                  {cfg.redirectDomains.length === 0 && (
                    <p className="text-[10px] text-text-tertiary">No redirect domains configured</p>
                  )}
                  {cfg.redirectDomains.map((d, di) => (
                    <div key={di} className="flex gap-2 items-center mb-1.5">
                      <span className="text-text-tertiary text-xs">↳</span>
                      <input
                        value={d}
                        onChange={e => {
                          const updated = [...cfg.redirectDomains]
                          updated[di] = e.target.value
                          setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], redirectDomains: updated } }))
                        }}
                        className="input-field flex-1 font-mono text-xs"
                        placeholder="example.com → redirects to primary"
                      />
                      <button
                        type="button"
                        onClick={() => {
                          const updated = cfg.redirectDomains.filter((_, j) => j !== di)
                          setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], redirectDomains: updated } }))
                        }}
                        className="text-text-tertiary hover:text-status-failed text-xs px-1"
                      >&times;</button>
                    </div>
                  ))}
                  {cfg.redirectDomains.length > 0 && (
                    <div className="mt-1.5">
                      <label className="text-[10px] text-text-tertiary">Redirect Target</label>
                      <input
                        value={cfg.redirectTarget}
                        onChange={e => setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], redirectTarget: e.target.value } }))}
                        className="input-field w-full font-mono text-xs mt-0.5"
                        placeholder={cfg.domains[0] || 'www.example.com (defaults to first domain)'}
                      />
                    </div>
                  )}
                </div>
                <div className="mt-2 flex items-center gap-4 flex-wrap">
                  <div>
                    <label className="text-xs text-text-tertiary">Pod Size</label>
                    <select
                      value={cfg.podSize}
                      onChange={e => setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], podSize: e.target.value } }))}
                      className="input-field w-64 mt-1"
                    >
                      <option value="">Custom / Default</option>
                      {podSizes?.items?.map((s: any) => (
                        <option key={s.name} value={s.name}>{s.name} ({s.cpu}/{s.memory} → {s.cpuLimit}/{s.memoryLimit})</option>
                      ))}
                    </select>
                  </div>
                  {!cfg.podSize && (
                  <div className="w-full mt-2 grid grid-cols-2 sm:grid-cols-4 gap-2">
                    <div>
                      <label className="text-[10px] text-text-tertiary">CPU Request</label>
                      <input
                        value={cfg.cpuRequest}
                        onChange={e => setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], cpuRequest: e.target.value } }))}
                        className="input-field font-mono text-xs mt-0.5"
                        placeholder="100m"
                      />
                    </div>
                    <div>
                      <label className="text-[10px] text-text-tertiary">CPU Limit</label>
                      <input
                        value={cfg.cpuLimit}
                        onChange={e => setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], cpuLimit: e.target.value } }))}
                        className="input-field font-mono text-xs mt-0.5"
                        placeholder="500m"
                      />
                    </div>
                    <div>
                      <label className="text-[10px] text-text-tertiary">Memory Request</label>
                      <input
                        value={cfg.memoryRequest}
                        onChange={e => setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], memoryRequest: e.target.value } }))}
                        className="input-field font-mono text-xs mt-0.5"
                        placeholder="128Mi"
                      />
                    </div>
                    <div>
                      <label className="text-[10px] text-text-tertiary">Memory Limit</label>
                      <input
                        value={cfg.memoryLimit}
                        onChange={e => setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], memoryLimit: e.target.value } }))}
                        className="input-field font-mono text-xs mt-0.5"
                        placeholder="256Mi"
                      />
                    </div>
                    <div className="col-span-2 sm:col-span-4 flex flex-wrap gap-1.5">
                      {[
                        { label: 'Small', cpu: '100m', cpuL: '250m', mem: '128Mi', memL: '256Mi' },
                        { label: 'Medium', cpu: '250m', cpuL: '500m', mem: '256Mi', memL: '512Mi' },
                        { label: 'Large', cpu: '500m', cpuL: '1000m', mem: '512Mi', memL: '1Gi' },
                        { label: 'XLarge', cpu: '1000m', cpuL: '2000m', mem: '1Gi', memL: '2Gi' },
                      ].map(preset => (
                        <button
                          key={preset.label}
                          type="button"
                          onClick={() => setEnvConfigs(prev => ({
                            ...prev,
                            [envName]: { ...prev[envName], cpuRequest: preset.cpu, cpuLimit: preset.cpuL, memoryRequest: preset.mem, memoryLimit: preset.memL }
                          }))}
                          className="text-[10px] px-2 py-0.5 rounded bg-surface-2 text-text-tertiary hover:text-text-primary hover:bg-surface-4 transition-colors"
                        >
                          {preset.label}
                        </button>
                      ))}
                    </div>
                  </div>
                  )}
                  <div>
                    <label className="text-xs text-text-tertiary">Replicas</label>
                    <input
                      type="number" min="0" value={cfg.replicas}
                      onChange={e => setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], replicas: Number.parseInt(e.target.value) || 0 } }))}
                      className="input-field w-20 mt-1"
                    />
                  </div>
                  <label className="flex items-center gap-2 cursor-pointer mt-5">
                    <input
                      type="checkbox" checked={cfg.autoscaleEnabled}
                      onChange={e => setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], autoscaleEnabled: e.target.checked } }))}
                      className="w-4 h-4 rounded border-border bg-surface-1 text-text-primary focus:ring-accent/20"
                    />
                    <span className="text-xs text-text-secondary">Autoscale</span>
                  </label>
                  {cfg.autoscaleEnabled && (
                    <>
                      <div>
                        <label className="text-xs text-text-tertiary">Min</label>
                        <input
                          type="number" min="1" value={cfg.minReplicas}
                          onChange={e => setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], minReplicas: Number.parseInt(e.target.value) || 1 } }))}
                          className="input-field w-16 mt-1"
                        />
                      </div>
                      <div>
                        <label className="text-xs text-text-tertiary">Max</label>
                        <input
                          type="number" min="1" value={cfg.maxReplicas}
                          onChange={e => setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], maxReplicas: Number.parseInt(e.target.value) || 1 } }))}
                          className="input-field w-16 mt-1"
                        />
                      </div>
                      <div>
                        <label className="text-xs text-text-tertiary">CPU %</label>
                        <input
                          type="number" min="1" max="100" value={cfg.targetCPU}
                          onChange={e => setEnvConfigs(prev => ({ ...prev, [envName]: { ...prev[envName], targetCPU: Number.parseInt(e.target.value) || 80 } }))}
                          className="input-field w-20 mt-1"
                        />
                      </div>
                    </>
                  )}
                </div>
              </div>
            ))}
          </div>
        </div>
      )}

      {/* Scale to zero, below the environments it applies to and folded away until it is
          switched on. Open, this ran to a hundred lines of prose on a page that is long
          already; the explanations that carry a real consequence are kept, the rest are
          gone. */}
      <details open={sleepEnabled} className="rounded-lg border border-border bg-surface-1 p-3">
        <summary className="text-xs text-text-secondary cursor-pointer">
          Scale to zero
          <span className="text-text-quaternary ml-2">
            {sleepEnabled
              ? `${autoSleep ? `idle ${sleepTimeout}` : 'manual'}${wakeOnTraffic ? ', wakes on request' : ''}`
              : 'off'}
          </span>
        </summary>

        <div className="mt-3 space-y-3">
          <label className="flex items-center gap-2 cursor-pointer">
            <input
              type="checkbox"
              checked={sleepEnabled}
              onChange={(e) => setSleepEnabled(e.target.checked)}
              className="w-4 h-4 rounded border-border bg-surface-1 text-text-primary focus:ring-accent/20"
            />
            <span className="text-xs text-text-secondary">
              Allow this app to scale to zero
              <span className="text-text-tertiary"> — on its own this changes nothing. Choose below when it sleeps and wakes.</span>
            </span>
          </label>

          {sleepEnabled && (
            <div className="ml-6 space-y-3">
              <div className="flex flex-wrap items-center gap-x-6 gap-y-2">
                <label className="flex items-center gap-2 cursor-pointer">
                  <input
                    type="checkbox"
                    checked={autoSleep}
                    onChange={(e) => setAutoSleep(e.target.checked)}
                    className="w-4 h-4 rounded border-border bg-surface-1 text-text-primary focus:ring-accent/20"
                  />
                  <span className="text-xs text-text-secondary">Sleep when idle</span>
                </label>
                <label className="flex items-center gap-2 cursor-pointer">
                  <input
                    type="checkbox"
                    checked={wakeOnTraffic}
                    onChange={(e) => setWakeOnTraffic(e.target.checked)}
                    className="w-4 h-4 rounded border-border bg-surface-1 text-text-primary focus:ring-accent/20"
                  />
                  <span className="text-xs text-text-secondary">Wake on the next request</span>
                </label>
              </div>

              {autoSleep && (
                <div className="flex flex-wrap items-end gap-3">
                  <div>
                    <label className="text-[11px] text-text-tertiary">Idle for</label>
                    <select value={sleepTimeout} onChange={(e) => setSleepTimeout(e.target.value)} className="input-field text-xs w-32 mt-1">
                      {['5m', '15m', '30m', '1h', '2h', '6h', '12h', '24h'].map(v => (
                        <option key={v} value={v}>{v}</option>
                      ))}
                    </select>
                  </div>
                  <div>
                    <label className="text-[11px] text-text-tertiary">Stay up at least</label>
                    <select value={minAwake} onChange={(e) => setMinAwake(e.target.value)} className="input-field text-xs w-32 mt-1">
                      {['1m', '5m', '15m', '30m'].map(v => (
                        <option key={v} value={v}>{v}</option>
                      ))}
                    </select>
                  </div>
                  {/* Kept because it is the one thing that silently does nothing: with no
                      request metric Vesta cannot tell idle from unmeasured, and refuses to
                      guess. The reason it gives is on the overview tab. */}
                  <p className="text-[11px] text-text-tertiary flex-1 min-w-[16rem]">
                    Needs Prometheus. Without a request metric this does nothing, and says so
                    on the overview tab.
                  </p>
                </div>
              )}

              {wakeOnTraffic && (
                <div className="max-w-lg">
                  <label className="text-[11px] text-text-tertiary">Paths that should not wake it</label>
                  <textarea
                    value={noWakePaths}
                    onChange={(e) => setNoWakePaths(e.target.value)}
                    rows={2}
                    className="input-field font-mono text-xs w-full mt-1"
                    placeholder={'/healthz\n/internal/*'}
                  />
                  <p className="text-[11px] text-text-tertiary mt-1">
                    One per line, trailing * for a prefix. Health check paths are excluded by
                    default; setting this replaces that list. Listing / turns waking off
                    entirely.
                  </p>
                </div>
              )}
            </div>
          )}
        </div>
      </details>

      {(registrySecrets?.items?.length ?? 0) > 0 && (
        <div>
          <label className="label mb-2">Image Pull Secrets (app-level override)</label>
          <p className="text-[11px] text-text-tertiary mb-2">
            Project-level credentials are inherited automatically. Only add here to override.
          </p>
          <div className="flex flex-wrap gap-1.5 mb-2">
            {pullSecrets.map(name => (
              <span key={name} className="inline-flex items-center gap-1.5 text-[11px] font-mono bg-surface-3 text-text-secondary px-2 py-1 rounded">
                {name}
                <button type="button" onClick={() => setPullSecrets(prev => prev.filter(n => n !== name))} className="text-text-tertiary hover:text-status-failed">&times;</button>
              </span>
            ))}
          </div>
          {(registrySecrets?.items?.filter((s: any) => !pullSecrets.includes(s.name))?.length ?? 0) > 0 && (
            <select
              value=""
              onChange={(e) => { if (e.target.value) setPullSecrets(prev => [...prev, e.target.value]) }}
              className="input-field text-xs w-48"
            >
              <option value="">+ Add pull secret</option>
              {registrySecrets?.items?.filter((s: any) => !pullSecrets.includes(s.name)).map((s: any) => (
                <option key={s.name} value={s.name}>{s.name} ({s.registry})</option>
              ))}
            </select>
          )}
        </div>
      )}

      {/* Git Source */}
      <div className="space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <label className="label mb-0">Git Source</label>
          {!gitRepo && (
            <button type="button" onClick={() => setGitRepo('org/repo')} className="text-xs text-text-primary hover:underline underline-offset-4">+ Link Repository</button>
          )}
        </div>
        {gitRepo && (
          <div className="rounded-lg border border-border bg-surface-1 p-4 space-y-3">
            <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
              <div>
                <label className="text-xs text-text-tertiary mb-1 block">Provider</label>
                <select value={gitProvider} onChange={e => setGitProvider(e.target.value)} className="input-field text-xs w-full">
                  <option value="github">GitHub</option>
                  <option value="gitlab">GitLab</option>
                  <option value="bitbucket">Bitbucket</option>
                </select>
              </div>
              <div className="sm:col-span-2">
                <label className="text-xs text-text-tertiary mb-1 block">Repository</label>
                {repos.length > 0 ? (
                  <div className="space-y-1.5">
                    <select
                      value={gitRepo}
                      onChange={e => { setGitRepo(e.target.value); setGitBranch('') }}
                      className="input-field font-mono text-xs w-full"
                    >
                      <option value="">Select repository</option>
                      {repos.map(r => (
                        <option key={r.full_name} value={r.full_name}>
                          {r.full_name}{r.private ? ' 🔒' : ''}
                        </option>
                      ))}
                      {gitRepo && !repos.find(r => r.full_name === gitRepo) && (
                        <option value={gitRepo}>{gitRepo}</option>
                      )}
                    </select>
                    {ghStatus?.configured && ghStatus.appSlug && (
                      <a
                        href={ghStatus.ownerType === 'Organization'
                          ? `https://github.com/organizations/${ghStatus.ownerLogin}/settings/installations`
                          : `https://github.com/settings/installations`
                        }
                        target="_blank"
                        rel="noopener noreferrer"
                        className="inline-flex items-center gap-1 text-[10px] text-text-primary hover:underline"
                      >
                        <svg className="w-3 h-3" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
                          <path strokeLinecap="round" strokeLinejoin="round" d="M12 4v16m8-8H4" />
                        </svg>
                        Add more repositories
                      </a>
                    )}
                  </div>
                ) : (
                  <input value={gitRepo} onChange={e => setGitRepo(e.target.value)} className="input-field font-mono text-xs w-full" placeholder="org/repo-name" />
                )}
              </div>
            </div>
            <div className={`grid ${ghStatus?.configured ? 'grid-cols-1 sm:grid-cols-2' : 'grid-cols-1 sm:grid-cols-3'} gap-3`}>
              <div>
                <label className="text-xs text-text-tertiary mb-1 block">Branch</label>
                <BranchPicker
                  repository={gitRepo}
                  provider={gitProvider}
                  host={app.spec?.git?.host}
                  connectionId={app.spec?.git?.connectionId}
                  value={gitBranch}
                  onChange={setGitBranch}
                />
              </div>
              {/* Gated on whether a connection covers THIS repository, not on whether the
                  instance happens to have a GitHub App configured. An app pointing at
                  GitLab needs its own credential even where a GitHub App exists, and a
                  token set here overrides the connection's for every build. */}
              {!app.spec?.git?.connectionId && (
                <div>
                  <label className="text-xs text-text-tertiary mb-1 block">Token Secret</label>
                  <input value={gitTokenSecret} onChange={e => setGitTokenSecret(e.target.value)} className="input-field font-mono text-xs w-full" placeholder="github-token" />
                  <p className="text-[10px] text-text-tertiary mt-0.5">
                    No connection covers this repository, so cloning needs a secret with key &quot;token&quot;.
                  </p>
                </div>
              )}
              <div className="flex items-end pb-1">
                <label className="flex items-center gap-2 cursor-pointer">
                  <input type="checkbox" checked={gitAutoDeploy} onChange={e => setGitAutoDeploy(e.target.checked)} className="w-4 h-4 rounded border-border bg-surface-1 text-text-primary focus:ring-accent/20" />
                  <span className="text-xs text-text-secondary">Auto-deploy on push</span>
                </label>
              </div>
            </div>
            <div className="flex items-center justify-between pt-1">
              <button type="button" onClick={() => { setGitRepo(''); setGitBranch(''); setGitAutoDeploy(false); setGitTokenSecret('') }} className="text-xs text-status-failed hover:text-red-300">Unlink Repository</button>
            </div>
          </div>
        )}
      </div>

      {/* Build Strategy */}
      <div className="space-y-3">
        <label className="label">Build Strategy</label>
        <div className="grid grid-cols-2 sm:grid-cols-5 gap-2">
          {[
            { value: '', label: 'None', desc: 'Pre-built image' },
            { value: 'dockerfile', label: 'Dockerfile', desc: 'Kaniko build' },
            { value: 'nixpacks', label: 'Nixpacks', desc: 'Auto-detect' },
            { value: 'buildpacks', label: 'Buildpacks', desc: 'Cloud Native' },
            { value: 'image', label: 'Image Only', desc: 'No build' },
          ].map(opt => (
            <button
              key={opt.value}
              type="button"
              onClick={() => setBuildStrategy(opt.value)}
              className={`p-2.5 rounded-lg border text-center transition-all ${
 buildStrategy === opt.value
 ? 'border-accent bg-surface-4 text-text-primary'
 : 'border-border bg-surface-1 text-text-secondary hover:border-text-tertiary'
 }`}
            >
              <div className="text-xs font-mono font-medium">{opt.label}</div>
              <div className="text-[10px] text-text-tertiary mt-0.5">{opt.desc}</div>
            </button>
          ))}
        </div>
        {buildStrategy === 'dockerfile' && (
          <div>
            <label className="text-xs text-text-tertiary mb-1 block">Dockerfile Path</label>
            <input value={buildDockerfile} onChange={e => setBuildDockerfile(e.target.value)} className="input-field font-mono text-xs w-48" placeholder="Dockerfile" />
          </div>
        )}
      </div>

      <div>
        <div className="flex items-center justify-between mb-2">
          <label className="label">Ingress Annotations</label>
          <button type="button" onClick={() => setIngressAnnotations(prev => [...prev, { key: '', value: '' }])} className="text-xs text-text-primary hover:underline underline-offset-4">+ Add</button>
        </div>
        {ingressAnnotations.map((a, i) => {
          // The issuer has a dedicated control. Typed here it would be dropped on save,
          // so say so at the field rather than letting the server reject the whole form.
          const isIssuerKey = a.key.trim() === CLUSTER_ISSUER_ANNOTATION
          return (
            <div key={i} className="mb-2">
              <div className="flex gap-2">
                <input
                  value={a.key}
                  onChange={e => { const u = [...ingressAnnotations]; u[i].key = e.target.value; setIngressAnnotations(u) }}
                  placeholder="traefik.ingress.kubernetes.io/body-size"
                  className={`input-field flex-1 font-mono text-xs ${isIssuerKey ? '!border-status-failed/60' : ''}`}
                  aria-invalid={isIssuerKey}
                />
                <input value={a.value} onChange={e => { const u = [...ingressAnnotations]; u[i].value = e.target.value; setIngressAnnotations(u) }} placeholder="10MB" className="input-field flex-1 text-xs" />
                <button type="button" onClick={() => setIngressAnnotations(prev => prev.filter((_, j) => j !== i))} className="text-text-tertiary hover:text-status-failed text-xs px-2">&times;</button>
              </div>
              {isIssuerKey && (
                <p className="text-[10px] text-status-failed mt-1">
                  Use the certificate provider selector above, or set it to “Custom — managed by ingress annotations”.
                </p>
              )}
            </div>
          )
        })}
      </div>

      <div>
        <div className="flex items-center justify-between mb-2">
          <label className="label">Custom Labels</label>
          <button type="button" onClick={() => setLabels(prev => [...prev, { key: '', value: '' }])} className="text-xs text-text-primary hover:underline underline-offset-4">+ Add</button>
        </div>
        {labels.map((l, i) => (
          <div key={i} className="flex gap-2 mb-2">
            <input value={l.key} onChange={e => { const u = [...labels]; u[i].key = e.target.value; setLabels(u) }} placeholder="key" className="input-field flex-1 font-mono text-xs" />
            <input value={l.value} onChange={e => { const u = [...labels]; u[i].value = e.target.value; setLabels(u) }} placeholder="value" className="input-field flex-1 text-xs" />
            <button type="button" onClick={() => setLabels(prev => prev.filter((_, j) => j !== i))} className="text-text-tertiary hover:text-status-failed text-xs px-2">&times;</button>
          </div>
        ))}
      </div>

      <div>
        <div className="flex items-center justify-between mb-2">
          <label className="label">Custom Annotations</label>
          <button type="button" onClick={() => setAnnotations(prev => [...prev, { key: '', value: '' }])} className="text-xs text-text-primary hover:underline underline-offset-4">+ Add</button>
        </div>
        {annotations.map((a, i) => (
          <div key={i} className="flex gap-2 mb-2">
            <input value={a.key} onChange={e => { const u = [...annotations]; u[i].key = e.target.value; setAnnotations(u) }} placeholder="key" className="input-field flex-1 font-mono text-xs" />
            <input value={a.value} onChange={e => { const u = [...annotations]; u[i].value = e.target.value; setAnnotations(u) }} placeholder="value" className="input-field flex-1 text-xs" />
            <button type="button" onClick={() => setAnnotations(prev => prev.filter((_, j) => j !== i))} className="text-text-tertiary hover:text-status-failed text-xs px-2">&times;</button>
          </div>
        ))}
      </div>

      <div className="flex items-center gap-3 pt-1">
        <button type="submit" disabled={mutation.isPending || hasServicePortErrors || hasDomainPortErrors} className="btn-primary">
          {mutation.isPending ? 'Saving...' : 'Save Changes'}
        </button>
        <button type="button" onClick={onClose} className="btn-ghost">Cancel</button>
        {hasServicePortErrors && (
          <span className="text-xs text-status-failed">Fix the service port errors above to save.</span>
        )}
        {!hasServicePortErrors && hasDomainPortErrors && (
          <span className="text-xs text-status-failed">A domain points at a service port that no longer exists.</span>
        )}
      </div>
      {mutation.isError && (
        <p className="text-status-failed text-xs">{(mutation.error as Error).message}</p>
      )}
    </form>
  )
}

function AppCronjobs({ appId, app, environments }: { appId: string; app: any; environments: string[] }) {
  const queryClient = useQueryClient()
  const [showAdd, setShowAdd] = useState(false)
  const [editingIndex, setEditingIndex] = useState<number | null>(null)
  const [name, setName] = useState('')
  const [schedule, setSchedule] = useState('')
  const [command, setCommand] = useState('')
  const [size, setSize] = useState('')
  const [restartPolicy, setRestartPolicy] = useState('OnFailure')
  const [backoffLimit, setBackoffLimit] = useState('')
  const [enabled, setEnabled] = useState(true)
  const [envOverrides, setEnvOverrides] = useState<{ name: string; enabled: boolean; schedule: string }[]>([])
  const [triggerEnv, setTriggerEnv] = useState(environments[0] || '')

  const { data: podSizes } = useQuery({
    queryKey: ['podSizes'],
    queryFn: () => api.listPodSizes(),
  })

  const { data: cronJobStatuses } = useQuery({
    queryKey: ['cronJobStatuses', appId],
    queryFn: () => api.getCronJobStatuses(appId),
    refetchInterval: 15000,
  })

  const triggerMutation = useMutation({
    mutationFn: ({ name, env }: { name: string; env: string }) => api.triggerCronJob(appId, name, env),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['cronJobStatuses', appId] })
    },
  })

  const cronjobs: any[] = app.spec?.cronjobs || []

  const mutation = useMutation({
    mutationFn: (newCronjobs: any[]) => api.updateApp(appId, { cronjobs: newCronjobs }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['app', appId] })
      resetForm()
    },
  })

  const resetForm = () => {
    setShowAdd(false)
    setEditingIndex(null)
    setName('')
    setSchedule('')
    setCommand('')
    setSize('')
    setRestartPolicy('OnFailure')
    setBackoffLimit('')
    setEnabled(true)
    setEnvOverrides([])
  }

  const startEdit = (i: number) => {
    const cj = cronjobs[i]
    setEditingIndex(i)
    setShowAdd(true)
    setName(cj.name || '')
    setSchedule(cj.schedule || '')
    setCommand(cj.command || '')
    setSize(cj.resources?.size || '')
    setRestartPolicy(cj.restartPolicy || 'OnFailure')
    setBackoffLimit(cj.backoffLimit != null ? String(cj.backoffLimit) : '')
    setEnabled(cj.enabled !== false)
    setEnvOverrides((cj.environments || []).map((e: any) => ({
      name: e.name || '',
      enabled: e.enabled !== false,
      schedule: e.schedule || '',
    })))
  }

  const validateCronSchedule = (s: string): boolean => {
    const parts = s.trim().split(/\s+/)
    if (parts.length !== 5) return false
    const ranges = [
      [0, 59], // minute
      [0, 23], // hour
      [1, 31], // day of month
      [1, 12], // month
      [0, 7],  // day of week
    ]
    return parts.every((part, i) => {
      // Handle comma-separated values
      return part.split(',').every(segment => {
        // Handle step values: */5, 1-30/2, etc.
        const [range, step] = segment.split('/')
        if (step !== undefined && (step === '' || isNaN(Number(step)) || Number(step) < 1)) return false
        if (range === '*') return true
        // Handle ranges: 1-5
        if (range.includes('-')) {
          const [start, end] = range.split('-')
          return !isNaN(Number(start)) && !isNaN(Number(end)) &&
            Number(start) >= ranges[i][0] && Number(end) <= ranges[i][1]
        }
        // Single value
        return !isNaN(Number(range)) && Number(range) >= ranges[i][0] && Number(range) <= ranges[i][1]
      })
    })
  }

  const scheduleValid = !schedule || validateCronSchedule(schedule)

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault()
    if (!name || !schedule || !command) return
    if (!validateCronSchedule(schedule)) return
    const entry: any = {
      name,
      schedule,
      command,
      ...(!enabled && { enabled: false }),
      ...(size && { resources: { size } }),
      restartPolicy,
      ...(backoffLimit !== '' && { backoffLimit: Number(backoffLimit) }),
      ...(envOverrides.length > 0 && {
        environments: envOverrides.filter(eo => eo.name).map(eo => ({
          name: eo.name,
          ...(!eo.enabled && { enabled: false }),
          ...(eo.schedule && { schedule: eo.schedule }),
        })),
      }),
    }
    const updated = [...cronjobs]
    if (editingIndex !== null) {
      updated[editingIndex] = entry
    } else {
      updated.push(entry)
    }
    mutation.mutate(updated)
  }

  const handleDelete = (i: number) => {
    if (!confirm(`Delete cron job "${cronjobs[i].name}"?`)) return
    const updated = cronjobs.filter((_: any, j: number) => j !== i)
    mutation.mutate(updated)
  }

  // Disabling keeps the cron job (and its run history) around — the operator
  // suspends it in the cluster instead of deleting it.
  const handleToggleEnabled = (i: number) => {
    const updated = cronjobs.map((cj: any, j: number) =>
      j === i ? { ...cj, enabled: cj.enabled === false } : cj
    )
    mutation.mutate(updated)
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <p className="text-sm text-text-secondary">
            {cronjobs.length} cron job{cronjobs.length !== 1 ? 's' : ''}
            {cronjobs.filter((cj: any) => cj.enabled === false).length > 0 && (
              <span className="text-text-tertiary"> · {cronjobs.filter((cj: any) => cj.enabled === false).length} disabled</span>
            )}
          </p>
          <p className="text-xs text-text-tertiary mt-0.5">Scheduled tasks that run using the same image and secrets as the app. Disabling one suspends it without deleting its history.</p>
        </div>
        {!showAdd && (
          <button onClick={() => { resetForm(); setShowAdd(true) }} className="btn-primary">
            <span className="flex items-center gap-2">
              <svg className="w-4 h-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
                <path strokeLinecap="round" strokeLinejoin="round" d="M12 4v16m8-8H4" />
              </svg>
              Add Cron Job
            </span>
          </button>
        )}
      </div>

      {showAdd && (
        <form onSubmit={handleSubmit} className="card p-5 space-y-4">
          <h3 className="section-title">{editingIndex !== null ? 'Edit Cron Job' : 'Add Cron Job'}</h3>
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-4">
            <div>
              <label className="label">Name</label>
              <input value={name} onChange={e => setName(e.target.value)} placeholder="cleanup" className="input-field font-mono text-xs" required disabled={editingIndex !== null} />
            </div>
            <div>
              <label className="label">Schedule (cron)</label>
              <div className="flex gap-2">
                <input value={schedule} onChange={e => setSchedule(e.target.value)} placeholder="*/5 * * * *" className={`input-field font-mono text-xs flex-1 ${schedule && !scheduleValid ? 'border-status-failed/50 focus:border-status-failed/50 focus:ring-status-failed/10' : ''}`} required />
                <select
                  value=""
                  onChange={e => { if (e.target.value) setSchedule(e.target.value) }}
                  className="input-field text-xs w-auto flex-shrink-0"
                >
                  <option value="">Presets</option>
                  <option value="* * * * *">Every minute</option>
                  <option value="*/5 * * * *">Every 5 min</option>
                  <option value="*/15 * * * *">Every 15 min</option>
                  <option value="*/30 * * * *">Every 30 min</option>
                  <option value="0 * * * *">Every hour</option>
                  <option value="0 */2 * * *">Every 2 hours</option>
                  <option value="0 */6 * * *">Every 6 hours</option>
                  <option value="0 */12 * * *">Every 12 hours</option>
                  <option value="0 0 * * *">Daily (midnight)</option>
                  <option value="0 2 * * *">Daily (2 AM)</option>
                  <option value="0 0 * * 1">Weekly (Mon)</option>
                  <option value="0 0 1 * *">Monthly (1st)</option>
                </select>
              </div>
              {schedule && !scheduleValid && (
                <p className="text-[11px] text-status-failed mt-1">Invalid cron expression. Use: min hour day month weekday (e.g. */5 * * * *)</p>
              )}
            </div>
            <div>
              <label className="label">Size</label>
              <select value={size} onChange={e => setSize(e.target.value)} className="input-field text-xs">
                <option value="">Default</option>
                {podSizes?.items?.map((s: any) => (
                  <option key={s.name} value={s.name}>{s.name} ({s.cpu}/{s.memory})</option>
                ))}
              </select>
            </div>
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-4">
            <div>
              <label className="label">Restart Policy</label>
              <select value={restartPolicy} onChange={e => setRestartPolicy(e.target.value)} className="input-field text-xs">
                <option value="OnFailure">OnFailure</option>
                <option value="Never">Never</option>
              </select>
            </div>
            <div>
              <label className="label">Backoff Limit</label>
              <input type="number" min="0" value={backoffLimit} onChange={e => setBackoffLimit(e.target.value)} placeholder="6 (default)" className="input-field font-mono text-xs" />
            </div>
            <div>
              <label className="label">Status</label>
              <label className="flex items-center gap-2 cursor-pointer h-[38px]">
                <input
                  type="checkbox"
                  checked={enabled}
                  onChange={e => setEnabled(e.target.checked)}
                  className="w-3.5 h-3.5 rounded border-border bg-surface-1 text-text-primary focus:ring-accent/20"
                />
                <span className="text-xs text-text-secondary">Enabled</span>
              </label>
              {!enabled && (
                <p className="text-[11px] text-text-tertiary mt-1">Suspended — kept but never scheduled.</p>
              )}
            </div>
          </div>
          <div>
            <label className="label">Command</label>
            <input value={command} onChange={e => setCommand(e.target.value)} placeholder="npm run cleanup" className="input-field font-mono text-xs" required />
          </div>

          {environments.length > 0 && (
            <div>
              <div className="flex items-center justify-between mb-2">
                <label className="label mb-0">Per-Environment Overrides</label>
                {environments.filter(env => !envOverrides.some(eo => eo.name === env)).length > 0 && (
                  <select
                    value=""
                    onChange={e => {
                      if (!e.target.value) return
                      setEnvOverrides(prev => [...prev, { name: e.target.value, enabled: true, schedule: '' }])
                    }}
                    className="input-field text-xs w-auto"
                  >
                    <option value="">+ Add override</option>
                    {environments.filter(env => !envOverrides.some(eo => eo.name === env)).map(env => (
                      <option key={env} value={env}>{env}</option>
                    ))}
                  </select>
                )}
              </div>
              {envOverrides.map((eo, ei) => (
                <div key={eo.name} className="flex items-center gap-3 mb-1.5 pl-2">
                  <span className="text-xs font-mono text-text-primary w-24">{eo.name}</span>
                  <label className="flex items-center gap-1.5 cursor-pointer">
                    <input
                      type="checkbox"
                      checked={eo.enabled}
                      onChange={e => {
                        const u = [...envOverrides]
                        u[ei].enabled = e.target.checked
                        setEnvOverrides(u)
                      }}
                      className="w-3.5 h-3.5 rounded border-border bg-surface-1 text-text-primary focus:ring-accent/20"
                    />
                    <span className="text-[11px] text-text-tertiary">Enabled</span>
                  </label>
                  <div className="flex-1">
                    <input
                      value={eo.schedule}
                      onChange={e => {
                        const u = [...envOverrides]
                        u[ei].schedule = e.target.value
                        setEnvOverrides(u)
                      }}
                      placeholder={`Override schedule (default: ${schedule || '...'})`}
                      className="input-field font-mono text-xs w-full"
                      disabled={!eo.enabled}
                    />
                  </div>
                  <button
                    type="button"
                    onClick={() => setEnvOverrides(prev => prev.filter((_, j) => j !== ei))}
                    className="text-text-tertiary hover:text-status-failed text-xs px-1"
                  >&times;</button>
                </div>
              ))}
            </div>
          )}

          <div className="flex gap-3 pt-1">
            <button type="submit" disabled={mutation.isPending || !name || !schedule || !command || !scheduleValid} className="btn-primary">
              {mutation.isPending ? 'Saving...' : editingIndex !== null ? 'Update' : 'Add'}
            </button>
            <button type="button" onClick={resetForm} className="btn-ghost">Cancel</button>
          </div>
          {mutation.isError && (
            <p className="text-status-failed text-xs">{(mutation.error as Error).message}</p>
          )}
        </form>
      )}

      {cronjobs.length === 0 && !showAdd && (
        <div className="card px-6 py-12 text-center">
          <div className="w-10 h-10 rounded-xl bg-surface-3 flex items-center justify-center mx-auto mb-3">
            <svg className="w-5 h-5 text-text-tertiary" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={1.5}>
              <path strokeLinecap="round" strokeLinejoin="round" d="M12 6v6h4.5m4.5 0a9 9 0 11-18 0 9 9 0 0118 0z" />
            </svg>
          </div>
          <p className="text-sm text-text-secondary">No cron jobs configured</p>
          <p className="text-xs text-text-tertiary mt-1">Add scheduled tasks that run using the same image as your app</p>
        </div>
      )}

      {cronjobs.length > 0 && (
        <div className="space-y-2">
          {cronjobs.map((cj: any, i: number) => (
            <div key={cj.name} className={`card-hover px-5 py-4 group ${cj.enabled === false ? 'opacity-60' : ''}`}>
              <div className="flex flex-wrap items-center justify-between gap-3">
                <div className="flex items-center gap-4 min-w-0">
                  <div className="w-9 h-9 rounded-lg bg-surface-3 flex items-center justify-center flex-shrink-0">
                    <svg className="w-4 h-4 text-text-tertiary" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={1.8}>
                      <path strokeLinecap="round" strokeLinejoin="round" d="M12 6v6h4.5m4.5 0a9 9 0 11-18 0 9 9 0 0118 0z" />
                    </svg>
                  </div>
                  <div className="min-w-0">
                    <div className="flex items-center gap-3">
                      <span className="text-sm font-mono text-text-primary">{cj.name}</span>
                      <span className="text-[11px] font-mono text-text-tertiary bg-surface-3 px-2 py-0.5 rounded">{cj.schedule}</span>
                      {cj.enabled === false && (
                        <span className="text-[12px] text-status-failed bg-status-failed/5 border border-status-failed/20 px-1.5 py-0.5 rounded">Disabled</span>
                      )}
                      {cj.resources?.size && (
                        <span className="text-[10px] text-text-tertiary bg-surface-3 px-1.5 py-0.5 rounded">{cj.resources.size}</span>
                      )}
                      {cj.restartPolicy === 'Never' && (
                        <span className="text-[10px] text-text-tertiary bg-surface-3 px-1.5 py-0.5 rounded">restart: Never</span>
                      )}
                      {cj.backoffLimit != null && (
                        <span className="text-[10px] text-text-tertiary bg-surface-3 px-1.5 py-0.5 rounded">backoff: {cj.backoffLimit}</span>
                      )}
                    </div>
                    <p className="text-xs font-mono text-text-secondary mt-1 truncate">{cj.command}</p>
                    {(() => {
                      const statusItems = cronJobStatuses?.items?.filter((s: any) => s.name === `${appId}-${cj.name}` || s.name?.endsWith(`-${cj.name}`)) || []
                      const lastRun = statusItems.reduce((latest: string | null, s: any) => {
                        const t = s.lastScheduleTime
                        if (!t) return latest
                        if (!latest) return t
                        return new Date(t) > new Date(latest) ? t : latest
                      }, null)
                      const totalRuns = statusItems.reduce((sum: number, s: any) => sum + (s.runCount || 0), 0)
                      return (lastRun || totalRuns > 0) ? (
                        <div className="flex items-center gap-3 mt-1.5">
                          {lastRun && (
                            <span className="text-[10px] text-text-tertiary">
                              Last ran: <span className="text-text-secondary">{new Date(lastRun).toLocaleString()}</span>
                            </span>
                          )}
                          {totalRuns > 0 && (
                            <span className="text-[10px] text-text-tertiary">
                              Total runs: <span className="text-text-secondary">{totalRuns}</span>
                            </span>
                          )}
                          {statusItems.some((s: any) => s.active > 0) && (
                            <span className="text-[10px] text-status-running font-mono">Running</span>
                          )}
                        </div>
                      ) : null
                    })()}
                    {cj.environments?.length > 0 && (
                      <div className="flex flex-wrap gap-1.5 mt-2">
                        {cj.environments.map((envOvr: any) => (
                          <span key={envOvr.name} className={`text-[10px] font-mono px-2 py-0.5 rounded border ${envOvr.enabled === false ? 'bg-status-failed/5 text-status-failed border-status-failed/20 line-through' : 'bg-surface-3 text-text-tertiary border-border/50'}`}>
                            {envOvr.name}{envOvr.enabled === false ? ' (disabled)' : ''}{envOvr.schedule ? `: ${envOvr.schedule}` : ''}
                          </span>
                        ))}
                      </div>
                    )}
                  </div>
                </div>
                <div className="flex items-center gap-2 flex-shrink-0">
                  <select
                    value={triggerEnv}
                    onChange={(e) => setTriggerEnv(e.target.value)}
                    className="input-field text-[11px] w-auto opacity-0 group-hover:opacity-100 transition-opacity py-1"
                  >
                    {environments.map(env => (
                      <option key={env} value={env}>{env}</option>
                    ))}
                  </select>
                  <button
                    onClick={() => {
                      if (confirm(`Run "${cj.name}" now in ${triggerEnv}?`))
                        triggerMutation.mutate({ name: cj.name, env: triggerEnv })
                    }}
                    disabled={triggerMutation.isPending || !triggerEnv}
                    className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors opacity-0 group-hover:opacity-100 whitespace-nowrap"
                  >
                    {triggerMutation.isPending ? 'Running...' : 'Run Now'}
                  </button>
                  <button
                    onClick={() => startEdit(i)}
                    className="text-xs text-text-tertiary hover:text-text-primary transition-colors opacity-0 group-hover:opacity-100"
                  >
                    Edit
                  </button>
                  <button
                    onClick={() => handleToggleEnabled(i)}
                    disabled={mutation.isPending}
                    title={cj.enabled === false ? 'Resume scheduling' : 'Stop scheduling without deleting'}
                    className="text-xs text-text-tertiary hover:text-text-primary transition-colors opacity-0 group-hover:opacity-100"
                  >
                    {cj.enabled === false ? 'Enable' : 'Disable'}
                  </button>
                  <button
                    onClick={() => handleDelete(i)}
                    disabled={mutation.isPending}
                    className="text-xs text-text-tertiary hover:text-status-failed transition-colors opacity-0 group-hover:opacity-100"
                  >
                    Delete
                  </button>
                </div>
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

function RateLimitSection({ appId, environments, role }: { appId: string; environments: string[]; role: string }) {
  const queryClient = useQueryClient()
  const [env, setEnv] = useState(environments[0] || '')
  const [editing, setEditing] = useState(false)
  const [rps, setRps] = useState('')
  const [rpm, setRpm] = useState('')
  const [connections, setConnections] = useState('')
  const [proxies, setProxies] = useState('0')

  const { data } = useQuery({
    queryKey: ['rateLimits', appId, env],
    queryFn: () => api.getRateLimits(appId, env),
    enabled: !!env,
  })

  useEffect(() => {
    if (data?.limits) {
      setRps(data.limits['nginx.ingress.kubernetes.io/limit-rps'] || '')
      setRpm(data.limits['nginx.ingress.kubernetes.io/limit-rpm'] || '')
      setConnections(data.limits['nginx.ingress.kubernetes.io/limit-connections'] || '')
      setProxies(String(data.proxies ?? 0))
    }
  }, [data])

  const mutation = useMutation({
    mutationFn: () => api.updateRateLimits(appId, {
      environment: env,
      limits: {
        'nginx.ingress.kubernetes.io/limit-rps': rps,
        'nginx.ingress.kubernetes.io/limit-rpm': rpm,
        'nginx.ingress.kubernetes.io/limit-connections': connections,
      },
      ...(data?.controller === 'traefik' ? { proxies: Number(proxies) || 0 } : {}),
    }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['rateLimits', appId, env] })
      setEditing(false)
    },
  })

  return (
    <section className="card p-5">
      <div className="flex items-center justify-between mb-3">
        <h3 className="section-title">Rate Limiting</h3>
        <div className="flex items-center gap-2">
          <select value={env} onChange={(e) => setEnv(e.target.value)} className="input-field text-[11px] w-auto">
            {environments.map(e => <option key={e} value={e}>{e}</option>)}
          </select>
          {role !== 'viewer' && data?.ingressFound && (
            <button onClick={() => setEditing(!editing)} className="text-[11px] text-text-primary hover:underline underline-offset-4">
              {editing ? 'Cancel' : 'Configure'}
            </button>
          )}
        </div>
      </div>
      {!data?.ingressFound && (
        <p className="text-xs text-text-tertiary">No ingress found for this environment</p>
      )}
      {data?.ingressFound && Object.keys(data.limits ?? {}).length > 0 && !data.enforced && (
        <p className="text-xs text-status-pending mb-3">
          {data.controller === 'traefik'
            ? 'Not enforced: these limits were saved before Vesta supported Traefik here. Open Configure and save to turn them on.'
            : data.controller === 'other'
              ? 'Not enforced: rate limits need Traefik or NGINX as the ingress controller.'
              : 'Vesta could not tell which ingress controller serves this app, so these limits may not be enforced.'}
        </p>
      )}
      {data?.ingressFound && !editing && (
        <div className="flex flex-wrap gap-3">
          <div className="bg-surface-1 border border-border rounded-lg px-3 py-2">
            <p className="text-[10px] text-text-tertiary">Req/sec</p>
            <p className="text-sm font-mono text-text-primary">{data.limits?.['nginx.ingress.kubernetes.io/limit-rps'] || '∞'}</p>
          </div>
          <div className="bg-surface-1 border border-border rounded-lg px-3 py-2">
            <p className="text-[10px] text-text-tertiary">Req/min</p>
            <p className="text-sm font-mono text-text-primary">{data.limits?.['nginx.ingress.kubernetes.io/limit-rpm'] || '∞'}</p>
          </div>
          <div className="bg-surface-1 border border-border rounded-lg px-3 py-2">
            <p className="text-[10px] text-text-tertiary">Max Connections</p>
            <p className="text-sm font-mono text-text-primary">{data.limits?.['nginx.ingress.kubernetes.io/limit-connections'] || '∞'}</p>
          </div>
        </div>
      )}
      {editing && (
        <div className="space-y-3">
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <div>
              <label className="label">Requests/sec</label>
              <input type="number" min="0" value={rps} onChange={e => setRps(e.target.value)} placeholder="Unlimited" className="input-field font-mono text-xs" />
            </div>
            <div>
              <label className="label">Requests/min</label>
              <input type="number" min="0" value={rpm} onChange={e => setRpm(e.target.value)} placeholder="Unlimited" className="input-field font-mono text-xs" />
            </div>
            <div>
              <label className="label">Max Connections</label>
              <input type="number" min="0" value={connections} onChange={e => setConnections(e.target.value)} placeholder="Unlimited" className="input-field font-mono text-xs" />
            </div>
          </div>
          <p className="text-[11px] text-text-tertiary">Counted per visitor IP address. Short bursts of up to five times the per-second or per-minute limit are let through.</p>
          {data?.controller === 'traefik' && (
            <div>
              <label className="label" htmlFor="rate-limit-proxies">Load balancers or CDNs in front of Traefik</label>
              <input id="rate-limit-proxies" type="number" min="0" max="10" value={proxies} onChange={e => setProxies(e.target.value)} className="input-field font-mono text-xs sm:w-1/3" />
              <p className="text-[11px] text-text-tertiary mt-1">
                Get this right first. If one hides visitors' addresses and this is 0, everyone shares a single limit.
                Traefik must also trust their X-Forwarded-For header.
              </p>
            </div>
          )}
          <div className="flex gap-2">
            <button onClick={() => mutation.mutate()} disabled={mutation.isPending} className="btn-primary text-xs">
              {mutation.isPending ? 'Saving...' : 'Save'}
            </button>
            <button onClick={() => setEditing(false)} className="btn-ghost text-xs">Cancel</button>
          </div>
          {mutation.isError && <p className="text-xs text-status-failed">{(mutation.error as Error).message}</p>}
        </div>
      )}
    </section>
  )
}

function PodFileBrowser({ appId, environments, selectedEnv, onEnvChange }: { appId: string; environments: string[]; selectedEnv: string; onEnvChange: (env: string) => void }) {
  const env = selectedEnv || environments[0] || ''
  const setEnv = onEnvChange
  const [pod, setPod] = useState('')
  const [currentPath, setCurrentPath] = useState('/')
  const [selectedFile, setSelectedFile] = useState<string | null>(null)
  const [editContent, setEditContent] = useState('')
  const [editing, setEditing] = useState(false)

  const { data: metricsData } = useQuery({
    queryKey: ['appMetrics', appId, env],
    queryFn: () => api.getAppMetrics(appId, env),
    enabled: !!env,
  })

  const pods: string[] = (metricsData?.pods || []).map((p: any) => p.name)

  useEffect(() => {
    if (pods.length > 0 && !pod) setPod(pods[0])
  }, [pods, pod])

  const { data: filesData, isLoading: filesLoading } = useQuery({
    queryKey: ['podFiles', appId, env, pod, currentPath],
    queryFn: () => api.listPodFiles(appId, env, pod, currentPath),
    enabled: !!env && !!pod,
  })

  const { data: fileContent, isLoading: fileLoading } = useQuery({
    queryKey: ['podFileContent', appId, env, pod, selectedFile],
    queryFn: () => api.readPodFile(appId, env, pod, selectedFile!),
    enabled: !!selectedFile && !!pod,
  })

  useEffect(() => {
    if (fileContent?.content !== undefined) setEditContent(fileContent.content)
  }, [fileContent])

  const writeMutation = useMutation({
    mutationFn: () => api.writePodFile(appId, { environment: env, pod, path: selectedFile!, content: editContent }),
    onSuccess: () => setEditing(false),
  })

  const navigateTo = (path: string) => {
    setSelectedFile(null)
    setCurrentPath(path)
  }

  const pathParts = currentPath.split('/').filter(Boolean)

  return (
    <div>
      <div className="flex items-center gap-3 mb-4">
        <select value={env} onChange={(e) => { setEnv(e.target.value); setPod('') }} className="input-field text-xs w-40">
          {environments.map(e => <option key={e} value={e}>{e}</option>)}
        </select>
        <select value={pod} onChange={(e) => setPod(e.target.value)} className="input-field text-xs w-auto font-mono">
          {pods.map(p => <option key={p} value={p}>{p}</option>)}
        </select>
      </div>

      {!pod && (
        <div className="card p-5 text-center">
          <p className="text-sm text-text-tertiary">No running pods found</p>
        </div>
      )}

      {pod && (
        <div className="grid grid-cols-1 md:grid-cols-3 gap-4" style={{ minHeight: 400 }}>
          {/* File tree panel */}
          <div className="card overflow-hidden">
            {/* Breadcrumbs */}
            <div className="px-3 py-2 border-b border-border bg-surface-1 flex items-center gap-1 text-[11px] font-mono overflow-x-auto">
              <button onClick={() => navigateTo('/')} className="text-text-primary hover:underline">/</button>
              {pathParts.map((part, i) => (
                <span key={i} className="flex items-center gap-1">
                  <span className="text-text-tertiary">/</span>
                  <button
                    onClick={() => navigateTo('/' + pathParts.slice(0, i + 1).join('/') + '/')}
                    className="text-text-primary hover:underline"
                  >{part}</button>
                </span>
              ))}
            </div>
            <div className="overflow-y-auto" style={{ maxHeight: 500 }}>
              {filesLoading && <p className="p-3 text-xs text-text-tertiary">Loading...</p>}
              {currentPath !== '/' && (
                <button
                  onClick={() => navigateTo('/' + pathParts.slice(0, -1).join('/') + (pathParts.length > 1 ? '/' : ''))}
                  className="w-full text-left px-3 py-1.5 text-xs font-mono text-text-tertiary hover:bg-surface-1 flex items-center gap-2"
                >
                  <span>📁</span> ..
                </button>
              )}
              {(filesData?.items || []).map((f: any) => (
                <button
                  key={f.name}
                  onClick={() => {
                    if (f.isDir) {
                      navigateTo(currentPath + f.name + '/')
                    } else {
                      setSelectedFile(currentPath + f.name)
                      setEditing(false)
                    }
                  }}
                  className={`w-full text-left px-3 py-1.5 text-xs font-mono hover:bg-surface-1 flex items-center gap-2 ${selectedFile === currentPath + f.name ? 'bg-surface-4 text-text-primary' : 'text-text-secondary'}`}
                >
                  <span>{f.isDir ? '📁' : '📄'}</span>
                  <span className="truncate">{f.name}</span>
                  {f.size && !f.isDir && <span className="text-[10px] text-text-tertiary ml-auto flex-shrink-0">{f.size}</span>}
                </button>
              ))}
            </div>
          </div>

          {/* File content panel */}
          <div className="md:col-span-2 card overflow-hidden">
            {!selectedFile && (
              <div className="flex items-center justify-center h-full text-sm text-text-tertiary">
                Select a file to view
              </div>
            )}
            {selectedFile && (
              <div className="flex flex-col h-full">
                <div className="px-3 py-2 border-b border-border bg-surface-1 flex items-center justify-between">
                  <span className="text-[11px] font-mono text-text-secondary truncate">{selectedFile}</span>
                  <div className="flex items-center gap-2 flex-shrink-0">
                    {editing ? (
                      <>
                        <button
                          onClick={() => writeMutation.mutate()}
                          disabled={writeMutation.isPending}
                          className="text-[11px] text-text-primary hover:underline underline-offset-4"
                        >
                          {writeMutation.isPending ? 'Saving...' : 'Save'}
                        </button>
                        <button onClick={() => { setEditing(false); setEditContent(fileContent?.content || '') }} className="text-[11px] text-text-tertiary hover:text-text-secondary">
                          Cancel
                        </button>
                      </>
                    ) : (
                      <button onClick={() => setEditing(true)} className="text-[11px] text-text-tertiary hover:text-text-primary">
                        Edit
                      </button>
                    )}
                  </div>
                </div>
                <div className="flex-1 overflow-auto">
                  {fileLoading && <p className="p-3 text-xs text-text-tertiary">Loading...</p>}
                  {!fileLoading && editing ? (
                    <textarea
                      value={editContent}
                      onChange={(e) => setEditContent(e.target.value)}
                      className="w-full h-full bg-transparent text-xs font-mono text-text-primary p-3 resize-none outline-none"
                      spellCheck={false}
                    />
                  ) : !fileLoading ? (
                    <pre className="p-3 text-xs font-mono text-text-secondary whitespace-pre-wrap break-all">{fileContent?.content || ''}</pre>
                  ) : null}
                </div>
                {writeMutation.isError && (
                  <p className="px-3 py-1 text-[11px] text-status-failed border-t border-border">{(writeMutation.error as Error).message}</p>
                )}
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  )
}

function CloneAppModal({ appName, isPending, error, onClone, onClose }: {
  appName: string
  isPending: boolean
  error: Error | null
  onClone: (data: { name: string; project?: string }) => void
  onClose: () => void
}) {
  const [name, setName] = useState(`${appName}-clone`)
  const [targetProject, setTargetProject] = useState('')

  const { data: projects } = useQuery({
    queryKey: ['projects'],
    queryFn: () => api.listProjects(),
  })

  return (
    <div className="card p-5">
      <h3 className="section-title mb-4">Clone App</h3>
      <p className="text-xs text-text-tertiary mb-4">
        Create a copy of <span className="font-mono text-text-secondary">{appName}</span> with the same configuration, but without its
        domains. The copy is created stopped.
      </p>
      <form onSubmit={(e) => { e.preventDefault(); onClone({ name, ...(targetProject && { project: targetProject }) }) }}>
        <div className="mb-4">
          <label className="label">New App Name</label>
          <input
            value={name}
            onChange={(e) => setName(e.target.value)}
            className="input-field"
            placeholder="my-app-clone"
            required
          />
        </div>
        <div className="mb-4">
          <label className="label">Target Project</label>
          <select
            value={targetProject}
            onChange={(e) => setTargetProject(e.target.value)}
            className="input-field text-xs"
          >
            <option value="">Same project</option>
            {(projects?.items || []).map((p: any) => (
              <option key={p.name} value={p.name}>{p.name}</option>
            ))}
          </select>
          <p className="text-[10px] text-text-tertiary mt-1">Clone to a different project or keep in the same one</p>
        </div>
        <div className="flex gap-3">
          <button type="submit" disabled={isPending || !name} className="btn-primary">
            {isPending ? 'Cloning...' : 'Clone'}
          </button>
          <button type="button" onClick={onClose} className="btn-ghost">Cancel</button>
        </div>
        {error && <p className="text-status-failed text-xs mt-2">{error.message}</p>}
      </form>
    </div>
  )
}

function appPodSource(appId: string): PodSource {
  return {
    key: `app:${appId}`,
    wsBase: `/api/v1/apps/${appId}`,
    getLogs: (env, opts) => api.getAppLogs(appId, env, opts),
    // The app's pods come from its metrics endpoint, which already lists them with their
    // containers.
    listPods: async env => (await api.getAppMetrics(appId, env))?.pods || [],
  }
}

function AppLogs({ appId, ...rest }: { appId: string; environments: string[]; selectedEnv: string; onEnvChange: (env: string) => void }) {
  const source = useMemo(() => appPodSource(appId), [appId])
  return <PodLogs source={source} {...rest} />
}

function AppTerminal({ appId, ...rest }: { appId: string; environments: string[]; selectedEnv: string; onEnvChange: (env: string) => void }) {
  const source = useMemo(() => appPodSource(appId), [appId])
  return <PodTerminal source={source} {...rest} />
}

function AppBuilds({ appId, environments, gitRepo, deployments, role, onRollback }: { appId: string; environments: string[]; gitRepo: string; deployments: any; role: string; onRollback: (version: number, env: string) => void }) {
  const queryClient = useQueryClient()
  const [buildEnv, setBuildEnv] = useState(environments[0] || '')
  const [selectedBuild, setSelectedBuild] = useState<string | null>(null)
  const [showTrigger, setShowTrigger] = useState(false)
  const [commitSha, setCommitSha] = useState('')
  const [branch, setBranch] = useState('')
  const [historyEnvFilter, setHistoryEnvFilter] = useState('')

  const { data: builds, isLoading } = useQuery({
    queryKey: ['builds', appId],
    queryFn: () => api.listBuilds(appId, { limit: 30 }),
    enabled: !!appId,
    refetchInterval: 5000,
  })

  const triggerMutation = useMutation({
    mutationFn: () => api.triggerBuild(appId, {
      environment: buildEnv,
      commitSha: commitSha || undefined,
      branch: branch || undefined,
    }),
    onSuccess: (res) => {
      queryClient.invalidateQueries({ queryKey: ['builds', appId] })
      setShowTrigger(false)
      setCommitSha('')
      setBranch('')
      if (res?.id) setSelectedBuild(res.id)
    },
  })

  const cancelMutation = useMutation({
    mutationFn: (buildId: string) => api.cancelBuild(appId, buildId),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['builds', appId] }),
  })

  const statusIcon = (status: string) => {
    switch (status) {
      case 'success': return '✅'
      case 'failed': return '❌'
      case 'running': return '🔨'
      case 'cancelled': return '🚫'
      default: return '⏳'
    }
  }

  const statusColor = (status: string) => {
    switch (status) {
      case 'success': return 'text-green-400'
      case 'failed': return 'text-red-400'
      case 'running': return 'text-yellow-400'
      case 'cancelled': return 'text-text-tertiary'
      default: return 'text-text-secondary'
    }
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h3 className="text-sm text-text-secondary">Builds</h3>
        {role !== 'viewer' && (
          <button
            onClick={() => setShowTrigger(!showTrigger)}
            className="btn-primary btn-sm"
          >
            Trigger Build
          </button>
        )}
      </div>

      {showTrigger && (
        <div className="card p-4 space-y-3">
          <div className="grid grid-cols-1 md:grid-cols-3 gap-3">
            <div>
              <label className="block text-xs text-text-tertiary mb-1">Environment</label>
              <select
                value={buildEnv}
                onChange={(e) => setBuildEnv(e.target.value)}
                className="w-full bg-surface-secondary border border-border rounded px-3 py-1.5 text-sm"
              >
                {environments.map((env) => (
                  <option key={env} value={env}>{env}</option>
                ))}
              </select>
            </div>
            <div>
              <label className="block text-xs text-text-tertiary mb-1">Branch (optional)</label>
              <BranchPicker
                repository={gitRepo}
                value={branch}
                onChange={setBranch}
                placeholder="Default branch"
                className="w-full bg-surface-secondary border border-border rounded px-3 py-1.5 text-sm"
              />
            </div>
            <div>
              <label className="block text-xs text-text-tertiary mb-1">Commit SHA (optional)</label>
              <input
                value={commitSha}
                onChange={(e) => setCommitSha(e.target.value)}
                placeholder="a1b2c3d4..."
                className="w-full bg-surface-secondary border border-border rounded px-3 py-1.5 text-sm font-mono"
              />
            </div>
          </div>
          <div className="flex gap-2">
            <button
              onClick={() => triggerMutation.mutate()}
              disabled={triggerMutation.isPending || !buildEnv}
              className="btn-primary btn-sm"
            >
              {triggerMutation.isPending ? 'Starting...' : 'Start Build'}
            </button>
            <button
              onClick={() => setShowTrigger(false)}
              className="px-4 py-1.5 text-xs font-mono bg-surface-secondary text-text-secondary rounded hover:bg-surface-tertiary transition-colors"
            >
              Cancel
            </button>
          </div>
          {triggerMutation.error && (
            <p className="text-xs text-red-400">{(triggerMutation.error as Error).message}</p>
          )}
        </div>
      )}

      {selectedBuild && (
        <BuildLogViewer appId={appId} buildId={selectedBuild} onClose={() => setSelectedBuild(null)} />
      )}

      {isLoading ? (
        <div className="card p-5 text-center text-text-tertiary text-sm">Loading builds...</div>
      ) : !builds?.items?.length ? (
        <div className="card p-5 text-center text-text-tertiary text-sm">
          No builds yet. Trigger a build or push to a linked repository.
        </div>
      ) : (
        <div className="space-y-1">
          {builds.items.map((b: any) => (
            <div
              key={b.id}
              onClick={() => setSelectedBuild(selectedBuild === b.id ? null : b.id)}
              className={`card p-3 cursor-pointer hover:bg-surface-secondary/50 transition-colors ${
 selectedBuild === b.id ? 'ring-1 ring-accent' : ''
 }`}
            >
              <div className="flex flex-wrap items-center justify-between gap-3">
                <div className="flex items-center gap-3">
                  <span title={b.status}>{statusIcon(b.status)}</span>
                  <div>
                    <div className="text-sm font-mono">
                      <span className={statusColor(b.status)}>{b.status}</span>
                      <span className="text-text-tertiary mx-2">·</span>
                      <span className="text-text-secondary">{b.strategy}</span>
                      {b.commitSha && (
                        <>
                          <span className="text-text-tertiary mx-2">·</span>
                          <span className="text-text-tertiary">{b.commitSha.slice(0, 8)}</span>
                        </>
                      )}
                    </div>
                    <div className="text-xs text-text-tertiary mt-0.5">
                      {b.branch && <span>{b.branch}</span>}
                      <span className="mx-1">→</span>
                      <span>{b.environment}</span>
                      <span className="mx-2">·</span>
                      <span>{b.triggeredBy}</span>
                      <span className="mx-2">·</span>
                      <span>{new Date(b.createdAt).toLocaleString()}</span>
                      {b.durationMs > 0 && (
                        <span className="ml-2">({Math.round(b.durationMs / 1000)}s)</span>
                      )}
                    </div>
                  </div>
                </div>
                <div className="flex items-center gap-2">
                  {(b.status === 'pending' || b.status === 'running') && role !== 'viewer' && (
                    <button
                      onClick={(e) => { e.stopPropagation(); cancelMutation.mutate(b.id) }}
                      className="px-2 py-1 text-xs text-red-400 hover:text-red-300 font-mono"
                    >
                      Cancel
                    </button>
                  )}
                  <span className="text-xs text-text-tertiary">
                    {b.image?.split(':').pop()}
                  </span>
                </div>
              </div>
              {b.error && (
                <div className="mt-2 text-xs text-red-400 font-mono bg-red-400/10 rounded px-2 py-1">
                  {b.error}
                </div>
              )}
            </div>
          ))}
        </div>
      )}

      <div className="mt-6">
        <div className="flex items-center justify-between mb-4">
          <h3 className="text-sm text-text-secondary">Deployment History</h3>
          <select
            value={historyEnvFilter}
            onChange={(e) => setHistoryEnvFilter(e.target.value)}
            className="bg-surface-secondary border border-border rounded px-2 py-1 text-xs font-mono"
          >
            <option value="">All environments</option>
            {environments.map((env) => (
              <option key={env} value={env}>{env}</option>
            ))}
          </select>
        </div>
        {(!deployments?.items || deployments.items.length === 0) ? (
          <div className="card p-5 text-center text-text-tertiary text-sm">No deployments yet</div>
        ) : (
          <div className="card">
            <div className="space-y-0">
              {deployments.items
                .filter((d: any) => !historyEnvFilter || d.environment === historyEnvFilter)
                .map((d: any, i: number) => (
                <div key={i} className="flex items-center justify-between px-4 py-3 border-b border-border-subtle last:border-0 group">
                  <div className="flex items-center gap-3">
                    <div className="w-6 h-6 rounded bg-surface-3 flex items-center justify-center text-[10px] font-mono text-text-tertiary">
                      v{d.version}
                    </div>
                    <div>
                      <span className="font-mono text-xs text-text-secondary">{d.image || '—'}</span>
                      {d.commitSHA && (
                        <span className="ml-2 font-mono text-[11px] text-text-tertiary">
                          {d.commitSHA.slice(0, 7)}
                        </span>
                      )}
                    </div>
                    {d.environment && (
                      <span className="text-[10px] font-mono text-text-primary bg-surface-4 px-1.5 py-0.5 rounded">{d.environment}</span>
                    )}
                  </div>
                  <div className="flex items-center gap-3">
                    {d.deployedAt && (
                      <span className="text-[11px] text-text-tertiary">{new Date(d.deployedAt).toLocaleString()}</span>
                    )}
                    <span className="text-xs text-text-tertiary font-mono">{d.deployedBy}</span>
                    {d.version && role !== 'viewer' && (
                      <button
                        onClick={() => {
                          if (confirm(`Rollback to version ${d.version}?`)) {
                            const env = d.environment || prompt('Which environment?', environments[0] || '')
                            if (env) onRollback(d.version, env)
                          }
                        }}
                        className="text-xs text-text-tertiary hover:text-text-primary transition-colors opacity-0 group-hover:opacity-100"
                      >
                        Rollback
                      </button>
                    )}
                  </div>
                </div>
              ))}
              {deployments.items.filter((d: any) => !historyEnvFilter || d.environment === historyEnvFilter).length === 0 && (
                <div className="px-4 py-5 text-center text-text-tertiary text-sm">No deployments for this environment</div>
              )}
            </div>
          </div>
        )}
      </div>
    </div>
  )
}

function BuildLogViewer({ appId, buildId, onClose }: { appId: string; buildId: string; onClose: () => void }) {
  const logRef = useRef<HTMLPreElement>(null)
  const [logs, setLogs] = useState<string>('')
  const [streaming, setStreaming] = useState(false)

  useEffect(() => {
    let cancelled = false
    const abortController = new AbortController()

    const fetchLogs = async () => {
      try {
        // Try streaming first
        const token = localStorage.getItem('vesta-token')
        const res = await fetch(`/api/v1/apps/${appId}/builds/${buildId}/logs?follow=true`, {
          headers: token ? { Authorization: `Bearer ${token}` } : {},
          signal: abortController.signal,
        })

        if (!res.ok) {
          // Fall back to non-streaming
          const data = await api.getBuildLogs(appId, buildId)
          if (!cancelled) {
            setLogs(data.logs || '(no logs available)')
          }
          return
        }

        setStreaming(true)
        const reader = res.body?.getReader()
        const decoder = new TextDecoder()
        let buffer = ''

        while (reader) {
          const { done, value } = await reader.read()
          if (done || cancelled) break

          buffer += decoder.decode(value, { stream: true })
          const lines = buffer.split('\n')
          buffer = lines.pop() || ''

          for (const line of lines) {
            if (line.startsWith('data: ')) {
              const data = line.slice(6)
              setLogs((prev) => prev + data + '\n')
            } else if (line.startsWith('event: done')) {
              setStreaming(false)
            }
          }

          if (logRef.current) {
            logRef.current.scrollTop = logRef.current.scrollHeight
          }
        }
      } catch (err: any) {
        if (err.name === 'AbortError') return
        // Fallback
        try {
          const data = await api.getBuildLogs(appId, buildId)
          if (!cancelled) {
            setLogs(data.logs || '(no logs available)')
          }
        } catch { /* ignore */ }
      }
    }

    fetchLogs()
    return () => {
      cancelled = true
      abortController.abort()
    }
  }, [appId, buildId])

  return (
    <div className="card overflow-hidden">
      <div className="flex items-center justify-between px-4 py-2 bg-surface-secondary border-b border-border">
        <div className="flex items-center gap-3">
          <span className="text-xs font-mono text-text-secondary">Build Logs</span>
          <span className="text-xs font-mono text-text-tertiary">{buildId.slice(0, 8)}...</span>
          {streaming && (
            <span className="flex items-center gap-1 text-xs text-yellow-400">
              <span className="w-1.5 h-1.5 bg-yellow-400 rounded-full animate-pulse" />
              streaming
            </span>
          )}
        </div>
        <button
          onClick={onClose}
          className="text-text-tertiary hover:text-text-primary text-sm"
        >
          ✕
        </button>
      </div>
      <pre
        ref={logRef}
        className="p-4 text-xs font-mono text-text-secondary bg-black/30 overflow-auto max-h-96 whitespace-pre-wrap"
      >
        {logs || 'Waiting for logs...'}
      </pre>
    </div>
  )
}

/**
 * What this app costs.
 *
 * Sits with the metrics because the two answer one question between them: metrics say what an
 * app is using, cost says what it is reserving, and the gap between those is the only number
 * that suggests an action. A cost figure on its own invites nothing but resignation.
 */
function AppCostCard({ appId }: { appId: string }) {
  const isAdmin = useUserRole() === 'admin'
  const { data, error } = useQuery({
    queryKey: ['appCosts', appId],
    queryFn: () => api.getAppCosts(appId, '30d'),
  })

  // Absent Prometheus, absent samples, or an app that has never run: say nothing rather than
  // occupying the page with an authoritative-looking zero.
  if (error || !data || data.entries.length === 0) return null

  const currency = data.total.currency
  const symbol = currency === 'USD' ? '$' : ''
  const fmt = (v: number) => `${symbol}${v.toFixed(v > 0 && v < 1 ? 4 : 2)}${symbol ? '' : ` ${currency}`}`

  return (
    <div className="bg-surface-1 border border-border rounded-lg p-4">
      <div className="flex items-baseline justify-between mb-3">
        <h4 className="text-[12px] text-text-tertiary">Cost</h4>
        <span className="text-[10px] text-text-tertiary">last 30 days</span>
      </div>

      <div className="flex items-baseline gap-6 mb-3">
        <div>
          <div className="text-base font-mono text-text-primary">{fmt(data.total.total)}</div>
          <div className="text-[10px] text-text-tertiary">measured</div>
        </div>
        <div>
          <div className="text-base font-mono text-text-secondary">{fmt(data.projectedMonthly.total)}</div>
          <div className="text-[10px] text-text-tertiary">projected monthly</div>
        </div>
      </div>

      <div className="space-y-1">
        {data.entries.map((e) => (
          <div key={e.key + (e.environment ?? '')} className="flex items-center justify-between text-[11px]">
            <span className="text-text-secondary font-mono">{e.environment || e.key}</span>
            <div className="flex items-center gap-4">
              {e.cpuEfficiency !== undefined && (
                <span className={e.cpuEfficiency < 0.15 ? 'text-status-degraded' : 'text-text-tertiary'}>
                  {Math.round(e.cpuEfficiency * 100)}% of reserved cpu used
                </span>
              )}
              <span className="font-mono text-text-primary">{fmt(e.cost.total)}</span>
            </div>
          </div>
        ))}
      </div>

      {data.estimated && (
        <p className="text-[10px] text-text-tertiary mt-3">
          Estimated at default rates.{' '}
          {isAdmin
            ? <><Link to="/settings?tab=cost" className="text-text-primary hover:underline underline-offset-4">Set your node's monthly cost</Link> to price this cluster.</>
            : <>Ask an admin to set this cluster's node cost in Settings.</>}
        </p>
      )}
    </div>
  )
}

function AppMetrics({ appId, environments, selectedEnv, onEnvChange }: { appId: string; environments: string[]; selectedEnv: string; onEnvChange: (env: string) => void }) {
  const env = selectedEnv || environments[0] || ''
  const setEnv = onEnvChange
  const [expandedPod, setExpandedPod] = useState<string | null>(null)
  const [promRange, setPromRange] = useState<string>('1h')
  const [metricsExpanded, setMetricsExpanded] = useState(false)

  const { data, isLoading, refetch, isFetching } = useQuery({
    queryKey: ['appMetrics', appId, env],
    queryFn: () => api.getAppMetrics(appId, env),
    enabled: !!env,
    refetchInterval: 15000,
  })

  const { data: promStatus } = useQuery({
    queryKey: ['prometheusStatus'],
    queryFn: () => api.getPrometheusStatus(),
    staleTime: 60000,
  })

  return (
    <div>
      <div className="flex items-center justify-between mb-4">
        <h3 className="section-title">Metrics</h3>
        {env && (
          <button onClick={() => refetch()} disabled={isFetching} className="btn-ghost text-xs">
            {isFetching ? 'Refreshing...' : 'Refresh'}
          </button>
        )}
      </div>

      <div className="mb-4">
        <select
          value={env}
          onChange={(e) => setEnv(e.target.value)}
          className="input-field text-xs w-48"
        >
          <option value="">Select environment...</option>
          {environments.map((e) => (
            <option key={e} value={e}>{e}</option>
          ))}
        </select>
      </div>

      {!env && (
        <p className="text-sm text-text-tertiary">Select an environment to view metrics</p>
      )}

      {env && isLoading && (
        <div className="flex items-center justify-center py-8">
          <svg className="w-5 h-5 animate-spin text-text-primary" fill="none" viewBox="0 0 24 24">
            <circle className="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" strokeWidth="4" />
            <path className="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4z" />
          </svg>
        </div>
      )}

      {env && data && (
        <div className="space-y-4">
          {/* Deployment overview */}
          {data.deployment && (
            <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
              <MetricCard label="Desired" value={data.deployment.desiredReplicas ?? '—'} />
              <MetricCard label="Ready" value={data.readyPods ?? 0} total={data.totalPods ?? 0} ok={data.readyPods === data.totalPods} />
              <MetricCard label="Available" value={data.deployment.availableReplicas ?? 0} />
              <MetricCard label="Updated" value={data.deployment.updatedReplicas ?? 0} />
            </div>
          )}

          <AppCostCard appId={appId} />

          {/* Resource usage summary */}
          {data.summary && (
            <div className="bg-surface-1 border border-border rounded-lg p-4">
              <h4 className="text-[12px] text-text-tertiary mb-3">Resource Usage</h4>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
                <div>
                  <div className="flex items-center justify-between mb-1.5">
                    <span className="text-[11px] text-text-secondary">CPU</span>
                    <span className="text-[11px] font-mono text-text-primary">
                      {data.summary.totalCPUUsage || '0'} / {data.summary.totalCPURequest || '0'}
                      {data.summary.cpuUtilization !== undefined && (
                        <span className={`ml-1.5 ${data.summary.cpuUtilization > 90 ? 'text-status-failed' : data.summary.cpuUtilization > 70 ? 'text-yellow-400' : 'text-status-running'}`}>
                          ({Math.round(data.summary.cpuUtilization)}%)
                        </span>
                      )}
                    </span>
                  </div>
                  <div className="w-full bg-surface-2 rounded-full h-2">
                    <div
                      className={`h-2 rounded-full transition-all ${(data.summary.cpuUtilization ?? 0) > 90 ? 'bg-status-failed' : (data.summary.cpuUtilization ?? 0) > 70 ? 'bg-yellow-400' : 'bg-accent'}`}
                      style={{ width: `${Math.min(data.summary.cpuUtilization ?? 0, 100)}%` }}
                    />
                  </div>
                </div>
                <div>
                  <div className="flex items-center justify-between mb-1.5">
                    <span className="text-[11px] text-text-secondary">Memory</span>
                    <span className="text-[11px] font-mono text-text-primary">
                      {data.summary.totalMemoryUsage || '0'} / {data.summary.totalMemoryRequest || '0'}
                      {data.summary.memoryUtilization !== undefined && (
                        <span className={`ml-1.5 ${data.summary.memoryUtilization > 90 ? 'text-status-failed' : data.summary.memoryUtilization > 70 ? 'text-yellow-400' : 'text-status-running'}`}>
                          ({Math.round(data.summary.memoryUtilization)}%)
                        </span>
                      )}
                    </span>
                  </div>
                  <div className="w-full bg-surface-2 rounded-full h-2">
                    <div
                      className={`h-2 rounded-full transition-all ${(data.summary.memoryUtilization ?? 0) > 90 ? 'bg-status-failed' : (data.summary.memoryUtilization ?? 0) > 70 ? 'bg-yellow-400' : 'bg-accent'}`}
                      style={{ width: `${Math.min(data.summary.memoryUtilization ?? 0, 100)}%` }}
                    />
                  </div>
                </div>
              </div>
            </div>
          )}

          {/* Prometheus Time-Series Charts */}
          {promStatus?.available && env && (
            <div className={`bg-surface-1 border border-border rounded-lg p-4 ${metricsExpanded ? 'fixed inset-4 z-50 overflow-auto' : ''}`}>
              {metricsExpanded && <div className="fixed inset-0 bg-black/60 -z-10" onClick={() => setMetricsExpanded(false)} />}
              <div className="flex items-center justify-between mb-3">
                <h4 className="text-[12px] text-text-tertiary">Historical Metrics</h4>
                <div className="flex items-center gap-3">
                  <div className="flex gap-1">
                    {(['1h', '6h', '24h', '7d'] as const).map((r) => (
                      <button
                        key={r}
                        onClick={() => setPromRange(r)}
                        className={`h-7 px-2.5 text-meta font-medium rounded-badge ${promRange === r ? 'bg-surface-4 text-text-primary border border-border-hover' : 'bg-surface-2 text-text-tertiary hover:text-text-secondary'}`}
                      >
                        {r}
                      </button>
                    ))}
                  </div>
                  <button
                    onClick={() => setMetricsExpanded(!metricsExpanded)}
                    className="text-text-tertiary hover:text-text-primary transition-colors"
                    title={metricsExpanded ? 'Collapse' : 'Expand'}
                  >
                    <svg className="w-4 h-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
                      {metricsExpanded ? (
                        <path strokeLinecap="round" strokeLinejoin="round" d="M9 9V4.5M9 9H4.5M9 9L3.75 3.75M9 15v4.5M9 15H4.5M9 15l-5.25 5.25M15 9h4.5M15 9V4.5M15 9l5.25-5.25M15 15h4.5M15 15v4.5m0-4.5l5.25 5.25" />
                      ) : (
                        <path strokeLinecap="round" strokeLinejoin="round" d="M3.75 3.75v4.5m0-4.5h4.5m-4.5 0L9 9M3.75 20.25v-4.5m0 4.5h4.5m-4.5 0L9 15M20.25 3.75h-4.5m4.5 0v4.5m0-4.5L15 9m5.25 11.25h-4.5m4.5 0v-4.5m0 4.5L15 15" />
                      )}
                    </svg>
                  </button>
                </div>
              </div>
              <div className={`grid ${metricsExpanded ? 'grid-cols-1 md:grid-cols-2 gap-6' : 'grid-cols-1 md:grid-cols-2 gap-4'}`}>
                <PrometheusChart appId={appId} env={env} metric="cpu" range={promRange} label="CPU Usage" unit="cores" color="#FF9500" expanded={metricsExpanded} />
                <PrometheusChart appId={appId} env={env} metric="memory" range={promRange} label="Memory Usage" unit="bytes" color="#FF9500" expanded={metricsExpanded} />
                <PrometheusChart appId={appId} env={env} metric="network_rx" range={promRange} label="Network Receive" unit="bytes/s" color="#FF9500" expanded={metricsExpanded} />
                <PrometheusChart appId={appId} env={env} metric="network_tx" range={promRange} label="Network Transmit" unit="bytes/s" color="#FF9500" expanded={metricsExpanded} />
              </div>
              {promStatus?.httpAvailable ? (
                <div className={`grid ${metricsExpanded ? 'grid-cols-1 md:grid-cols-3 gap-6' : 'grid-cols-1 md:grid-cols-3 gap-4'} mt-4`}>
                  <PrometheusChart appId={appId} env={env} metric="http_rate" range={promRange} label="Request Rate" unit="req/s" color="#FF9500" expanded={metricsExpanded} />
                  <PrometheusChart appId={appId} env={env} metric="http_errors" range={promRange} label="Error Rate" unit="%" color="#F87171" expanded={metricsExpanded} />
                  <PrometheusChart appId={appId} env={env} metric="http_latency_p95" range={promRange} label="Latency (p95)" unit="s" color="#FF9500" expanded={metricsExpanded} />
                </div>
              ) : (
                <div className="mt-4 px-3 py-2 bg-surface-2/50 rounded-lg">
                  <p className="text-[10px] font-mono text-text-tertiary">
                    HTTP metrics (request rate, errors, latency) require an ingress controller with Prometheus metrics enabled.
                    <br />Traefik: <span className="text-text-secondary">--set metrics.prometheus.enabled=true --set metrics.prometheus.serviceMonitor.enabled=true</span>
                    <br />nginx: <span className="text-text-secondary">--set controller.metrics.enabled=true --set controller.metrics.serviceMonitor.enabled=true</span>
                  </p>
                </div>
              )}
            </div>
          )}

          {/* Autoscaling info */}
          {data.autoscaling && data.autoscaling.maxReplicas && (
            <div className="bg-surface-1 border border-border rounded-lg p-4">
              <h4 className="text-[12px] text-text-tertiary mb-3">Autoscaling (HPA)</h4>
              <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
                <div>
                  <p className="text-[10px] text-text-tertiary mb-0.5">Min Replicas</p>
                  <p className="text-sm font-mono font-medium text-text-primary">{data.autoscaling.minReplicas ?? 1}</p>
                </div>
                <div>
                  <p className="text-[10px] text-text-tertiary mb-0.5">Max Replicas</p>
                  <p className="text-sm font-mono font-medium text-text-primary">{data.autoscaling.maxReplicas}</p>
                </div>
                <div>
                  <p className="text-[10px] text-text-tertiary mb-0.5">Current</p>
                  <p className="text-sm font-mono font-medium text-text-primary">{data.autoscaling.currentReplicas ?? '—'}</p>
                </div>
                <div>
                  <p className="text-[10px] text-text-tertiary mb-0.5">Desired</p>
                  <p className="text-sm font-mono font-medium text-text-primary">{data.autoscaling.desiredReplicas ?? '—'}</p>
                </div>
              </div>
              {data.autoscaling.currentMetrics?.length > 0 && (
                <div className="mt-3 pt-3 border-t border-border-subtle">
                  <p className="text-[10px] text-text-tertiary mb-2">Current Metrics</p>
                  <div className="flex gap-4">
                    {data.autoscaling.currentMetrics.map((m: any, i: number) => (
                      <span key={i} className="text-xs font-mono text-text-secondary">
                        {m.resource?.name || m.type}: {m.resource?.current?.averageUtilization ?? '—'}%
                        {m.resource?.current?.averageValue ? ` (${m.resource.current.averageValue})` : ''}
                      </span>
                    ))}
                  </div>
                </div>
              )}
            </div>
          )}

          {/* Pod table */}
          {data.pods?.length > 0 && (
            <div>
              <h4 className="text-[12px] text-text-tertiary mb-2">Pods</h4>
              <div className="border border-border rounded-lg overflow-x-auto">
                <table className="w-full text-xs">
                  <thead>
                    <tr className="bg-surface-1 border-b border-border">
                      <th className="text-left px-4 py-2.5 text-text-tertiary font-medium text-[12px]">Pod</th>
                      <th className="text-left px-4 py-2.5 text-text-tertiary font-medium text-[12px]">Status</th>
                      <th className="text-left px-4 py-2.5 text-text-tertiary font-medium text-[12px]">Restarts</th>
                      <th className="text-left px-4 py-2.5 text-text-tertiary font-medium text-[12px]">CPU</th>
                      <th className="text-left px-4 py-2.5 text-text-tertiary font-medium text-[12px]">Memory</th>
                      <th className="text-left px-4 py-2.5 text-text-tertiary font-medium text-[12px]">Age</th>
                      <th className="text-left px-4 py-2.5 text-text-tertiary font-medium text-[12px]">Node</th>
                    </tr>
                  </thead>
                  <tbody>
                    {data.pods.map((pod: any) => (
                      <>
                        <tr
                          key={pod.name}
                          className={`border-b border-border-subtle last:border-0 hover:bg-surface-1/50 cursor-pointer ${expandedPod === pod.name ? 'bg-surface-1/30' : ''}`}
                          onClick={() => setExpandedPod(expandedPod === pod.name ? null : pod.name)}
                        >
                          <td className="px-4 py-2.5 font-mono text-text-secondary">
                            <div className="flex items-center gap-2">
                              <span className={`inline-block w-1.5 h-1.5 rounded-full ${
 pod.ready ? 'bg-status-running' :
 pod.status === 'Failed' ? 'bg-status-failed' :
 'bg-status-pending'
 }`} />
                              <span className="truncate max-w-[180px]" title={pod.name}>{pod.name}</span>
                              {pod.containers?.length > 1 && (
                                <span className="text-[10px] text-text-tertiary bg-surface-2 px-1.5 py-0.5 rounded">{pod.containers.length}c</span>
                              )}
                            </div>
                          </td>
                          <td className="px-4 py-2.5">
                            <span className={`${
 pod.status === 'Running' ? 'text-status-running' :
 pod.status === 'Failed' ? 'text-status-failed' :
 'text-status-pending'
 }`}>{pod.status}</span>
                          </td>
                          <td className="px-4 py-2.5">
                            <span className={pod.restarts > 0 ? 'text-status-failed' : 'text-text-tertiary'}>
                              {pod.restarts}
                            </span>
                          </td>
                          <td className="px-4 py-2.5 font-mono">
                            <div className="flex flex-col gap-0.5">
                              <span className="text-text-secondary">{pod.cpuUsage || '—'}</span>
                              {pod.cpuRequest && <span className="text-[10px] text-text-tertiary">req: {pod.cpuRequest}</span>}
                              {pod.cpuLimit && <span className="text-[10px] text-text-tertiary">lim: {pod.cpuLimit}</span>}
                            </div>
                          </td>
                          <td className="px-4 py-2.5 font-mono">
                            <div className="flex flex-col gap-0.5">
                              <span className="text-text-secondary">{pod.memoryUsage || '—'}</span>
                              {pod.memoryRequest && <span className="text-[10px] text-text-tertiary">req: {pod.memoryRequest}</span>}
                              {pod.memoryLimit && <span className="text-[10px] text-text-tertiary">lim: {pod.memoryLimit}</span>}
                            </div>
                          </td>
                          <td className="px-4 py-2.5 text-text-tertiary" title={pod.startedAt ? new Date(pod.startedAt).toLocaleString() : ''}>
                            {pod.age || '—'}
                          </td>
                          <td className="px-4 py-2.5 text-text-tertiary font-mono truncate max-w-[120px]" title={pod.nodeName}>
                            {pod.nodeName || '—'}
                          </td>
                        </tr>
                        {/* Expanded container details */}
                        {expandedPod === pod.name && pod.containers?.length > 0 && (
                          <tr key={`${pod.name}-detail`}>
                            <td colSpan={7} className="px-0 py-0">
                              <div className="bg-surface-1/50 border-t border-border-subtle">
                                <div className="px-6 py-2">
                                  <p className="text-[12px] text-text-tertiary mb-1.5">
                                    Containers ({pod.containers.length})
                                    {pod.ip && <span className="ml-3 normal-case tracking-normal">IP: {pod.ip}</span>}
                                  </p>
                                  <div className="space-y-1.5">
                                    {pod.containers.map((ctr: any) => (
                                      <div key={ctr.name} className="flex items-center gap-4 text-[11px]">
                                        <div className="flex items-center gap-1.5 min-w-[120px]">
                                          <span className={`inline-block w-1.5 h-1.5 rounded-full ${
 ctr.ready ? 'bg-status-running' :
 ctr.state === 'running' ? 'bg-status-pending' :
 'bg-status-failed'
 }`} />
                                          <span className="font-mono text-text-primary">{ctr.name}</span>
                                        </div>
                                        <span className="text-text-tertiary font-mono truncate max-w-[200px]" title={ctr.image}>{ctr.image}</span>
                                        <span className={`${ctr.state === 'running' ? 'text-status-running' : 'text-status-pending'}`}>{ctr.state || '—'}</span>
                                        <span className="font-mono text-text-secondary">cpu: {ctr.cpuUsage || '—'}{ctr.cpuRequest ? ` / ${ctr.cpuRequest}` : ''}</span>
                                        <span className="font-mono text-text-secondary">mem: {ctr.memoryUsage || '—'}{ctr.memoryRequest ? ` / ${ctr.memoryRequest}` : ''}</span>
                                        {ctr.restarts > 0 && <span className="text-status-failed">{ctr.restarts} restarts</span>}
                                      </div>
                                    ))}
                                  </div>
                                </div>
                              </div>
                            </td>
                          </tr>
                        )}
                      </>
                    ))}
                  </tbody>
                </table>
              </div>
            </div>
          )}

          {data.totalPods === 0 && (
            <p className="text-sm text-text-tertiary">No pods found in this environment</p>
          )}
        </div>
      )}
    </div>
  )
}

function MetricCard({ label, value, total, ok }: { label: string; value: any; total?: number; ok?: boolean }) {
  return (
    <div className="bg-surface-1 border border-border rounded-lg px-4 py-3 text-center">
      <p className="text-[12px] text-text-tertiary mb-1">{label}</p>
      <p className={`text-lg font-bold ${
 ok === true ? 'text-status-running' :
 ok === false ? 'text-status-failed' :
 'text-text-primary'
 }`}>
        {value}{total !== undefined ? <span className="text-xs text-text-tertiary font-normal">/{total}</span> : null}
      </p>
    </div>
  )
}

function formatMetricValue(value: number, unit: string): string {
  if (isNaN(value)) return '—'
  switch (unit) {
    case 'cores':
      return value < 0.01 ? `${(value * 1000).toFixed(0)}m` : value.toFixed(3)
    case 'bytes':
      if (value >= 1024 * 1024 * 1024) return `${(value / (1024 * 1024 * 1024)).toFixed(1)} Gi`
      if (value >= 1024 * 1024) return `${(value / (1024 * 1024)).toFixed(0)} Mi`
      if (value >= 1024) return `${(value / 1024).toFixed(0)} Ki`
      return `${value.toFixed(0)} B`
    case 'bytes/s':
      if (value >= 1024 * 1024) return `${(value / (1024 * 1024)).toFixed(1)} MB/s`
      if (value >= 1024) return `${(value / 1024).toFixed(1)} KB/s`
      return `${value.toFixed(0)} B/s`
    case 'req/s':
      return value < 1 ? value.toFixed(2) : value.toFixed(0)
    case '%':
      return `${value.toFixed(1)}%`
    case 's':
      if (value < 0.001) return `${(value * 1000000).toFixed(0)}µs`
      if (value < 1) return `${(value * 1000).toFixed(0)}ms`
      return `${value.toFixed(2)}s`
    default:
      return value.toFixed(2)
  }
}

function PrometheusChart({ appId, env, metric, range: timeRange, label, unit, color, expanded }: {
  appId: string; env: string; metric: string; range: string; label: string; unit: string; color: string; expanded?: boolean
}) {
  const { data, isLoading } = useQuery({
    queryKey: ['prometheusMetrics', appId, env, metric, timeRange],
    queryFn: () => api.getPrometheusMetrics(appId, env, metric, timeRange),
    enabled: !!env,
    refetchInterval: 30000,
    staleTime: 15000,
  })

  const chartData = useMemo(() => {
    if (!data?.series?.length) return []
    // Aggregate all series by timestamp (sum across pods)
    const byTime: Record<number, number> = {}
    for (const series of data.series) {
      for (const pt of series.values) {
        const ts = Math.floor(pt.timestamp)
        byTime[ts] = (byTime[ts] || 0) + parseFloat(pt.value || '0')
      }
    }
    return Object.entries(byTime)
      .map(([ts, val]) => ({ time: parseInt(ts), value: val }))
      .sort((a, b) => a.time - b.time)
  }, [data])

  const chartHeight = expanded ? 240 : 120
  const isEmpty = !isLoading && chartData.length === 0
  const noData = data && data.available === false

  return (
    <div className="bg-surface-2/50 rounded-lg p-3">
      <p className="text-[12px] text-text-tertiary mb-2">{label}</p>
      {isLoading && (
        <div style={{ height: chartHeight }} className="flex items-center justify-center">
          <svg className="w-4 h-4 animate-spin text-text-tertiary" fill="none" viewBox="0 0 24 24">
            <circle className="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" strokeWidth="4" />
            <path className="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4z" />
          </svg>
        </div>
      )}
      {noData && (
        <div style={{ height: chartHeight }} className="flex items-center justify-center">
          <p className="text-[10px] text-text-tertiary">Not available</p>
        </div>
      )}
      {isEmpty && !noData && !isLoading && (
        <div style={{ height: chartHeight }} className="flex items-center justify-center">
          <p className="text-[10px] text-text-tertiary">No data</p>
        </div>
      )}
      {!isLoading && chartData.length > 0 && (
        <ResponsiveContainer width="100%" height={chartHeight}>
          <AreaChart data={chartData}>
            <defs>
              <linearGradient id={`grad-${metric}`} x1="0" y1="0" x2="0" y2="1">
                <stop offset="0%" stopColor={color} stopOpacity={0.08} />
                <stop offset="100%" stopColor={color} stopOpacity={0.08} />
              </linearGradient>
            </defs>
            <XAxis
              dataKey="time"
              type="number"
              domain={['dataMin', 'dataMax']}
              tickFormatter={(ts: number) => {
                const d = new Date(ts * 1000)
                return timeRange === '7d' ? `${d.getMonth()+1}/${d.getDate()}` : `${d.getHours()}:${String(d.getMinutes()).padStart(2, '0')}`
              }}
              tick={{ fontSize: 11, fill: '#858585', fontFamily: 'Geist Mono Variable, monospace' }}
              axisLine={false}
              tickLine={false}
              minTickGap={40}
            />
            <YAxis
              tickFormatter={(v: number) => formatMetricValue(v, unit)}
              tick={{ fontSize: 11, fill: '#858585', fontFamily: 'Geist Mono Variable, monospace' }}
              axisLine={false}
              tickLine={false}
              width={50}
            />
            <Tooltip
              contentStyle={{ backgroundColor: '#141414', border: '1px solid #242424', borderRadius: '8px', fontSize: '12px', color: '#FAFAFA' }}
              labelStyle={{ color: '#A3A3A3' }}
              cursor={{ stroke: '#3A3A3A' }}
              labelFormatter={(ts: number) => new Date(ts * 1000).toLocaleString()}
              formatter={(value: number) => [formatMetricValue(value, unit), label]}
            />
            <Area
              type="monotone"
              dataKey="value"
              stroke={color}
              strokeWidth={1.5}
              fill={`url(#grad-${metric})`}
              dot={false}
              isAnimationActive={false}
            />
          </AreaChart>
        </ResponsiveContainer>
      )}
    </div>
  )
}

function SharedSecretBindings({ appId, projectId, environments }: { appId: string; projectId: string; environments: string[] }) {
  const queryClient = useQueryClient()
  const [bindEnv, setBindEnv] = useState<Record<string, string>>({})

  const { data: bound } = useQuery({
    queryKey: ['appSharedSecrets', appId],
    queryFn: () => api.listAppSharedSecrets(appId),
  })

  const { data: available } = useQuery({
    queryKey: ['sharedSecrets', projectId],
    queryFn: () => api.listSharedSecrets(projectId),
    enabled: !!projectId,
  })

  const bindMutation = useMutation({
    mutationFn: ({ name, environment }: { name: string; environment: string }) => api.bindSharedSecret(appId, name, environment),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['appSharedSecrets', appId] })
      queryClient.invalidateQueries({ queryKey: ['app', appId] })
    },
  })

  const unbindMutation = useMutation({
    mutationFn: ({ name, environment }: { name: string; environment: string }) => api.unbindSharedSecret(appId, name, environment),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['appSharedSecrets', appId] })
      queryClient.invalidateQueries({ queryKey: ['app', appId] })
    },
  })

  const boundItems: { name: string; environments: string[] }[] = bound?.items || []
  const boundNames = boundItems.map((b) => b.name)
  const unbound = (available?.items || []).filter((s: any) => !boundNames.includes(s.name))
  // Secrets that are bound but not to all environments yet
  const partiallyBound = (available?.items || []).filter((s: any) => {
    const b = boundItems.find((bi) => bi.name === s.name)
    return b && b.environments.length < environments.length
  })

  return (
    <section className="card p-5">
      <h3 className="section-title mb-4">Shared Secrets</h3>
      <p className="text-xs text-text-tertiary mb-4">
        Bind project-level shared secrets to specific environments of this app.
      </p>

      {boundItems.length > 0 && (
        <div className="space-y-2 mb-4">
          <label className="text-[12px] text-text-tertiary">Bound</label>
          {boundItems.map((binding) => {
            const secret = available?.items?.find((s: any) => s.name === binding.name)
            return (
              <div key={binding.name} className="bg-surface-2 rounded-lg px-4 py-3">
                <div className="flex items-center gap-3 mb-2">
                  <div className="w-7 h-7 rounded bg-status-healthy/10 flex items-center justify-center shrink-0">
                    <svg className="w-3.5 h-3.5 text-status-healthy" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
                      <path strokeLinecap="round" strokeLinejoin="round" d="M13.828 10.172a4 4 0 00-5.656 0l-4 4a4 4 0 105.656 5.656l1.102-1.101m-.758-4.899a4 4 0 005.656 0l4-4a4 4 0 00-5.656-5.656l-1.1 1.1" />
                    </svg>
                  </div>
                  <div className="flex-1 min-w-0">
                    <span className="text-sm font-mono text-text-primary">{binding.name}</span>
                    {secret?.keys && (
                      <div className="flex gap-1.5 mt-0.5">
                        {secret.keys.map((k: string) => (
                          <span key={k} className="px-1.5 py-0.5 bg-surface-3 rounded text-[10px] font-mono text-text-tertiary">{k}</span>
                        ))}
                      </div>
                    )}
                  </div>
                  <button
                    onClick={() => {
                      if (confirm(`Unbind "${binding.name}" from all environments?`)) {
                        unbindMutation.mutate({ name: binding.name, environment: '' })
                      }
                    }}
                    disabled={unbindMutation.isPending}
                    className="text-xs text-text-tertiary hover:text-status-failed transition-colors px-2 py-1"
                    title="Unbind from all environments"
                  >
                    Unbind
                  </button>
                </div>
                <div className="flex flex-wrap gap-1.5 ml-10">
                  {binding.environments.map((env) => (
                    <span key={env} className="inline-flex items-center gap-1 px-2 py-0.5 bg-surface-4 text-text-primary rounded text-[11px] font-mono">
                      {env}
                      <button
                        onClick={() => unbindMutation.mutate({ name: binding.name, environment: env })}
                        disabled={unbindMutation.isPending}
                        className="hover:text-status-failed transition-colors ml-0.5"
                        title={`Unbind from ${env}`}
                      >
                        ×
                      </button>
                    </span>
                  ))}
                </div>
              </div>
            )
          })}
        </div>
      )}

      {(unbound.length > 0 || partiallyBound.length > 0) && (
        <div className="space-y-2">
          <label className="text-[12px] text-text-tertiary">Available</label>
          {[...unbound, ...partiallyBound]
            .filter((s: any, i: number, arr: any[]) => arr.findIndex((x: any) => x.name === s.name) === i)
            .map((s: any) => {
              const existingBinding = boundItems.find((b) => b.name === s.name)
              const availableEnvs = environments.filter((e) => !existingBinding?.environments.includes(e))
              const selectedEnv = bindEnv[s.name] || availableEnvs[0] || ''
              return (
                <div key={s.name} className="flex items-center justify-between bg-surface-1 border border-border-subtle rounded-lg px-4 py-3">
                  <div className="flex items-center gap-3">
                    <div className="w-7 h-7 rounded bg-surface-3 flex items-center justify-center shrink-0">
                      <svg className="w-3.5 h-3.5 text-text-tertiary" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
                        <path strokeLinecap="round" strokeLinejoin="round" d="M13.828 10.172a4 4 0 00-5.656 0l-4 4a4 4 0 105.656 5.656l1.102-1.101m-.758-4.899a4 4 0 005.656 0l4-4a4 4 0 00-5.656-5.656l-1.1 1.1" />
                      </svg>
                    </div>
                    <div>
                      <span className="text-sm font-mono text-text-primary">{s.name}</span>
                      {s.keys && (
                        <div className="flex gap-1.5 mt-0.5">
                          {s.keys.map((k: string) => (
                            <span key={k} className="px-1.5 py-0.5 bg-surface-3 rounded text-[10px] font-mono text-text-tertiary">{k}</span>
                          ))}
                        </div>
                      )}
                    </div>
                  </div>
                  <div className="flex items-center gap-2">
                    <select
                      value={selectedEnv}
                      onChange={(e) => setBindEnv({ ...bindEnv, [s.name]: e.target.value })}
                      className="text-xs bg-surface-2 border border-border-subtle rounded px-2 py-1 text-text-primary"
                    >
                      {availableEnvs.map((env) => (
                        <option key={env} value={env}>{env}</option>
                      ))}
                    </select>
                    <button
                      onClick={() => selectedEnv && bindMutation.mutate({ name: s.name, environment: selectedEnv })}
                      disabled={bindMutation.isPending || !selectedEnv}
                      className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors"
                    >
                      Bind
                    </button>
                  </div>
                </div>
              )
            })}
        </div>
      )}

      {boundItems.length === 0 && unbound.length === 0 && (
        <p className="text-xs text-text-tertiary">No shared secrets in this project. Create them in Secrets → Shared Secrets.</p>
      )}

      {(bindMutation.isError || unbindMutation.isError) && (
        <p className="text-status-failed text-xs mt-2">{((bindMutation.error || unbindMutation.error) as Error)?.message}</p>
      )}
    </section>
  )
}

function EnvVarsSection({ appId, env }: { appId: string; env: string }) {
  const queryClient = useQueryClient()
  const { data, isLoading } = useQuery({
    queryKey: ['appEnvVars', appId, env],
    queryFn: () => api.listAppEnvVars(appId, env),
  })

  const [showAdd, setShowAdd] = useState(false)
  const [newKeys, setNewKeys] = useState([{ key: '', value: '' }])
  const [editMode, setEditMode] = useState(false)
  const [editKeys, setEditKeys] = useState<{ key: string; value: string }[]>([])
  const [envInput, setEnvInput] = useState('')
  const [showEnvImport, setShowEnvImport] = useState(false)
  const fileInputRef = useRef<HTMLInputElement>(null)

  const addMutation = useMutation({
    mutationFn: (varData: Record<string, string>) => {
      return api.createAppEnvVars(appId, env, { data: varData })
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['appEnvVars', appId, env] })
      setShowAdd(false)
      setNewKeys([{ key: '', value: '' }])
      setEditMode(false)
      setEditKeys([])
      setShowEnvImport(false)
      setEnvInput('')
    },
  })

  const deleteMutation = useMutation({
    mutationFn: (key: string) => api.deleteAppEnvVarKey(appId, env, key),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['appEnvVars', appId, env] }),
  })

  const parsedEnv = parseEnvContent(envInput)
  const newKeyErrors = newKeys.map(kv => (kv.key ? secretKeyError(kv.key) : null))

  const handleEnvImport = () => {
    if (parsedEnv.invalidKeys.length > 0) return
    if (Object.keys(parsedEnv.data).length === 0) return
    addMutation.mutate(parsedEnv.data)
  }

  const handleFileUpload = (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    if (!file) return
    const reader = new FileReader()
    reader.onload = (ev) => {
      const content = ev.target?.result as string
      setEnvInput(content)
    }
    reader.readAsText(file)
    e.target.value = ''
  }

  const handleEditSubmit = () => {
    const varData: Record<string, string> = {}
    editKeys.forEach((kv) => { if (kv.key) varData[kv.key] = kv.value })
    if (Object.keys(varData).length === 0) return
    addMutation.mutate(varData)
  }

  if (isLoading) return <p className="text-xs text-text-tertiary">Loading environment variables...</p>

  const item = data?.items?.[0]
  const values: Record<string, string> = item?.values || {}
  const existingKeys: string[] = Object.keys(values)

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="text-xs text-text-tertiary">{existingKeys.length} variable{existingKeys.length !== 1 ? 's' : ''} in {env}</p>
        <div className="flex flex-wrap items-center gap-2 sm:gap-3">
          {existingKeys.length > 0 && <CopyEnvButton values={values} />}
          {existingKeys.length > 0 && (
            <button
              onClick={() => {
                setEditMode(!editMode)
                setEditKeys(existingKeys.map(k => ({ key: k, value: values[k] || '' })))
                setShowAdd(false)
                setShowEnvImport(false)
              }}
              className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors font-mono"
            >
              {editMode ? 'Cancel Edit' : 'Edit Values'}
            </button>
          )}
          <button
            onClick={() => {
              setShowEnvImport(!showEnvImport)
              setShowAdd(false)
              setEditMode(false)
            }}
            className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors font-mono"
          >
            {showEnvImport ? 'Cancel' : 'Import .env'}
          </button>
          <button
            onClick={() => {
              setShowAdd(!showAdd)
              setEditMode(false)
              setShowEnvImport(false)
            }}
            className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors font-mono"
          >
            + Add Variables
          </button>
        </div>
      </div>

      {existingKeys.length > 0 && !editMode && (
        <div className="space-y-1">
          {existingKeys.map((k: string) => (
            <div key={k} className="flex items-center justify-between px-3 py-2 bg-surface-1 border border-border rounded-lg group">
              <div className="flex items-center gap-3 min-w-0 flex-1">
                <span className="text-xs font-mono text-text-secondary flex-shrink-0">{k}</span>
                <span className="text-xs font-mono text-text-tertiary truncate">{values[k]}</span>
              </div>
              <button
                onClick={() => {
                  if (confirm(`Delete variable "${k}" from ${env}?`))
                    deleteMutation.mutate(k)
                }}
                className="text-xs text-text-tertiary hover:text-status-failed transition-colors opacity-0 group-hover:opacity-100 flex-shrink-0 ml-2"
              >
                Remove
              </button>
            </div>
          ))}
        </div>
      )}

      {editMode && (
        <div className="bg-surface-1 border border-border rounded-lg p-4 space-y-3">
          <div>
            <label className="label">Update Values</label>
            <p className="text-[11px] text-text-tertiary mb-2">Edit values for existing variables. All keys will be saved.</p>
            <div className="space-y-2">
              {editKeys.map((kv, i) => (
                <div key={kv.key} className="flex gap-2 items-center">
                  <span className="font-mono text-xs text-text-secondary w-40 truncate flex-shrink-0">{kv.key}</span>
                  <input
                    value={kv.value}
                    onChange={(e) => { const u = [...editKeys]; u[i].value = e.target.value; setEditKeys(u) }}
                    placeholder="value"
                    className="input-field flex-1 font-mono text-xs"
                  />
                </div>
              ))}
            </div>
          </div>
          <div className="flex gap-3">
            <button
              type="button"
              onClick={handleEditSubmit}
              disabled={addMutation.isPending}
              className="btn-primary text-xs"
            >
              {addMutation.isPending ? 'Saving...' : 'Update'}
            </button>
            <button type="button" onClick={() => setEditMode(false)} className="btn-ghost text-xs">Cancel</button>
          </div>
          {addMutation.isError && (
            <p className="text-status-failed text-xs">{(addMutation.error as Error).message}</p>
          )}
        </div>
      )}

      {showEnvImport && (
        <div className="bg-surface-1 border border-border rounded-lg p-4 space-y-3">
          <div>
            <div className="flex items-center justify-between mb-2">
              <label className="label mb-0">Import .env File</label>
              <button
                type="button"
                onClick={() => fileInputRef.current?.click()}
                className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors font-mono"
              >
                Upload file
              </button>
              <input ref={fileInputRef} type="file" accept=".env,.env.*,text/plain" onChange={handleFileUpload} className="hidden" />
            </div>
            <p className="text-[11px] text-text-tertiary mb-2">Paste .env content below or upload a file. Format: KEY=value (one per line, # comments ignored).</p>
            <textarea
              value={envInput}
              onChange={(e) => setEnvInput(e.target.value)}
              placeholder={"NODE_ENV=production\nLOG_LEVEL=info\n# Comments are ignored"}
              rows={6}
              className="input-field font-mono text-xs w-full"
              spellCheck={false}
            />
            {envInput && (
              <p className="text-[11px] text-text-tertiary mt-1">
                {Object.keys(parsedEnv.data).length} variable{Object.keys(parsedEnv.data).length !== 1 ? 's' : ''} detected
              </p>
            )}
            {parsedEnv.invalidKeys.length > 0 && (
              <div className="text-[11px] text-status-failed mt-1 space-y-1">
                <p>
                  {parsedEnv.invalidKeys.length} line{parsedEnv.invalidKeys.length !== 1 ? 's' : ''} cannot be used as a
                  key. Multi-line values such as PEM certificates must be on a single line.
                </p>
                {parsedEnv.invalidKeys.slice(0, 3).map(k => (
                  <p key={k} className="font-mono break-all">{truncateSecretKey(k)}</p>
                ))}
              </div>
            )}
          </div>
          <div className="flex gap-3">
            <button
              type="button"
              onClick={handleEnvImport}
              disabled={addMutation.isPending || parsedEnv.invalidKeys.length > 0 || Object.keys(parsedEnv.data).length === 0}
              className="btn-primary text-xs"
            >
              {addMutation.isPending ? 'Importing...' : 'Import'}
            </button>
            <button type="button" onClick={() => { setShowEnvImport(false); setEnvInput('') }} className="btn-ghost text-xs">Cancel</button>
          </div>
          {addMutation.isError && (
            <p className="text-status-failed text-xs">{(addMutation.error as Error).message}</p>
          )}
        </div>
      )}

      {showAdd && (
        <form
          onSubmit={(e) => {
            e.preventDefault()
            if (newKeyErrors.some(Boolean)) return
            const varData: Record<string, string> = {}
            newKeys.forEach((kv) => { if (kv.key) varData[kv.key] = kv.value })
            addMutation.mutate(varData)
          }}
          className="bg-surface-1 border border-border rounded-lg p-4 space-y-3"
        >
          <div>
            <label className="label">Key-Value Pairs</label>
            <div className="space-y-2">
              {newKeys.map((kv, i) => (
                <div key={i} className="space-y-1">
                  <div className="flex gap-2">
                    <input
                      value={kv.key}
                      onChange={(e) => { const u = [...newKeys]; u[i].key = e.target.value; setNewKeys(u) }}
                      placeholder="KEY"
                      className={`input-field flex-1 font-mono text-xs ${newKeyErrors[i] ? 'border-status-failed' : ''}`}
                    />
                    <input
                      value={kv.value}
                      onChange={(e) => { const u = [...newKeys]; u[i].value = e.target.value; setNewKeys(u) }}
                      placeholder="value"
                      className="input-field flex-1 font-mono text-xs"
                    />
                    {newKeys.length > 1 && (
                      <button type="button" onClick={() => setNewKeys(newKeys.filter((_, idx) => idx !== i))} className="px-2 text-text-tertiary hover:text-status-failed transition-colors">
                        <svg className="w-4 h-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
                          <path strokeLinecap="round" strokeLinejoin="round" d="M6 18L18 6M6 6l12 12" />
                        </svg>
                      </button>
                    )}
                  </div>
                  {newKeyErrors[i] && <p className="text-[11px] text-status-failed">{newKeyErrors[i]}</p>}
                </div>
              ))}
            </div>
            <button type="button" onClick={() => setNewKeys([...newKeys, { key: '', value: '' }])} className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors mt-2 font-mono">
              + Add another
            </button>
          </div>
          <div className="flex gap-3">
            <button type="submit" disabled={addMutation.isPending || newKeyErrors.some(Boolean) || !newKeys.some(kv => kv.key)} className="btn-primary text-xs">
              {addMutation.isPending ? 'Saving...' : 'Save'}
            </button>
            <button type="button" onClick={() => setShowAdd(false)} className="btn-ghost text-xs">Cancel</button>
          </div>
          {addMutation.isError && (
            <p className="text-status-failed text-xs">{(addMutation.error as Error).message}</p>
          )}
        </form>
      )}
    </div>
  )
}

function EnvSecrets({ appId, env, projectId }: { appId: string; env: string; projectId?: string }) {
  const queryClient = useQueryClient()
  const { data, isLoading } = useQuery({
    queryKey: ['appEnvSecrets', appId, env],
    queryFn: () => api.listAppEnvSecrets(appId, env),
  })

  const role = useUserRole()
  const isAdmin = role === 'admin'
  const isProjectOwner = useIsProjectOwner(projectId)
  const canReveal = isAdmin || isProjectOwner
  const [showAdd, setShowAdd] = useState(false)
  const [newKeys, setNewKeys] = useState([{ key: '', value: '' }])
  const [editMode, setEditMode] = useState(false)
  const [editKeys, setEditKeys] = useState<{ key: string; value: string }[]>([])
  const [envInput, setEnvInput] = useState('')
  const [showEnvImport, setShowEnvImport] = useState(false)
  const [revealed, setRevealed] = useState<Record<string, string> | null>(null)
  const [revealLoading, setRevealLoading] = useState(false)
  const fileInputRef = useRef<HTMLInputElement>(null)

  const addMutation = useMutation({
    mutationFn: (secretData: Record<string, string>) => {
      return api.createAppEnvSecret(appId, env, { data: secretData })
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['appEnvSecrets', appId, env] })
      setShowAdd(false)
      setNewKeys([{ key: '', value: '' }])
      setEditMode(false)
      setEditKeys([])
      setShowEnvImport(false)
      setEnvInput('')
      setRevealed(null)
    },
  })

  const deleteMutation = useMutation({
    mutationFn: (key: string) => api.deleteAppEnvSecretKey(appId, env, key),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['appEnvSecrets', appId, env] }),
  })

  const parsedEnv = parseEnvContent(envInput)
  const newKeyErrors = newKeys.map(kv => (kv.key ? secretKeyError(kv.key) : null))

  const handleEnvImport = () => {
    if (parsedEnv.invalidKeys.length > 0) return
    if (Object.keys(parsedEnv.data).length === 0) return
    addMutation.mutate(parsedEnv.data)
  }

  const handleFileUpload = (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    if (!file) return
    const reader = new FileReader()
    reader.onload = (ev) => {
      const content = ev.target?.result as string
      setEnvInput(content)
    }
    reader.readAsText(file)
    e.target.value = ''
  }

  const handleEditSubmit = () => {
    const secretData: Record<string, string> = {}
    editKeys.forEach((kv) => { if (kv.key && kv.value) secretData[kv.key] = kv.value })
    if (Object.keys(secretData).length === 0) return
    addMutation.mutate(secretData)
  }

  useEffect(() => {
    if (!revealed) return
    const timer = setTimeout(() => setRevealed(null), 30000)
    return () => clearTimeout(timer)
  }, [revealed])

  const handleReveal = async () => {
    setRevealLoading(true)
    try {
      const res = await api.revealAppEnvSecretValues(appId, env)
      setRevealed(res.values)
      setEditMode(false)
      setShowAdd(false)
      setShowEnvImport(false)
    } catch {
      setRevealed(null)
    } finally {
      setRevealLoading(false)
    }
  }

  if (isLoading) return <p className="text-xs text-text-tertiary">Loading secrets...</p>

  const existingKeys: string[] = data?.items?.[0]?.keys || []

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="text-xs text-text-tertiary">{existingKeys.length} key{existingKeys.length !== 1 ? 's' : ''} in {env}</p>
        <div className="flex flex-wrap items-center gap-2 sm:gap-3">
          {existingKeys.length > 0 && (
            <button
              onClick={() => {
                setEditMode(!editMode)
                setEditKeys(existingKeys.map(k => ({ key: k, value: '' })))
                setShowAdd(false)
                setShowEnvImport(false)
                setRevealed(null)
              }}
              className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors font-mono"
            >
              {editMode ? 'Cancel Edit' : 'Edit Values'}
            </button>
          )}
          <button
            onClick={() => {
              setShowEnvImport(!showEnvImport)
              setShowAdd(false)
              setEditMode(false)
              setRevealed(null)
            }}
            className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors font-mono"
          >
            {showEnvImport ? 'Cancel' : 'Import .env'}
          </button>
          <button
            onClick={() => {
              setShowAdd(!showAdd)
              setEditMode(false)
              setShowEnvImport(false)
              setRevealed(null)
            }}
            className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors font-mono"
          >
            + Add Keys
          </button>
          {canReveal && existingKeys.length > 0 && !revealed && (
            <button
              onClick={handleReveal}
              disabled={revealLoading}
              className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors font-mono disabled:opacity-60"
            >
              {revealLoading ? 'Loading...' : 'Reveal'}
            </button>
          )}
          {revealed && (
            <button
              onClick={() => setRevealed(null)}
              className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors font-mono"
            >
              Hide
            </button>
          )}
        </div>
      </div>

      {revealed && (
        <div className="bg-surface-1 border border-border rounded-lg p-3">
          <div className="flex items-center justify-between mb-2">
            <span className="text-[11px] font-mono text-yellow-500">Values visible (auto-hides in 30s)</span>
            <CopyEnvButton values={revealed} />
          </div>
          <div className="space-y-1">
            {Object.entries(revealed).map(([k, v]) => (
              <div key={k} className="flex items-center gap-2 font-mono text-xs">
                <span className="text-text-tertiary min-w-[140px]">{k}</span>
                <span className="text-text-primary bg-surface-3 px-2 py-0.5 rounded select-all break-all">{v}</span>
              </div>
            ))}
          </div>
        </div>
      )}

      {existingKeys.length > 0 && !editMode && (
        <div className="space-y-1">
          {existingKeys.map((k: string) => (
            <div key={k} className="flex items-center justify-between px-3 py-2 bg-surface-1 border border-border rounded-lg group">
              <span className="text-xs font-mono text-text-secondary min-w-0 truncate">{k}</span>
              <button
                onClick={() => {
                  if (confirm(`Delete key "${k}" from ${env} secrets?`))
                    deleteMutation.mutate(k)
                }}
                className="text-xs text-text-tertiary hover:text-status-failed transition-colors opacity-0 group-hover:opacity-100 flex-shrink-0 ml-2"
              >
                Remove
              </button>
            </div>
          ))}
        </div>
      )}

      {editMode && (
        <div className="bg-surface-1 border border-border rounded-lg p-4 space-y-3">
          <div>
            <label className="label">Update Values</label>
            <p className="text-[11px] text-text-tertiary mb-2">Enter new values for existing keys. Only keys with values will be updated.</p>
            <div className="space-y-2">
              {editKeys.map((kv, i) => (
                <div key={kv.key} className="flex gap-2 items-center">
                  <span className="font-mono text-xs text-text-secondary w-40 truncate flex-shrink-0">{kv.key}</span>
                  <RevealableInput
                    value={kv.value}
                    onChange={(e) => { const u = [...editKeys]; u[i].value = e.target.value; setEditKeys(u) }}
                    placeholder="new value"
                    type="password"
                    className="input-field flex-1"
                  />
                </div>
              ))}
            </div>
          </div>
          <div className="flex gap-3">
            <button
              type="button"
              onClick={handleEditSubmit}
              disabled={addMutation.isPending || !editKeys.some(kv => kv.value)}
              className="btn-primary text-xs"
            >
              {addMutation.isPending ? 'Saving...' : 'Update'}
            </button>
            <button type="button" onClick={() => setEditMode(false)} className="btn-ghost text-xs">Cancel</button>
          </div>
          {addMutation.isError && (
            <p className="text-status-failed text-xs">{(addMutation.error as Error).message}</p>
          )}
        </div>
      )}

      {showEnvImport && (
        <div className="bg-surface-1 border border-border rounded-lg p-4 space-y-3">
          <div>
            <div className="flex items-center justify-between mb-2">
              <label className="label mb-0">Import .env File</label>
              <button
                type="button"
                onClick={() => fileInputRef.current?.click()}
                className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors font-mono"
              >
                Upload file
              </button>
              <input ref={fileInputRef} type="file" accept=".env,.env.*,text/plain" onChange={handleFileUpload} className="hidden" />
            </div>
            <p className="text-[11px] text-text-tertiary mb-2">Paste .env content below or upload a file. Format: KEY=value (one per line, # comments ignored).</p>
            <textarea
              value={envInput}
              onChange={(e) => setEnvInput(e.target.value)}
              placeholder={"DATABASE_URL=postgres://...\nAPI_KEY=sk-...\n# Comments are ignored"}
              rows={6}
              className="input-field font-mono text-xs w-full"
              spellCheck={false}
            />
            {envInput && (
              <p className="text-[11px] text-text-tertiary mt-1">
                {Object.keys(parsedEnv.data).length} key{Object.keys(parsedEnv.data).length !== 1 ? 's' : ''} detected
              </p>
            )}
            {parsedEnv.invalidKeys.length > 0 && (
              <div className="text-[11px] text-status-failed mt-1 space-y-1">
                <p>
                  {parsedEnv.invalidKeys.length} line{parsedEnv.invalidKeys.length !== 1 ? 's' : ''} cannot be used as a
                  key. Multi-line values such as PEM certificates must be on a single line.
                </p>
                {parsedEnv.invalidKeys.slice(0, 3).map(k => (
                  <p key={k} className="font-mono break-all">{truncateSecretKey(k)}</p>
                ))}
              </div>
            )}
          </div>
          <div className="flex gap-3">
            <button
              type="button"
              onClick={handleEnvImport}
              disabled={addMutation.isPending || parsedEnv.invalidKeys.length > 0 || Object.keys(parsedEnv.data).length === 0}
              className="btn-primary text-xs"
            >
              {addMutation.isPending ? 'Importing...' : 'Import'}
            </button>
            <button type="button" onClick={() => { setShowEnvImport(false); setEnvInput('') }} className="btn-ghost text-xs">Cancel</button>
          </div>
          {addMutation.isError && (
            <p className="text-status-failed text-xs">{(addMutation.error as Error).message}</p>
          )}
        </div>
      )}

      {showAdd && (
        <form
          onSubmit={(e) => {
            e.preventDefault()
            if (newKeyErrors.some(Boolean)) return
            const secretData: Record<string, string> = {}
            newKeys.forEach((kv) => { if (kv.key) secretData[kv.key] = kv.value })
            addMutation.mutate(secretData)
          }}
          className="bg-surface-1 border border-border rounded-lg p-4 space-y-3"
        >
          <div>
            <label className="label">Key-Value Pairs</label>
            <div className="space-y-2">
              {newKeys.map((kv, i) => (
                <div key={i} className="space-y-1">
                  <div className="flex gap-2">
                    <input
                      value={kv.key}
                      onChange={(e) => { const u = [...newKeys]; u[i].key = e.target.value; setNewKeys(u) }}
                      placeholder="KEY"
                      className={`input-field w-1/3 font-mono text-xs ${newKeyErrors[i] ? 'border-status-failed' : ''}`}
                    />
                    <RevealableInput
                      value={kv.value}
                      onChange={(e) => { const u = [...newKeys]; u[i].value = e.target.value; setNewKeys(u) }}
                      placeholder="value"
                      type="password"
                      className="input-field flex-1"
                    />
                    {newKeys.length > 1 && (
                      <button type="button" onClick={() => setNewKeys(newKeys.filter((_, idx) => idx !== i))} className="px-2 text-text-tertiary hover:text-status-failed transition-colors">
                        <svg className="w-4 h-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
                          <path strokeLinecap="round" strokeLinejoin="round" d="M6 18L18 6M6 6l12 12" />
                        </svg>
                      </button>
                    )}
                  </div>
                  {newKeyErrors[i] && <p className="text-[11px] text-status-failed">{newKeyErrors[i]}</p>}
                </div>
              ))}
            </div>
            <button type="button" onClick={() => setNewKeys([...newKeys, { key: '', value: '' }])} className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors mt-2 font-mono">
              + Add another
            </button>
          </div>
          <div className="flex gap-3">
            <button type="submit" disabled={addMutation.isPending || newKeyErrors.some(Boolean) || !newKeys.some(kv => kv.key)} className="btn-primary text-xs">
              {addMutation.isPending ? 'Saving...' : 'Save'}
            </button>
            <button type="button" onClick={() => setShowAdd(false)} className="btn-ghost text-xs">Cancel</button>
          </div>
          {addMutation.isError && (
            <p className="text-status-failed text-xs">{(addMutation.error as Error).message}</p>
          )}
        </form>
      )}
    </div>
  )
}

function InfoItem({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div>
      <p className="text-meta text-text-tertiary mb-1">{label}</p>
      {children}
    </div>
  )
}

function ConfigItem({ label, value, mono, copy }: { label: string; value?: any; mono?: boolean; accent?: boolean; copy?: boolean }) {
  const has = value !== undefined && value !== null && value !== ''
  return (
    <div className="flex items-center justify-between gap-4 py-2.5 min-h-[40px]">
      <dt className="text-meta text-text-tertiary shrink-0">{label}</dt>
      <dd className={`min-w-0 flex items-center gap-1 text-right ${mono ? 'font-mono text-tech' : 'text-body'} ${has ? 'text-text-primary' : 'text-text-tertiary'}`}>
        <span className="truncate" title={has ? String(value) : undefined}>{has ? value : '—'}</span>
        {copy && has && <CopyButton value={String(value)} label={`Copy ${label.toLowerCase()}`} />}
      </dd>
    </div>
  )
}

function SummaryCell({ label, children, className = '', title }: { label: string; children: React.ReactNode; className?: string; title?: string }) {
  return (
    <div className={`px-4 py-3.5 min-w-0 ${className}`} title={title}>
      <p className="text-meta text-text-tertiary">{label}</p>
      <div className="mt-1 text-body font-medium text-text-primary min-w-0 truncate">{children}</div>
    </div>
  )
}

/** Short tag with copy, expandable to the full reference (PRD §5). */
function ImageRef({ value }: { value: string }) {
  const [expanded, setExpanded] = useState(false)
  return (
    <div className="flex items-start gap-1 min-w-0">
      <button
        type="button"
        onClick={() => setExpanded((v) => !v)}
        aria-expanded={expanded}
        title={expanded ? 'Show tag only' : 'Show full reference'}
        className={`min-w-0 text-left font-mono text-tech text-text-primary hover:underline underline-offset-4 decoration-border-strong ${expanded ? 'break-all whitespace-normal' : 'truncate'}`}
      >
        {expanded ? value : imageTag(value)}
      </button>
      <CopyButton value={value} label="Copy image reference" className="-my-1" />
    </div>
  )
}

function DnsRow({ label, value, note }: { label: string; value: string; note?: string }) {
  return (
    <div className="flex flex-col sm:flex-row sm:items-center gap-x-3 min-h-[28px] py-0.5">
      <dt className={`sm:w-28 shrink-0 text-meta text-text-tertiary ${label ? '' : 'hidden sm:block'}`}>{label}</dt>
      <dd className="min-w-0 flex items-center gap-1">
        <code className="font-mono text-tech text-text-primary select-all break-all">{value}</code>
        {note && <span className="font-mono text-[12px] text-text-tertiary">{note}</span>}
        <CopyButton value={value} label={`Copy ${value}`} />
      </dd>
    </div>
  )
}

function ScheduledDeploymentsTab({ appId, projectId, environments, pullSecret, appRepository }: {
  appId: string
  projectId: string
  environments: string[]
  /** Registry credential the image and tag pickers list through. */
  pullSecret?: string
  /** Used to offer tags when this schedule does not override the repository. */
  appRepository?: string
}) {
  const queryClient = useQueryClient()
  const [showForm, setShowForm] = useState(false)
  const [env, setEnv] = useState(environments[0] || '')
  const [image, setImage] = useState('')
  const [tag, setTag] = useState('')
  const [scheduledAt, setScheduledAt] = useState('')

  const { data } = useQuery({
    queryKey: ['scheduledDeployments', projectId],
    queryFn: () => api.listScheduledDeployments(projectId),
    refetchInterval: 15000,
  })

  const createMutation = useMutation({
    mutationFn: () => api.createScheduledDeployment(projectId, {
      appId,
      environment: env,
      image,
      tag,
      scheduledAt: new Date(scheduledAt).toISOString(),
    }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['scheduledDeployments', projectId] })
      setShowForm(false)
      setImage('')
      setTag('')
      setScheduledAt('')
    },
  })

  const cancelMutation = useMutation({
    mutationFn: (id: string) => api.cancelScheduledDeployment(projectId, id),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['scheduledDeployments', projectId] }),
  })

  const items = (data?.items || []).filter((d: any) => d.appId === appId)

  const statusColors: Record<string, string> = {
    pending: 'text-status-pending bg-status-pending/10',
    running: 'text-text-primary bg-surface-4',
    completed: 'text-status-running bg-status-running/10',
    failed: 'text-status-failed bg-status-failed/10',
    cancelled: 'text-text-tertiary bg-surface-3',
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h3 className="section-title">Scheduled Deployments</h3>
        <button onClick={() => setShowForm(!showForm)} className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors">
          {showForm ? 'Cancel' : '+ Schedule Deploy'}
        </button>
      </div>

      {showForm && (
        <form onSubmit={(e) => { e.preventDefault(); createMutation.mutate() }} className="card p-4 space-y-3">
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div>
              <label className="label">Environment</label>
              <select value={env} onChange={e => setEnv(e.target.value)} className="input-field text-xs">
                {environments.map(e => (
                  <option key={e} value={e}>{e}</option>
                ))}
              </select>
            </div>
            <div>
              <label className="label">Schedule At</label>
              <input
                type="datetime-local"
                value={scheduledAt}
                onChange={e => setScheduledAt(e.target.value)}
                min={(() => { const d = new Date(); return `${d.getFullYear()}-${String(d.getMonth()+1).padStart(2,'0')}-${String(d.getDate()).padStart(2,'0')}T${String(d.getHours()).padStart(2,'0')}:${String(d.getMinutes()).padStart(2,'0')}`; })()}
                className="input-field text-xs"
                required
              />
            </div>
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div>
              <label className="label">Image (optional override)</label>
              <ImageRepositoryInput
                secretName={pullSecret}
                value={image}
                onChange={setImage}
                className="input-field text-xs w-full"
                placeholder={appRepository || 'e.g. myregistry/myapp'}
              />
            </div>
            <div>
              <label className="label">Tag</label>
              <ImageTagInput
                secretName={pullSecret}
                repository={image || appRepository}
                value={tag}
                onChange={setTag}
                className="input-field text-xs w-full"
                placeholder="e.g. v1.2.3"
              />
            </div>
          </div>
          <div className="flex gap-2">
            <button type="submit" disabled={createMutation.isPending || !scheduledAt} className="btn-primary text-xs">
              {createMutation.isPending ? 'Scheduling...' : 'Schedule'}
            </button>
            <button type="button" onClick={() => setShowForm(false)} className="btn-ghost text-xs">Cancel</button>
          </div>
          {createMutation.isError && <p className="text-xs text-status-failed">{(createMutation.error as Error).message}</p>}
        </form>
      )}

      {items.length === 0 ? (
        <p className="text-xs text-text-tertiary py-6 text-center">No scheduled deployments for this app</p>
      ) : (
        <div className="space-y-1.5">
          {items.map((sd: any) => (
            <div key={sd.id} className="card p-3 flex items-center justify-between group">
              <div className="min-w-0">
                <div className="flex items-center gap-2">
                  <span className={`text-[10px] font-mono px-1.5 py-0.5 rounded ${statusColors[sd.status] || ''}`}>
                    {sd.status}
                  </span>
                  <span className="text-xs text-text-secondary font-mono">{sd.environment || 'default'}</span>
                  {sd.image && <span className="text-xs text-text-tertiary">{sd.image}{sd.tag ? ':' + sd.tag : ''}</span>}
                </div>
                <div className="flex items-center gap-3 mt-1">
                  <span className="text-[11px] text-text-tertiary">
                    Scheduled: {new Date(sd.scheduledAt).toLocaleString()}
                  </span>
                  {sd.resultMessage && (
                    <span className="text-[11px] text-text-tertiary truncate max-w-xs">{sd.resultMessage}</span>
                  )}
                </div>
              </div>
              {sd.status === 'pending' && (
                <button
                  onClick={() => { if (confirm('Cancel this scheduled deployment?')) cancelMutation.mutate(sd.id) }}
                  className="text-xs text-text-tertiary hover:text-status-failed transition-colors opacity-0 group-hover:opacity-100"
                >
                  Cancel
                </button>
              )}
            </div>
          ))}
        </div>
      )}
    </div>
  )
}
