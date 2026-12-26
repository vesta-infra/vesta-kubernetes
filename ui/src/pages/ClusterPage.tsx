import { useCallback, useMemo, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, type ClusterResourceType, type ClusterTarget } from '../lib/api'
import { useUserRole } from '../lib/useRole'
import ReauthPrompt from '../components/ReauthPrompt'
import ClusterTerminal from '../components/ClusterTerminal'
import {
  Button, CopyButton, DataTable, Dialog, Drawer, EmptyState, ErrorState, Notice, PageHeader, Panel, SkeletonRows, TabBar,
  type Column, type SortDir,
} from '../components/ui'

// Laid out the way people look for things. Anything the cluster has that is not named here,
// custom resources included, follows under its API group.
const SECTIONS: [string, string[]][] = [
  ['Cluster', ['nodes', 'namespaces', 'events']],
  ['Workloads', ['pods', 'deployments.apps', 'statefulsets.apps', 'daemonsets.apps', 'replicasets.apps', 'jobs.batch', 'cronjobs.batch', 'horizontalpodautoscalers.autoscaling']],
  ['Configuration', ['configmaps', 'secrets', 'resourcequotas', 'limitranges']],
  ['Network', ['services', 'ingresses.networking.k8s.io', 'ingressclasses.networking.k8s.io', 'networkpolicies.networking.k8s.io', 'endpointslices.discovery.k8s.io']],
  ['Storage', ['persistentvolumes', 'persistentvolumeclaims', 'storageclasses.storage.k8s.io']],
  ['Access', ['serviceaccounts', 'roles.rbac.authorization.k8s.io', 'rolebindings.rbac.authorization.k8s.io', 'clusterroles.rbac.authorization.k8s.io', 'clusterrolebindings.rbac.authorization.k8s.io']],
]

const idOf = (r: ClusterResourceType) => (r.group ? `${r.resource}.${r.group}` : r.resource)

function sections(types: ClusterResourceType[]) {
  const left = new Map(types.map((t) => [idOf(t), t]))
  const out: { title: string; types: ClusterResourceType[] }[] = []
  for (const [title, ids] of SECTIONS) {
    const found = ids.flatMap((id) => { const t = left.get(id); left.delete(id); return t ? [t] : [] })
    if (found.length) out.push({ title, types: found })
  }
  const groups = new Map<string, ClusterResourceType[]>()
  for (const t of left.values()) groups.set(t.group || 'core', [...(groups.get(t.group || 'core') ?? []), t])
  for (const [title, list] of [...groups].sort(([a], [b]) => a.localeCompare(b))) out.push({ title, types: list })
  return out
}

type Unlocked = { id: string; until: number }
/** Runs an action with an unlock, asking for one first when needed. */
type WithUnlock = (why: string, run: (unlock: string) => void) => void

export default function ClusterPage() {
  const isAdmin = useUserRole() === 'admin'
  const access = useQuery({ queryKey: ['clusterAccess'], queryFn: api.getClusterAccess, enabled: isAdmin })

  if (!isAdmin) return <EmptyState icon="lock" title="Cluster access is for instance admins" />
  if (access.isLoading) return <SkeletonRows />
  if (access.error || !access.data) return <ErrorState error={access.error} onRetry={() => access.refetch()} />
  if (!access.data.enabled) return <TurnOn {...access.data} />
  return <Explorer terminal={access.data.terminal} />
}

function TurnOn({ namespace, release }: { namespace: string; release: string }) {
  const flags = [namespace !== 'vesta-system' && `--namespace ${namespace}`, release !== 'vesta' && `--release ${release}`].filter(Boolean)
  const command = ['vesta cluster-access enable', ...flags].join(' ')
  return (
    <div className="space-y-5">
      <PageHeader title="Cluster" meta="Every resource in the cluster, with editing and a kubectl terminal." />
      <Panel title="Cluster access is off">
        <div className="space-y-4 max-w-2xl text-body text-text-secondary">
          <p>To turn it on, run this from a computer where Helm can reach the cluster as an admin:</p>
          <div className="flex items-center gap-2 rounded-control border border-border bg-surface-1 px-3 py-2">
            <code className="flex-1 font-mono text-tech text-text-primary break-all">{command}</code>
            <CopyButton value={command} label="Copy command" />
          </div>
          <Notice tone="warning" title="This gives Vesta full control of the cluster">
            Anyone who takes over an instance admin&apos;s account, or Vesta itself, could then reach everything in it.
            To turn it off again, run the same command with <code className="font-mono">disable</code>.
          </Notice>
        </div>
      </Panel>
    </div>
  )
}

function Explorer({ terminal }: { terminal: boolean }) {
  const [params, setParams] = useSearchParams()
  const [unlocked, setUnlocked] = useState<Unlocked | null>(null)
  const [asking, setAsking] = useState<{ why: string; run: (unlock: string) => void } | null>(null)
  const [shell, setShell] = useState<string | null>(null)
  const types = useQuery({ queryKey: ['clusterResources'], queryFn: api.listClusterResources, staleTime: 60_000 })
  const mfa = useQuery({ queryKey: ['mfaStatus'], queryFn: api.mfaStatus })

  const withUnlock = useCallback<WithUnlock>((why, run) => {
    // A little early, so a request does not expire on its way.
    if (unlocked && unlocked.until - 10_000 > Date.now()) run(unlocked.id)
    else setAsking({ why, run })
  }, [unlocked])

  const all = types.data?.resources ?? []
  const kind = params.get('kind') || 'nodes'
  const type = all.find((t) => idOf(t) === kind)
  const choose = (id: string) => setParams((p) => {
    const next = new URLSearchParams(p)
    next.set('kind', id)
    return next
  })
  const grouped = useMemo(() => sections(all), [types.data]) // eslint-disable-line react-hooks/exhaustive-deps

  return (
    <div className="space-y-5">
      <PageHeader
        title="Cluster"
        meta="Every resource in the cluster. Changes here take effect right away."
        actions={terminal && !shell && (
          <Button icon="terminal" onClick={() => withUnlock('Open a terminal with full admin rights on the cluster.', setShell)}>Terminal</Button>
        )}
      />
      {/* A panel and not a dialog: a dialog takes Escape and Tab, which a shell needs. */}
      {shell && (
        <Panel title="Terminal" icon="terminal" actions={<Button size="sm" onClick={() => setShell(null)}>Close terminal</Button>}>
          <ClusterTerminal unlock={shell} />
        </Panel>
      )}
      {types.error ? <ErrorState error={types.error} onRetry={() => types.refetch()} /> : types.isLoading ? <SkeletonRows /> : (
        <div className="flex flex-col lg:flex-row gap-5 items-start">
          <select aria-label="Resource type" className="input-field lg:hidden" value={kind} onChange={(e) => choose(e.target.value)}>
            {grouped.map((s) => (
              <optgroup key={s.title} label={s.title}>{s.types.map((t) => <option key={idOf(t)} value={idOf(t)}>{t.kind}</option>)}</optgroup>
            ))}
          </select>
          <nav aria-label="Resource types" className="hidden lg:block w-52 shrink-0 max-h-[calc(100dvh-180px)] overflow-y-auto space-y-4">
            {grouped.map((s) => (
              <div key={s.title}>
                <p className="px-2 pb-1 text-[12px] font-medium text-text-tertiary truncate" title={s.title}>{s.title}</p>
                {s.types.map((t) => (
                  <button
                    key={idOf(t)} type="button" onClick={() => choose(idOf(t))} aria-current={idOf(t) === kind || undefined} title={t.kind}
                    className={`block w-full text-left truncate rounded-control px-2 py-1 text-meta ${idOf(t) === kind ? 'bg-surface-3 text-text-primary' : 'text-text-secondary hover:text-text-primary hover:bg-surface-4'}`}
                  >{t.kind}</button>
                ))}
              </div>
            ))}
          </nav>
          <div className="flex-1 min-w-0 w-full">
            {type
              ? <Objects key={kind} type={type} types={all} withUnlock={withUnlock} />
              : <EmptyState icon="server" title={`This cluster has no ${kind}`} />}
          </div>
        </div>
      )}

      <Dialog open={!!asking} onClose={() => setAsking(null)} title="Unlock changes" size="sm">
        {asking && (
          <div className="space-y-3">
            <p className="text-meta text-text-tertiary">You won&apos;t be asked again for 30 minutes, unless you leave this page.</p>
            <ReauthPrompt
              action={asking.why}
              hasPasskey={!!mfa.data?.methods?.includes('webauthn')}
              onCancel={() => setAsking(null)}
              onConfirmed={async (grant) => {
                const { why, run } = asking
                try {
                  const u = await api.unlockCluster(grant)
                  setUnlocked({ id: u.unlockId, until: Date.parse(u.expiresAt) })
                  setAsking(null)
                  run(u.unlockId)
                } catch (e: any) {
                  setAsking({ why: `${why} That did not work: ${e.message}`, run })
                }
              }}
            />
          </div>
        )}
      </Dialog>
    </div>
  )
}

type Row = { name: string; namespace?: string; cells: unknown[] }

function Objects({ type, types, withUnlock }: { type: ClusterResourceType; types: ClusterResourceType[]; withUnlock: WithUnlock }) {
  const [params, setParams] = useSearchParams()
  const [text, setText] = useState('')
  const [wide, setWide] = useState(false)
  const [sort, setSort] = useState<{ key: string; dir: SortDir }>()
  const [open, setOpen] = useState<Row | null>(null)
  const namespace = type.namespaced ? params.get('namespace') || '' : ''
  const target: ClusterTarget = { group: type.group, version: type.version, resource: type.resource, namespace }

  const namespaces = useQuery({
    queryKey: ['clusterNamespaces'], enabled: type.namespaced, staleTime: 30_000,
    queryFn: () => api.listClusterObjects({ group: '', version: 'v1', resource: 'namespaces' }),
  })
  const list = useInfiniteQuery({
    queryKey: ['clusterObjects', idOf(type), namespace],
    queryFn: ({ pageParam }) => api.listClusterObjects(target, { continue: pageParam }),
    initialPageParam: '',
    getNextPageParam: (last) => last.continue || undefined,
    refetchInterval: 10_000,
  })

  const defs = list.data?.pages[0]?.columns ?? []
  const needle = text.trim().toLowerCase()
  const rows: Row[] = (list.data?.pages ?? []).flatMap((p) => p.rows)
    .filter((r) => !needle || `${r.namespace ?? ''}/${r.name} ${r.cells.join(' ')}`.toLowerCase().includes(needle))
  if (sort) {
    const at = defs.findIndex((d) => d.name === sort.key)
    const value = (r: Row) => String(sort.key === ' ns' ? r.namespace ?? '' : r.cells[at] ?? '')
    rows.sort((a, b) => value(a).localeCompare(value(b), undefined, { numeric: true }) * (sort.dir === 'asc' ? 1 : -1))
  }

  const columns: Column<Row>[] = defs.flatMap((d, i) => (d.wide && !wide ? [] : [{
    key: d.name, header: d.name,
    // Kubernetes sends ages as text such as "5d" and "3h", which do not sort by time.
    sortable: d.name !== 'Age',
    cell: (r: Row) => i === 0
      ? <button type="button" className="font-mono text-tech text-text-primary hover:text-accent text-left break-all" onClick={() => setOpen(r)}>{String(r.cells[i] ?? r.name)}</button>
      : <span className="block max-w-[28rem] break-words">{String(r.cells[i] ?? '')}</span>,
  }]))
  if (type.namespaced && !namespace) columns.splice(1, 0, { key: ' ns', header: 'Namespace', sortable: true, cell: (r) => r.namespace })

  return (
    <Panel
      title={type.kind}
      meta={list.data && `${rows.length}${list.hasNextPage ? '+' : ''}`}
      bodyClassName="p-0"
      actions={<Button size="sm" icon="refresh" onClick={() => list.refetch()}>Refresh</Button>}
    >
      <div className="flex flex-wrap items-center gap-3 px-4 py-3 border-b border-border">
        <input className="input-field text-xs w-56" placeholder="Filter" aria-label="Filter" value={text} onChange={(e) => setText(e.target.value)} />
        {type.namespaced && (
          <select
            className="input-field text-xs w-auto" aria-label="Namespace" value={namespace}
            onChange={(e) => setParams((p) => {
              const next = new URLSearchParams(p)
              if (e.target.value) next.set('namespace', e.target.value)
              else next.delete('namespace')
              return next
            })}
          >
            <option value="">All namespaces</option>
            {namespace && !namespaces.data?.rows.some((r) => r.name === namespace) && <option>{namespace}</option>}
            {namespaces.data?.rows.map((r) => <option key={r.name}>{r.name}</option>)}
          </select>
        )}
        {defs.some((d) => d.wide) && (
          <label className="flex items-center gap-2 text-meta text-text-secondary">
            <input type="checkbox" checked={wide} onChange={(e) => setWide(e.target.checked)} /> More columns
          </label>
        )}
      </div>
      {list.isLoading ? <SkeletonRows /> : list.error && !list.data ? <ErrorState error={list.error} onRetry={() => list.refetch()} /> : (
        <>
          {list.error && <Notice tone="danger" className="m-4">Could not refresh: {list.error.message}</Notice>}
          <DataTable
            dense caption={type.kind} columns={columns} rows={rows} rowKey={(r) => `${r.namespace ?? ''}/${r.name}`} onRowClick={setOpen}
            sort={sort} onSort={(key) => setSort((s) => ({ key, dir: s?.key === key && s.dir === 'asc' ? 'desc' : 'asc' }))}
            empty={<EmptyState icon="server" title={needle ? 'Nothing matches' : 'None here'} />}
          />
          {list.hasNextPage && (
            <div className="p-3 text-center">
              <Button size="sm" onClick={() => list.fetchNextPage()} disabled={list.isFetchingNextPage}>Load more</Button>
              {needle && <p className="mt-2 text-meta text-text-tertiary">The filter only covers what is loaded.</p>}
            </div>
          )}
        </>
      )}
      {open && (
        <ObjectDrawer
          key={`${open.namespace}/${open.name}`} type={type} hasEvents={types.some((t) => idOf(t) === 'events')}
          target={{ ...target, namespace: open.namespace, name: open.name }} withUnlock={withUnlock} onClose={() => setOpen(null)}
        />
      )}
    </Panel>
  )
}

type Tab = 'yaml' | 'events' | 'logs'

function ObjectDrawer({ type, target, hasEvents, withUnlock, onClose }: {
  type: ClusterResourceType; target: ClusterTarget; hasEvents: boolean; withUnlock: WithUnlock; onClose: () => void
}) {
  const queryClient = useQueryClient()
  const [tab, setTab] = useState<Tab>('yaml')
  const [draft, setDraft] = useState<string | null>(null)
  const [confirming, setConfirming] = useState(false)
  const [typed, setTyped] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const key = ['clusterObject', target]
  // Not refreshed on its own: the text must not change under someone reading or editing it.
  const object = useQuery({
    queryKey: key, queryFn: () => api.getClusterObject(target), staleTime: Infinity, refetchOnMount: 'always',
    refetchOnWindowFocus: false, refetchOnReconnect: false, gcTime: 0,
  })
  const data = object.data
  const name = target.name!

  const act = async (run: () => Promise<void>) => {
    setBusy(true); setError('')
    try { await run() } catch (e: any) { setError(e.message) } finally { setBusy(false) }
  }
  const refreshLists = () => queryClient.invalidateQueries({ queryKey: ['clusterObjects'] })
  const reveal = (then?: (yaml: string) => void) => withUnlock(`Show the values in ${name}.`, (unlock) => act(async () => {
    const shown = await api.getClusterObject(target, unlock)
    queryClient.setQueryData(key, shown)
    then?.(shown.yaml)
  }))
  const save = () => withUnlock(`Change ${type.kind} ${name}.`, (unlock) => act(async () => {
    queryClient.setQueryData(key, await api.updateClusterObject(target, draft!, unlock))
    setDraft(null)
    refreshLists()
  }))
  const remove = () => withUnlock(`Delete ${type.kind} ${name}.`, (unlock) => act(async () => {
    await api.deleteClusterObject(target, data!.uid, unlock)
    refreshLists()
    onClose()
  }))
  const close = () => {
    if (draft !== null && draft !== data?.yaml && !window.confirm('Discard your changes?')) return
    onClose()
  }

  const tabs: { key: Tab; label: string }[] = [
    { key: 'yaml', label: 'YAML' },
    ...(hasEvents && type.resource !== 'events' ? [{ key: 'events' as const, label: 'Events' }] : []),
    ...(idOf(type) === 'pods' ? [{ key: 'logs' as const, label: 'Logs' }] : []),
  ]

  return (
    <Drawer
      open onClose={close} width={860} title={<span className="font-mono">{name}</span>}
      description={[type.kind, target.namespace].filter(Boolean).join(' in ')}
      footer={data && tab === 'yaml' && (draft !== null ? (
        <>
          <Button onClick={() => { setDraft(null); setError('') }} disabled={busy}>Cancel</Button>
          <Button variant="primary" onClick={save} disabled={busy || draft === data.yaml}>{busy ? 'Saving...' : 'Save'}</Button>
        </>
      ) : confirming ? (
        <>
          <input
            autoFocus className="input-field text-xs flex-1 font-mono" value={typed} onChange={(e) => setTyped(e.target.value)}
            placeholder={`Type ${name} to delete it`} aria-label={`Type ${name} to delete it`}
          />
          <Button onClick={() => { setConfirming(false); setTyped('') }} disabled={busy}>Cancel</Button>
          <Button variant="danger" onClick={remove} disabled={busy || typed !== name}>{busy ? 'Deleting...' : 'Delete'}</Button>
        </>
      ) : (
        <>
          {type.verbs.includes('delete') && <Button variant="danger" icon="trash" onClick={() => setConfirming(true)}>Delete</Button>}
          {data.hidden && <Button icon="eye" onClick={() => reveal()} disabled={busy}>Show values</Button>}
          {type.verbs.includes('update') && (
            <Button icon="pencil" disabled={busy} onClick={() => (data.hidden ? reveal(setDraft) : setDraft(data.yaml))}>Edit</Button>
          )}
        </>
      ))}
    >
      <div className="space-y-4">
        {tabs.length > 1 && draft === null && <TabBar tabs={tabs} active={tab} onChange={setTab} label="Details" />}
        {error && <Notice tone="danger">{error}</Notice>}
        {confirming && type.resource === 'namespaces' && <Notice tone="danger">Deleting a namespace deletes everything in it.</Notice>}
        {tab === 'yaml' && (object.isLoading ? <SkeletonRows /> : object.error ? <ErrorState error={object.error} onRetry={() => object.refetch()} /> : draft !== null ? (
          <textarea
            aria-label="YAML" spellCheck={false} value={draft} onChange={(e) => setDraft(e.target.value)}
            className="input-field w-full h-[65vh] font-mono text-xs leading-5 whitespace-pre overflow-x-auto"
          />
        ) : <pre className="rounded-lg border border-border bg-black p-4 text-xs leading-5 overflow-x-auto">{data?.yaml}</pre>)}
        {tab === 'events' && data && <ObjectEvents namespace={target.namespace} uid={data.uid} />}
        {tab === 'logs' && data && <ObjectLogs namespace={target.namespace!} name={name} containers={data.containers ?? []} />}
      </div>
    </Drawer>
  )
}

function ObjectEvents({ namespace, uid }: { namespace?: string; uid: string }) {
  const events = useQuery({
    queryKey: ['clusterEvents', uid], refetchInterval: 10_000,
    queryFn: () => api.listClusterObjects({ group: '', version: 'v1', resource: 'events', namespace }, { fieldSelector: `involvedObject.uid=${uid}` }),
  })
  if (events.isLoading) return <SkeletonRows />
  if (events.error || !events.data) return <ErrorState error={events.error} onRetry={() => events.refetch()} />
  const shown = ['Last Seen', 'Type', 'Reason', 'Message']
  return (
    <DataTable
      dense caption="Events" rows={events.data.rows} rowKey={(r) => r.name}
      columns={events.data.columns.flatMap((c, i) => (shown.includes(c.name) ? [{ key: c.name, header: c.name, cell: (r: Row) => String(r.cells[i] ?? '') }] : []))}
      empty={<EmptyState icon="clock" title="No recent events" body="Kubernetes keeps events for about an hour." />}
    />
  )
}

function ObjectLogs({ namespace, name, containers }: { namespace: string; name: string; containers: string[] }) {
  const [container, setContainer] = useState(containers[0] ?? '')
  const [previous, setPrevious] = useState(false)
  const logs = useQuery({
    queryKey: ['clusterLogs', namespace, name, container, previous], refetchInterval: 5_000, retry: false,
    queryFn: () => api.getClusterPodLogs(namespace, name, container, previous),
  })
  return (
    <div className="space-y-3">
      <div className="flex items-center gap-3">
        {containers.length > 1 && (
          <select aria-label="Container" className="input-field text-xs w-auto font-mono" value={container} onChange={(e) => setContainer(e.target.value)}>
            {containers.map((c) => <option key={c}>{c}</option>)}
          </select>
        )}
        <label className="flex items-center gap-2 text-meta text-text-secondary">
          <input type="checkbox" checked={previous} onChange={(e) => setPrevious(e.target.checked)} /> Before the last restart
        </label>
      </div>
      {logs.error ? <Notice tone="danger">{logs.error.message}</Notice> : (
        <pre className="rounded-lg border border-border bg-black p-4 text-xs leading-5 overflow-auto max-h-[60vh] whitespace-pre-wrap break-all">
          {logs.isLoading ? 'Loading...' : logs.data?.logs || 'No output.'}
        </pre>
      )}
    </div>
  )
}
