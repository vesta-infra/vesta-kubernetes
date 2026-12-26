import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, type ConfigSource, type ConfigSourceApp } from '../lib/api'
import { useUserRole } from '../lib/useRole'
import { RepositoryPicker, type RepositorySelection } from './RepositoryPicker'
import { BranchPicker } from './BranchPicker'
import { Button, Dialog } from './ui'

const STATUS: Record<ConfigSource['status'], { label: string; dot: string }> = {
  synced: { label: 'Synced', dot: 'bg-status-running' },
  outOfSync: { label: 'Differs from git', dot: 'bg-status-degraded' },
  error: { label: 'Error', dot: 'bg-status-failed' },
}

const useSources = (projectId: string) => useQuery({
  queryKey: ['configSources', projectId],
  queryFn: () => api.listConfigSources(projectId),
  refetchInterval: 15_000,
})

/** Apps described by YAML files in a git repository. */
export default function ConfigSourcesSection({ projectId }: { projectId: string }) {
  const canEdit = useUserRole() !== 'viewer'
  const [adding, setAdding] = useState(false)
  const { data, isLoading, error } = useSources(projectId)
  const exportFile = useMutation({
    mutationFn: () => api.exportConfig(projectId),
    onSuccess: blob => {
      const url = URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = url
      a.download = `${projectId}.yaml`
      a.click()
      URL.revokeObjectURL(url)
    },
  })
  const sources = data?.items ?? []

  return (
    <section className="card p-5">
      <div className="flex items-baseline justify-between gap-4 mb-1">
        <h3 className="section-title">Config from git</h3>
        <div className="flex gap-4">
          <button onClick={() => exportFile.mutate()} disabled={exportFile.isPending} className="text-xs text-text-secondary hover:text-text-primary hover:underline underline-offset-4">
            Download apps as YAML
          </button>
          {canEdit && (
            <button onClick={() => setAdding(v => !v)} className="text-xs text-text-primary hover:underline underline-offset-4">
              {adding ? 'Cancel' : '+ Add a repository'}
            </button>
          )}
        </div>
      </div>
      <p className="text-xs text-text-tertiary mb-4">
        Describe apps in YAML files and keep them in git. Vesta changes only the settings the files mention.
        Leave image tags out and your deploys keep choosing them.
      </p>
      {exportFile.isError && <p className="text-xs text-status-failed mb-3">{(exportFile.error as Error).message}</p>}

      {adding && <AddSourceForm projectId={projectId} onDone={() => setAdding(false)} />}
      {isLoading && <p className="text-xs text-text-tertiary">Loading…</p>}
      {error && <p className="text-xs text-status-failed">{(error as Error).message}</p>}
      {!isLoading && !error && sources.length === 0 && !adding && (
        <p className="text-xs text-text-tertiary">
          Nothing is synced from git. To start, download your apps as YAML, commit the file, then add the repository here.
        </p>
      )}
      <div className="space-y-3">
        {sources.map(s => <SourceRow key={s.id} source={s} canEdit={canEdit} />)}
      </div>
    </section>
  )
}

function AddSourceForm({ projectId, onDone }: { projectId: string; onDone: () => void }) {
  const queryClient = useQueryClient()
  const [repo, setRepo] = useState<RepositorySelection | null>(null)
  const [branch, setBranch] = useState('')
  const [path, setPath] = useState('')
  const [autoSync, setAutoSync] = useState(false)
  const [prune, setPrune] = useState(false)
  const create = useMutation({
    mutationFn: () => api.createConfigSource(projectId, {
      repository: repo!.repository, provider: repo!.provider, host: repo!.host, connectionId: repo!.connectionId,
      branch: branch || repo!.defaultBranch || 'main', path, autoSync, prune,
    }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['configSources', projectId] })
      queryClient.invalidateQueries({ queryKey: ['projectApps', projectId] })
      onDone()
    },
  })

  return (
    <form onSubmit={e => { e.preventDefault(); create.mutate() }} className="bg-surface-1 border border-border rounded-lg p-4 mb-3 space-y-3">
      <div>
        <label className="label">Repository</label>
        <RepositoryPicker value={repo?.repository ?? ''} provider={repo?.provider ?? ''} onSelect={sel => { setRepo(sel); setBranch(sel.defaultBranch ?? '') }} />
      </div>
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label className="label" htmlFor="config-branch">Branch</label>
          <BranchPicker id="config-branch" repository={repo?.repository} provider={repo?.provider} host={repo?.host} connectionId={repo?.connectionId} value={branch} onChange={setBranch} />
        </div>
        <div>
          <label className="label" htmlFor="config-path">Folder</label>
          <input id="config-path" value={path} onChange={e => setPath(e.target.value)} placeholder="deploy/vesta" className="input-field font-mono text-xs w-full" />
          <p className="text-[11px] text-text-tertiary mt-1">Folders inside it are read too. Empty means the whole repository.</p>
        </div>
      </div>
      <Options autoSync={autoSync} prune={prune} onAutoSync={setAutoSync} onPrune={setPrune} />
      {create.isError && <p className="text-xs text-status-failed">{(create.error as Error).message}</p>}
      <button type="submit" disabled={!repo || create.isPending} className="btn-primary text-xs">
        {create.isPending ? 'Reading the repository…' : autoSync ? 'Add and sync' : 'Add and compare'}
      </button>
    </form>
  )
}

function Options({ autoSync, prune, onAutoSync, onPrune, disabled }: {
  autoSync: boolean; prune: boolean; disabled?: boolean
  onAutoSync: (v: boolean) => void; onPrune: (v: boolean) => void
}) {
  return (
    <div className="space-y-1.5 text-xs text-text-secondary">
      <label className="flex items-start gap-2">
        <input type="checkbox" className="mt-0.5" checked={autoSync} disabled={disabled} onChange={e => onAutoSync(e.target.checked)} />
        <span>Sync automatically: when an app's file changes in git, apply it</span>
      </label>
      <label className="flex items-start gap-2">
        <input type="checkbox" className="mt-0.5" checked={prune} disabled={disabled} onChange={e => onPrune(e.target.checked)} />
        <span>Delete an app when it is removed from git</span>
      </label>
    </div>
  )
}

const ago = (iso?: string | null) => iso ? new Date(iso).toLocaleString() : 'never'

function SourceRow({ source, canEdit }: { source: ConfigSource; canEdit: boolean }) {
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const [confirm, setConfirm] = useState<'sync' | 'remove' | null>(null)
  const refresh = () => {
    queryClient.invalidateQueries({ queryKey: ['configSources', source.projectId] })
    queryClient.invalidateQueries({ queryKey: ['projectApps', source.projectId] })
  }
  const check = useMutation({ mutationFn: () => api.checkConfigSource(source.projectId, source.id), onSettled: refresh })
  const sync = useMutation({ mutationFn: () => api.syncConfigSource(source.projectId, source.id, source.commit), onSettled: () => { setConfirm(null); refresh() } })
  const update = useMutation({
    mutationFn: (options: { autoSync?: boolean; prune?: boolean }) => api.updateConfigSource(source.projectId, source.id, options),
    onSettled: refresh,
  })
  const remove = useMutation({ mutationFn: () => api.deleteConfigSource(source.projectId, source.id), onSettled: () => { setConfirm(null); refresh() } })

  const status = STATUS[source.status]
  const differing = source.apps.filter(a => a.action)
  const deleting = differing.filter(a => a.action === 'delete')
  const failure = (check.error || sync.error || update.error || remove.error) as Error | null
  const busy = check.isPending || sync.isPending

  return (
    <div className="border border-border rounded-lg p-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <p className="text-sm text-text-primary font-mono break-all">
            {source.repository}{source.path && `/${source.path}`} <span className="text-text-tertiary">({source.branch})</span>
          </p>
          <p className="text-[11px] text-text-tertiary mt-1 flex flex-wrap items-center gap-x-3 gap-y-1">
            <span className="inline-flex items-center gap-1.5 text-text-secondary">
              <span className={`w-1.5 h-1.5 rounded-full ${status.dot}`} />{status.label}
            </span>
            {source.commit && <span className="font-mono">{source.commit.slice(0, 8)}</span>}
            <span>Checked {ago(source.checkedAt)}</span>
            <span>Synced {ago(source.syncedAt)}</span>
          </p>
        </div>
        {canEdit && (
          <div className="flex gap-2">
            <button onClick={() => check.mutate()} disabled={busy} className="btn-ghost text-xs">{check.isPending ? 'Checking…' : 'Check now'}</button>
            <button onClick={() => setConfirm('sync')} disabled={busy || source.status === 'synced'} className="btn-primary text-xs">Sync</button>
          </div>
        )}
      </div>

      {source.error && <p role="alert" className="text-xs text-status-failed mt-3 whitespace-pre-wrap break-words">{source.error}</p>}
      {failure && <p role="alert" className="text-xs text-status-failed mt-3">{failure.message}</p>}

      {source.apps.length > 0 && (
        <div className="mt-3">
          <button onClick={() => setOpen(v => !v)} aria-expanded={open} className="text-xs text-text-primary hover:underline underline-offset-4">
            {open ? 'Hide apps' : `${source.apps.length} app${source.apps.length === 1 ? '' : 's'}${differing.length ? `, ${differing.length} to sync` : ''}`}
          </button>
          {open && <div className="mt-2 space-y-2">{source.apps.map(a => <AppDiff key={a.name} app={a} />)}</div>}
        </div>
      )}

      {canEdit && (
        <div className="mt-3 pt-3 border-t border-border-subtle flex flex-wrap items-end justify-between gap-3">
          <Options autoSync={source.autoSync} prune={source.prune} disabled={update.isPending}
            onAutoSync={autoSync => update.mutate({ autoSync })} onPrune={prune => update.mutate({ prune })} />
          <button onClick={() => setConfirm('remove')} className="text-xs text-text-tertiary hover:text-status-failed">Remove</button>
        </div>
      )}

      <Dialog open={confirm === 'sync'} onClose={() => setConfirm(null)} title="Sync from git?" size="lg"
        footer={<>
          <Button variant="ghost" onClick={() => setConfirm(null)}>Cancel</Button>
          <Button variant={deleting.length ? 'danger' : 'primary'} loading={sync.isPending} onClick={() => sync.mutate()}>
            {deleting.length ? `Sync and delete ${deleting.map(a => a.name).join(', ')}` : 'Sync'}
          </Button>
        </>}>
        {differing.length === 0
          ? <p className="text-meta text-text-secondary">Vesta reads the repository again and applies what it finds.</p>
          : <div className="space-y-2">{differing.map(a => <AppDiff key={a.name} app={a} />)}</div>}
      </Dialog>
      <Dialog open={confirm === 'remove'} onClose={() => setConfirm(null)} title="Stop syncing from this repository?" size="sm"
        footer={<>
          <Button variant="ghost" onClick={() => setConfirm(null)}>Cancel</Button>
          <Button variant="danger" loading={remove.isPending} onClick={() => remove.mutate()}>Stop syncing</Button>
        </>}>
        <p className="text-meta text-text-secondary">Its apps keep running with the settings they have now.</p>
      </Dialog>
    </div>
  )
}

const ACTION: Record<ConfigSourceApp['action'], string> = {
  '': 'matches git',
  create: 'will be created',
  update: 'will be changed',
  delete: 'was removed from git and will be deleted',
  release: 'was removed from git; it stays, and is no longer synced',
}

const show = (v: unknown) => v === null || v === undefined ? 'not set' : typeof v === 'string' ? v : JSON.stringify(v)

function AppDiff({ app }: { app: ConfigSourceApp }) {
  return (
    <div className="bg-surface-1 border border-border-subtle rounded p-3 text-xs">
      <p className="text-text-primary">
        <span className="font-mono">{app.name}</span>{' '}
        <span className={app.action === 'delete' ? 'text-status-failed' : 'text-text-tertiary'}>{ACTION[app.action]}</span>
      </p>
      {app.file && <p className="text-[11px] text-text-tertiary font-mono mt-0.5 break-all">{app.file}</p>}
      {app.action === 'update' && !app.pending && (
        <p className="text-text-secondary mt-1">Changed in Vesta since the last sync. Syncing puts it back to what git says.</p>
      )}
      {app.setsImageTag && (
        <p className="text-status-degraded mt-1">Git sets this app's image tag, so syncing replaces the tag of your last deploy.</p>
      )}
      {app.changes.length > 0 && (
        <ul className="mt-2 space-y-1 font-mono text-[11px]">
          {app.changes.map(c => (
            <li key={c.path} className="break-all">
              <span className="text-text-secondary">{c.path}:</span>{' '}
              <span className="text-text-tertiary line-through">{show(c.from)}</span>{' → '}
              <span className="text-text-primary">{show(c.to)}</span>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

/** Says on an app's page that some of its settings come from git. */
export function ConfigSourceNote({ projectId, appName }: { projectId: string; appName: string }) {
  const { data } = useSources(projectId)
  const source = data?.items.find(s => s.apps.some(a => a.name === appName && a.action !== 'release'))
  const app = source?.apps.find(a => a.name === appName)
  if (!source || !app) return null
  return (
    <p className="text-xs text-text-tertiary">
      Settings in <span className="font-mono text-text-secondary break-all">{source.repository}/{app.file}</span> come from git.
      Change them there, or the next sync of this app replaces your change.
    </p>
  )
}
