import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, type SecretStore, type SecretStoreInput } from '../lib/api'
import RevealableInput from './RevealableInput'
import { Button, Dialog } from './ui'

const METHODS = [
  { key: 'kubernetes', label: 'Kubernetes', hint: 'Nothing to store: Vesta proves who it is with its own service account.' },
  { key: 'approle', label: 'AppRole', hint: 'A role ID and a secret ID.' },
  { key: 'token', label: 'Token', hint: 'A token, which Vesta renews when the store allows it.' },
] as const

const when = (iso?: string) => iso ? new Date(iso).toLocaleString() : 'never'

/** Vault and OpenBao servers that shared secrets can take their values from. */
export default function SecretStoresSection() {
  const [editing, setEditing] = useState<SecretStore | 'new' | null>(null)
  const { data, isLoading, error } = useQuery({
    queryKey: ['secretStores'],
    queryFn: () => api.listSecretStores(),
    // Whether a store works is found out a moment after it is saved.
    refetchInterval: q => q.state.data?.items.some(s => s.checking) ? 1500 : 30_000,
  })
  const stores = data?.items ?? []

  return (
    <section className="card p-6">
      <div className="flex items-baseline justify-between gap-4 mb-1">
        <h3 className="section-title">Secret stores</h3>
        <button onClick={() => setEditing(editing === 'new' ? null : 'new')} className="text-xs text-text-primary hover:underline underline-offset-4">
          {editing === 'new' ? 'Cancel' : '+ Add a store'}
        </button>
      </div>
      <p className="text-xs text-text-tertiary mb-5">
        HashiCorp Vault or OpenBao servers. Shared secrets can read their values from here instead of keeping them in Vesta.
      </p>

      {editing === 'new' && <StoreForm onDone={() => setEditing(null)} />}
      {isLoading && <p className="text-xs text-text-tertiary">Loading…</p>}
      {error && <p role="alert" className="text-xs text-status-failed">Could not load secret stores: {(error as Error).message}</p>}
      {!isLoading && !error && stores.length === 0 && editing !== 'new' && (
        <p className="text-xs text-text-tertiary">No stores yet. Shared secrets are kept in Vesta.</p>
      )}
      <div className="space-y-3">
        {stores.map(s => editing !== 'new' && editing?.name === s.name
          ? <StoreForm key={s.name} store={s} onDone={() => setEditing(null)} />
          : <StoreRow key={s.name} store={s} onEdit={() => setEditing(s)} />)}
      </div>
    </section>
  )
}

function StoreRow({ store: s, onEdit }: { store: SecretStore; onEdit: () => void }) {
  const queryClient = useQueryClient()
  const [removing, setRemoving] = useState(false)
  const refresh = () => queryClient.invalidateQueries({ queryKey: ['secretStores'] })
  const check = useMutation({ mutationFn: () => api.checkSecretStore(s.name), onSettled: refresh })
  const remove = useMutation({ mutationFn: () => api.deleteSecretStore(s.name), onSuccess: () => { setRemoving(false); refresh() } })
  const state = s.checking ? { label: 'Checking…', dot: 'bg-status-degraded' }
    : s.ready ? { label: 'Connected', dot: 'bg-status-running' }
    : { label: 'Not working', dot: 'bg-status-failed' }

  return (
    <div className="rounded-lg border border-border bg-surface-1 p-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <p className="text-sm text-text-primary font-mono">{s.name}</p>
          <p className="text-[11px] text-text-tertiary mt-1 flex flex-wrap items-center gap-x-3 gap-y-1">
            <span className="inline-flex items-center gap-1.5 text-text-secondary">
              <span className={`w-1.5 h-1.5 rounded-full ${state.dot}`} />{state.label}
            </span>
            <span className="font-mono break-all">{s.address}</span>
            <span>Checked {when(s.checkedAt)}</span>
          </p>
        </div>
        <div className="flex gap-2">
          <button onClick={() => check.mutate()} disabled={check.isPending || s.checking} className="btn-ghost text-xs">Check now</button>
          <button onClick={onEdit} className="btn-ghost text-xs">Edit</button>
          <button onClick={() => setRemoving(true)} className="btn-ghost text-xs">Remove</button>
        </div>
      </div>
      {!s.checking && s.message && <p role="alert" className="text-xs text-status-failed mt-3 break-words">{s.message}</p>}
      {check.isError && <p role="alert" className="text-xs text-status-failed mt-3">{(check.error as Error).message}</p>}
      <p className="text-xs text-text-tertiary mt-3">
        {s.allProjects ? 'Every project may use it' : s.projects.length ? `For ${s.projects.join(', ')}` : 'No project may use it yet'}
        {s.pathPrefix && <>, under <span className="font-mono">{s.pathPrefix}/</span></>}.
        {' '}{s.usedBy.length === 0 ? 'Not in use.' : `Read by ${s.usedBy.join(', ')}.`}
      </p>
      {s.tokenExpiresAt && <p className="text-xs text-text-tertiary mt-1">The token expires {when(s.tokenExpiresAt)} unless the store lets Vesta renew it.</p>}

      <Dialog open={removing} onClose={() => setRemoving(false)} title={`Remove ${s.name}?`} size="sm"
        footer={<>
          <Button variant="ghost" onClick={() => setRemoving(false)}>Cancel</Button>
          <Button variant="danger" onClick={() => remove.mutate()} disabled={remove.isPending}>Remove</Button>
        </>}>
        <p className="text-sm text-text-secondary">Vesta forgets the address and the credential. Nothing changes in the store itself.</p>
        {remove.isError && <p role="alert" className="text-xs text-status-failed mt-3">{(remove.error as Error).message}</p>}
      </Dialog>
    </div>
  )
}

function StoreForm({ store, onDone }: { store?: SecretStore; onDone: () => void }) {
  const queryClient = useQueryClient()
  const { data: projects } = useQuery({ queryKey: ['projects'], queryFn: () => api.listProjects() })
  const [f, setF] = useState<SecretStoreInput>({
    name: store?.name ?? '', address: store?.address ?? '', namespace: store?.namespace ?? '',
    mount: store?.mount ?? '', kvVersion: store?.kvVersion || 2, caBundle: store?.caBundle ?? '',
    authMethod: store?.authMethod ?? 'kubernetes', authMount: store?.authMount ?? '', role: store?.role ?? '', credential: '',
    allProjects: store?.allProjects ?? false, projects: store?.projects ?? [],
    pathPrefix: store?.pathPrefix ?? '', refreshSeconds: store?.refreshSeconds ?? 0,
  })
  const [advanced, setAdvanced] = useState(!!(store?.namespace || store?.caBundle || store?.authMount))
  const set = (change: Partial<SecretStoreInput>) => setF(v => ({ ...v, ...change }))
  const save = useMutation({
    mutationFn: () => store ? api.updateSecretStore(store.name, f) : api.createSecretStore(f),
    onSuccess: () => { queryClient.invalidateQueries({ queryKey: ['secretStores'] }); onDone() },
  })
  const names = [...new Set([...(projects?.items ?? []).map((p: any) => p.name as string), ...f.projects])]
  const method = METHODS.find(m => m.key === f.authMethod)!
  const keepsCredential = !!store?.hasCredential && store.authMethod === f.authMethod && store.address === f.address.replace(/\/+$/, '')

  return (
    <form onSubmit={e => { e.preventDefault(); save.mutate() }} className="bg-surface-1 border border-border rounded-lg p-4 mb-3 space-y-4">
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label className="label" htmlFor="store-name">Name</label>
          <input id="store-name" value={f.name} disabled={!!store} onChange={e => set({ name: e.target.value })} placeholder="company-vault" className="input-field font-mono text-xs w-full" required />
        </div>
        <div>
          <label className="label" htmlFor="store-address">Address</label>
          <input id="store-address" value={f.address} onChange={e => set({ address: e.target.value })} placeholder="https://vault.example.com" className="input-field font-mono text-xs w-full" required />
          {f.address.startsWith('http://') && <p className="text-[11px] text-status-degraded mt-1">Not encrypted: anyone on the way can read the secrets.</p>}
        </div>
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label className="label" htmlFor="store-method">Sign in with</label>
          <select id="store-method" value={f.authMethod} onChange={e => set({ authMethod: e.target.value as SecretStoreInput['authMethod'], role: '', credential: '' })} className="input-field text-xs w-full">
            {METHODS.map(m => <option key={m.key} value={m.key}>{m.label}</option>)}
          </select>
          <p className="text-[11px] text-text-tertiary mt-1">{method.hint}</p>
        </div>
        {f.authMethod !== 'token' && (
          <div>
            <label className="label" htmlFor="store-role">{f.authMethod === 'approle' ? 'Role ID' : 'Role'}</label>
            <input id="store-role" value={f.role} onChange={e => set({ role: e.target.value })} className="input-field font-mono text-xs w-full" required />
            {f.authMethod === 'kubernetes' && <p className="text-[11px] text-text-tertiary mt-1">Its audience must be <span className="font-mono">vault</span>.</p>}
          </div>
        )}
        {f.authMethod !== 'kubernetes' && (
          <div>
            <label className="label" htmlFor="store-credential">{f.authMethod === 'approle' ? 'Secret ID' : 'Token'}</label>
            <RevealableInput id="store-credential" type="password" value={f.credential} onChange={e => set({ credential: e.target.value })}
              placeholder={keepsCredential ? 'Leave empty to keep the current one' : ''} required={!keepsCredential} className="input-field font-mono text-xs w-full" />
          </div>
        )}
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
        <div>
          <label className="label" htmlFor="store-mount">Secrets engine</label>
          <input id="store-mount" value={f.mount} onChange={e => set({ mount: e.target.value })} placeholder="secret" className="input-field font-mono text-xs w-full" />
          <p className="text-[11px] text-text-tertiary mt-1">Where the key/value engine is mounted.</p>
        </div>
        <div>
          <label className="label" htmlFor="store-kv">Engine version</label>
          <select id="store-kv" value={f.kvVersion} onChange={e => set({ kvVersion: Number(e.target.value) })} className="input-field text-xs w-full">
            <option value={2}>2</option>
            <option value={1}>1</option>
          </select>
        </div>
        <div>
          <label className="label" htmlFor="store-refresh">Read again every</label>
          <select id="store-refresh" value={f.refreshSeconds || 300} onChange={e => set({ refreshSeconds: Number(e.target.value) })} className="input-field text-xs w-full">
            {[...new Set([60, 300, 900, 3600, 86400, f.refreshSeconds || 300])].sort((a, b) => a - b).map(n => (
              <option key={n} value={n}>{n % 3600 === 0 ? `${n / 3600} h` : n % 60 === 0 ? `${n / 60} min` : `${n} s`}</option>
            ))}
          </select>
        </div>
      </div>

      <fieldset>
        <legend className="label">Projects that may use it</legend>
        <div className="flex flex-wrap gap-x-5 gap-y-1.5 text-xs text-text-secondary">
          <label className="flex items-center gap-2">
            <input type="checkbox" checked={f.allProjects} onChange={e => set({ allProjects: e.target.checked })} />Every project
          </label>
          {!f.allProjects && names.map(p => (
            <label key={p} className="flex items-center gap-2 font-mono">
              <input type="checkbox" checked={f.projects.includes(p)} onChange={e => set({ projects: e.target.checked ? [...f.projects, p] : f.projects.filter(x => x !== p) })} />{p}
            </label>
          ))}
        </div>
      </fieldset>

      <div>
        <label className="label" htmlFor="store-prefix">Only allow paths under</label>
        <input id="store-prefix" value={f.pathPrefix} onChange={e => set({ pathPrefix: e.target.value })} placeholder="apps/{project}" className="input-field font-mono text-xs w-full" />
        <p className="text-[11px] text-text-tertiary mt-1">
          <span className="font-mono">{'{project}'}</span> and <span className="font-mono">{'{environment}'}</span> are filled in, so each project sees only its own part.
          {!f.pathPrefix && ' Empty lets each of these projects read anything this sign-in can.'}
        </p>
      </div>

      <button type="button" aria-expanded={advanced} onClick={() => setAdvanced(v => !v)} className="text-xs text-text-primary hover:underline underline-offset-4">
        {advanced ? 'Fewer options' : 'More options'}
      </button>
      {advanced && (
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div>
            <label className="label" htmlFor="store-namespace">Vault namespace</label>
            <input id="store-namespace" value={f.namespace} onChange={e => set({ namespace: e.target.value })} placeholder="admin" className="input-field font-mono text-xs w-full" />
          </div>
          <div>
            <label className="label" htmlFor="store-auth-mount">Sign-in method mounted at</label>
            <input id="store-auth-mount" value={f.authMount} onChange={e => set({ authMount: e.target.value })} placeholder={f.authMethod} className="input-field font-mono text-xs w-full" />
          </div>
          <div className="sm:col-span-2">
            <label className="label" htmlFor="store-ca">CA certificate</label>
            <textarea id="store-ca" value={f.caBundle} onChange={e => set({ caBundle: e.target.value })} rows={4} placeholder="-----BEGIN CERTIFICATE-----" className="input-field font-mono text-xs w-full" />
            <p className="text-[11px] text-text-tertiary mt-1">Needed only when the server's certificate is not publicly trusted.</p>
          </div>
        </div>
      )}

      {save.isError && <p role="alert" className="text-xs text-status-failed">{(save.error as Error).message}</p>}
      <div className="flex gap-3">
        <button type="submit" disabled={save.isPending} className="btn-primary text-xs">{save.isPending ? 'Saving…' : store ? 'Save' : 'Add store'}</button>
        <button type="button" onClick={onDone} className="btn-ghost text-xs">Cancel</button>
      </div>
    </form>
  )
}
