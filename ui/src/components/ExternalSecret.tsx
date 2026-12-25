import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, type ExternalSource, type SharedSecretSync } from '../lib/api'

/** Picks a secret store, a path in it, and optionally which values to take. */
export function ExternalSourceFields({ projectId, value, onChange }: {
  projectId: string; value: ExternalSource; onChange: (v: ExternalSource) => void
}) {
  const { data, isLoading, error } = useQuery({
    queryKey: ['projectSecretStores', projectId],
    queryFn: () => api.listProjectSecretStores(projectId),
    enabled: !!projectId,
  })
  const stores = data?.items ?? []
  const keys = value.keys ?? []
  const store = stores.find(s => s.name === value.store)

  if (error) return <p role="alert" className="text-xs text-status-failed">{(error as Error).message}</p>
  if (!isLoading && stores.length === 0) {
    return <p className="text-xs text-text-tertiary">No secret store is open to this project. An administrator adds one under Settings, Integrations.</p>
  }
  return (
    <div className="space-y-4">
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <div>
          <label className="label" htmlFor="external-store">Secret store</label>
          <select id="external-store" value={value.store} onChange={e => onChange({ ...value, store: e.target.value })} className="input-field" required>
            <option value="">Choose…</option>
            {stores.map(s => <option key={s.name} value={s.name}>{s.name}{s.ready ? '' : ' (not working)'}</option>)}
          </select>
        </div>
        <div>
          <label className="label" htmlFor="external-path">Path</label>
          <div className="flex items-center gap-1.5">
            {store?.pathPrefix && <span className="font-mono text-xs text-text-tertiary whitespace-nowrap">{store.pathPrefix}/</span>}
            <input id="external-path" value={value.path} onChange={e => onChange({ ...value, path: e.target.value })} placeholder="{environment}/database" className="input-field font-mono text-xs flex-1 min-w-0" required />
          </div>
          <p className="text-[11px] text-text-tertiary mt-1">Write <span className="font-mono">{'{environment}'}</span> to read a different path in each environment.</p>
        </div>
      </div>
      <div>
        <span className="label mb-2">Values to take</span>
        {keys.length === 0 && <p className="text-xs text-text-tertiary">Everything at this path, under the names used there.</p>}
        <div className="space-y-2">
          {keys.map((k, i) => {
            const set = (change: Partial<typeof k>) => onChange({ ...value, keys: keys.map((x, j) => j === i ? { ...x, ...change } : x) })
            return (
              <div key={i} className="flex gap-2 items-center">
                <input aria-label="Name in the store" value={k.remoteKey} onChange={e => set({ remoteKey: e.target.value })} placeholder="password" className="input-field flex-1 min-w-0 font-mono text-xs" required />
                <span className="text-xs text-text-tertiary">as</span>
                <input aria-label="Name for the app" value={k.localKey ?? ''} onChange={e => set({ localKey: e.target.value })} placeholder={k.remoteKey || 'DB_PASSWORD'} className="input-field flex-1 min-w-0 font-mono text-xs" />
                <button type="button" aria-label="Remove this value" onClick={() => onChange({ ...value, keys: keys.filter((_, j) => j !== i) })} className="px-2 text-text-tertiary hover:text-status-failed transition-colors">&times;</button>
              </div>
            )
          })}
        </div>
        <button type="button" onClick={() => onChange({ ...value, keys: [...keys, { remoteKey: '', localKey: '' }] })} className="text-xs text-text-primary hover:underline underline-offset-4 mt-2">
          {keys.length === 0 ? 'Pick or rename values' : '+ Add a value'}
        </button>
      </div>
    </div>
  )
}

/** Where an external secret is read from, and how that went in each environment. */
export function ExternalSecretStatus({ projectId, name, external, sync }: {
  projectId: string; name: string; external: ExternalSource; sync: SharedSecretSync[]
}) {
  const queryClient = useQueryClient()
  const syncNow = useMutation({
    mutationFn: () => api.syncSharedSecret(projectId, name),
    onSettled: () => queryClient.invalidateQueries({ queryKey: ['sharedSecrets'] }),
  })
  return (
    <div className="mt-3 border-t border-border-subtle pt-3 space-y-1.5">
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <p className="text-xs text-text-tertiary">
          Read from <span className="font-mono text-text-secondary">{external.store}</span> at <span className="font-mono text-text-secondary break-all">{external.path}</span>
        </p>
        <button onClick={() => syncNow.mutate()} disabled={syncNow.isPending || sync.some(s => s.pending)} className="text-xs text-text-primary hover:underline underline-offset-4 disabled:opacity-50">
          {sync.some(s => s.pending) ? 'Reading…' : 'Read again now'}
        </button>
      </div>
      {sync.map(s => (
        <div key={s.environment} className="text-xs">
          <span className="inline-flex items-center gap-1.5">
            <span className={`w-1.5 h-1.5 rounded-full ${s.pending ? 'bg-status-degraded' : s.synced ? 'bg-status-running' : 'bg-status-failed'}`} />
            <span className="font-mono text-text-secondary">{s.environment}</span>
            <span className="text-text-tertiary">
              {s.pending ? 'Reading…' : s.synced ? `Read ${new Date(s.lastSyncedAt!).toLocaleString()}` : s.lastSyncedAt ? `Failed. Still using the values from ${new Date(s.lastSyncedAt).toLocaleString()}` : 'Failed. There are no values yet'}
            </span>
          </span>
          {!s.pending && s.message && <p role="alert" className="text-status-failed break-words ml-3 mt-0.5">{s.message}</p>}
        </div>
      ))}
      {syncNow.isError && <p role="alert" className="text-xs text-status-failed">{(syncNow.error as Error).message}</p>}
    </div>
  )
}
