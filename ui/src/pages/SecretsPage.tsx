import { useState, useRef, useEffect } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { api, type RegistryTestResult } from '../lib/api'
import { useUserRole, useIsProjectOwner } from '../lib/useRole'
import { parseEnvContent, secretKeyError, truncateSecretKey } from '../lib/secretKeys'
import CopyEnvButton from '../components/CopyEnvButton'
import RevealableInput from '../components/RevealableInput'
import { PageHeader, Spinner, TabBar } from '../components/ui'

export default function SecretsPage() {
  const queryClient = useQueryClient()
  const role = useUserRole()
  const isAdmin = role === 'admin'
  const { data, isLoading } = useQuery({ queryKey: ['secrets'], queryFn: () => api.listSecrets() })
  const { data: apps } = useQuery({ queryKey: ['apps'], queryFn: () => api.listApps() })
  const [showCreate, setShowCreate] = useState(false)
  const [activeTab, setActiveTab] = useState<'app' | 'registry' | 'shared'>('registry')

  const deleteMutation = useMutation({
    mutationFn: (id: string) => api.deleteSecret(id),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['secrets'] }),
  })

  const grouped = groupSecrets(data?.items || [])

  return (
    <div className="space-y-6">
      <PageHeader title="Secrets" meta="Registry credentials, project-wide shared secrets and per-app secrets." />
      <TabBar
        label="Secret types"
        tabs={[{ key: 'registry', label: 'Registry credentials' }, { key: 'shared', label: 'Shared secrets' }, { key: 'app', label: 'App secrets' }]}
        active={activeTab}
        onChange={(k) => setActiveTab(k as typeof activeTab)}
      />

      {activeTab === 'registry' && <RegistrySecretsSection />}

      {activeTab === 'shared' && <SharedSecretsSection />}

      {activeTab === 'app' && (
        <>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <p className="text-sm text-text-secondary">
            {data?.total ?? 0} secret{(data?.total ?? 0) !== 1 ? 's' : ''}
          </p>
          <p className="text-xs text-text-tertiary mt-0.5">
            {isAdmin ? 'Admins can reveal values. All access is audit-logged.' : 'Values are write-only and cannot be read back after creation.'}
          </p>
        </div>
        <button onClick={() => setShowCreate(!showCreate)} className="btn-primary">
          <span className="flex items-center gap-2">
            <svg className="w-4 h-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
              <path strokeLinecap="round" strokeLinejoin="round" d="M12 4v16m8-8H4" />
            </svg>
            New Secret
          </span>
        </button>
      </div>

      {showCreate && (
        <CreateSecretForm
          apps={apps?.items || []}
          onClose={() => setShowCreate(false)}
        />
      )}

      {isLoading && <Spinner />}

      {!isLoading && data?.items?.length === 0 && (
        <div className="card px-6 py-12 text-center">
          <div className="w-10 h-10 rounded-xl bg-surface-3 flex items-center justify-center mx-auto mb-3">
            <svg className="w-5 h-5 text-text-tertiary" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={1.5}>
              <path strokeLinecap="round" strokeLinejoin="round" d="M12 15v2m-6 4h12a2 2 0 002-2v-6a2 2 0 00-2-2H6a2 2 0 00-2 2v6a2 2 0 002 2zm10-10V7a4 4 0 00-8 0v4h8z" />
            </svg>
          </div>
          <p className="text-sm text-text-secondary">No secrets yet</p>
        </div>
      )}

      {Object.entries(grouped).map(([groupKey, secrets]) => (
        <section key={groupKey}>
          <h3 className="section-title mb-3">{groupKey}</h3>
          <div className="space-y-2">
            {secrets.map((s: any) => (
              <SecretItem key={s.id} secret={s} isAdmin={isAdmin} onDelete={(id) => deleteMutation.mutate(id)} />
            ))}
          </div>
        </section>
      ))}

      {!isLoading && (data?.items?.length ?? 0) > 0 && Object.keys(grouped).length === 0 && (
        <div className="space-y-2">
          {data?.items?.map((s: any) => (
            <SecretItem key={s.id} secret={s} isAdmin={isAdmin} onDelete={(id) => deleteMutation.mutate(id)} />
          ))}
        </div>
      )}
        </>
      )}
    </div>
  )
}

function SecretItem({ secret: s, isAdmin, onDelete }: { secret: any; isAdmin: boolean; onDelete: (id: string) => void }) {
  const [revealed, setRevealed] = useState<Record<string, string> | null>(null)
  const [loading, setLoading] = useState(false)
  const [confirmOpen, setConfirmOpen] = useState(false)
  const isProjectOwner = useIsProjectOwner(s.project)
  const canReveal = isAdmin || isProjectOwner

  useEffect(() => {
    if (!revealed) return
    const timer = setTimeout(() => setRevealed(null), 30000)
    return () => clearTimeout(timer)
  }, [revealed])

  const handleReveal = async () => {
    setConfirmOpen(false)
    setLoading(true)
    try {
      const res = await api.revealSecretValues(s.id)
      setRevealed(res.values)
    } catch {
      setRevealed(null)
    } finally {
      setLoading(false)
    }
  }

  return (
    <div className="card-hover px-5 py-4 group">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-4">
          <div className="w-9 h-9 rounded-lg bg-surface-3 flex items-center justify-center">
            <svg className="w-4 h-4 text-text-tertiary" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={1.8}>
              <path strokeLinecap="round" strokeLinejoin="round" d="M12 15v2m-6 4h12a2 2 0 002-2v-6a2 2 0 00-2-2H6a2 2 0 00-2 2v6a2 2 0 002 2zm10-10V7a4 4 0 00-8 0v4h8z" />
            </svg>
          </div>
          <div>
            <p className="text-sm font-medium text-text-primary">{s.name}</p>
            <div className="flex items-center gap-2 mt-0.5">
              <span className="text-xs text-text-tertiary font-mono">{s.type || 'Opaque'}</span>
              {s.environment && (
                <span className="text-[11px] font-mono bg-surface-3 text-text-tertiary px-2 py-0.5 rounded">
                  {s.environment}
                </span>
              )}
            </div>
            {!revealed && s.keys?.length > 0 && (
              <div className="flex flex-wrap gap-1.5 mt-2">
                {s.keys.map((k: string) => (
                  <span key={k} className="text-[11px] font-mono bg-surface-3 text-text-tertiary px-2 py-0.5 rounded">
                    {k}
                  </span>
                ))}
              </div>
            )}
          </div>
        </div>
        <div className="flex items-center gap-2">
          {canReveal && s.keys?.length > 0 && !revealed && (
            <button
              onClick={() => setConfirmOpen(true)}
              disabled={loading}
              className="text-xs text-text-tertiary hover:text-text-primary transition-colors opacity-0 group-hover:opacity-100"
            >
              {loading ? 'Loading...' : 'Reveal'}
            </button>
          )}
          {revealed && (
            <button
              onClick={() => setRevealed(null)}
              className="text-xs text-text-tertiary hover:text-text-primary transition-colors"
            >
              Hide
            </button>
          )}
          <button
            onClick={() => onDelete(s.id)}
            className="text-xs text-text-tertiary hover:text-status-failed transition-colors opacity-0 group-hover:opacity-100"
          >
            Delete
          </button>
        </div>
      </div>

      {revealed && (
        <div className="mt-3 ml-13 border-t border-border pt-3">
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

      {confirmOpen && (
        <div className="fixed inset-0 bg-black/50 flex items-center justify-center p-4 z-50" onClick={() => setConfirmOpen(false)}>
          <div className="card p-6 w-full max-w-sm" onClick={(e) => e.stopPropagation()}>
            <div className="flex items-center gap-3 mb-4">
              <div className="w-10 h-10 rounded-xl bg-yellow-500/10 flex items-center justify-center">
                <svg className="w-5 h-5 text-yellow-500" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={1.5}>
                  <path strokeLinecap="round" strokeLinejoin="round" d="M12 9v3.75m-9.303 3.376c-.866 1.5.217 3.374 1.948 3.374h14.71c1.73 0 2.813-1.874 1.948-3.374L13.949 3.378c-.866-1.5-3.032-1.5-3.898 0L2.697 16.126zM12 15.75h.007v.008H12v-.008z" />
                </svg>
              </div>
              <div>
                <h3 className="text-sm font-semibold text-text-primary">Reveal secret values</h3>
                <p className="text-xs text-text-tertiary">This action is audit-logged</p>
              </div>
            </div>
            <p className="text-xs text-text-secondary mb-4">
              You are about to reveal the values of <span className="font-mono text-text-primary">{s.name}</span>.
              This will be recorded in the audit log with your user ID and IP address.
            </p>
            <div className="flex gap-3">
              <button onClick={handleReveal} className="btn-primary text-xs">
                Reveal Values
              </button>
              <button onClick={() => setConfirmOpen(false)} className="btn-ghost text-xs">
                Cancel
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}

function SharedSecretsSection() {
  const queryClient = useQueryClient()
  const role = useUserRole()
  const isAdmin = role === 'admin'
  const { data: projects } = useQuery({ queryKey: ['projects'], queryFn: () => api.listProjects() })
  const [selectedProject, setSelectedProject] = useState('__all__')
  const [showCreate, setShowCreate] = useState(false)
  const [name, setName] = useState('')
  const [keys, setKeys] = useState([{ key: '', value: '' }])
  const [createProject, setCreateProject] = useState('')

  const projectList: string[] = (projects?.items || []).map((p: any) => p.name)
  const isAllMode = selectedProject === '__all__'
  const projectId = isAllMode ? '' : (selectedProject || projectList[0] || '')

  // For "All" mode: fetch shared secrets from every project
  const allProjectQueries = useQuery({
    queryKey: ['sharedSecrets', '__all__', projectList.join(',')],
    queryFn: async () => {
      const results = await Promise.all(
        projectList.map(async (pName: string) => {
          try {
            const res = await api.listSharedSecrets(pName)
            return (res?.items || []).map((s: any) => ({ ...s, _project: pName }))
          } catch { return [] }
        })
      )
      return { items: results.flat() }
    },
    enabled: isAllMode && projectList.length > 0,
  })

  const singleProjectQuery = useQuery({
    queryKey: ['sharedSecrets', projectId],
    queryFn: () => api.listSharedSecrets(projectId),
    enabled: !isAllMode && !!projectId,
  })

  const data = isAllMode ? allProjectQueries.data : singleProjectQuery.data
  const isLoading = isAllMode ? allProjectQueries.isLoading : singleProjectQuery.isLoading

  // For create form, use a separate project selector
  const effectiveCreateProject = createProject || projectList[0] || ''

  const createMutation = useMutation({
    mutationFn: () => {
      const secretData: Record<string, string> = {}
      keys.forEach(kv => { if (kv.key) secretData[kv.key] = kv.value })
      return api.createSharedSecret(effectiveCreateProject, { name, data: secretData })
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['sharedSecrets'] })
      setShowCreate(false)
      setName('')
      setKeys([{ key: '', value: '' }])
    },
  })

  const deleteMutation = useMutation({
    mutationFn: ({ project, name }: { project: string; name: string }) => api.deleteSharedSecret(project, name),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['sharedSecrets'] }),
  })

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <p className="text-sm text-text-secondary">
            Project-scoped secrets shared across multiple apps.
          </p>
          <p className="text-xs text-text-tertiary mt-0.5">
            Bind shared secrets to any app in the same project — all keys injected as env vars.
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2 sm:gap-3">
          {(projects?.items?.length ?? 0) > 0 && (
            <select
              value={selectedProject}
              onChange={(e) => setSelectedProject(e.target.value)}
              className="input-field text-xs"
            >
              <option value="__all__">All Projects</option>
              {projects?.items?.map((p: any) => (
                <option key={p.name} value={p.name}>{p.name}</option>
              ))}
            </select>
          )}
          <button onClick={() => setShowCreate(!showCreate)} className="btn-primary whitespace-nowrap" disabled={projectList.length === 0}>
            <span className="flex items-center gap-2">
              <svg className="w-4 h-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
                <path strokeLinecap="round" strokeLinejoin="round" d="M12 4v16m8-8H4" />
              </svg>
              New Shared Secret
            </span>
          </button>
        </div>
      </div>

      {showCreate && (
        <form onSubmit={(e) => { e.preventDefault(); createMutation.mutate() }} className="card p-5 space-y-4">
          <h3 className="section-title">Create Shared Secret</h3>
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
            <div>
              <label className="label">Project</label>
              <select value={effectiveCreateProject} onChange={(e) => setCreateProject(e.target.value)} className="input-field" required>
                {projectList.map((p: string) => (
                  <option key={p} value={p}>{p}</option>
                ))}
              </select>
            </div>
            <div>
              <label className="label">Secret Name</label>
              <input value={name} onChange={(e) => setName(e.target.value)} className="input-field" placeholder="redis-config" required />
              <p className="text-[11px] text-text-tertiary mt-1">Apps will reference this name when binding</p>
            </div>
          </div>
          <div>
            <label className="label mb-2">Key-Value Pairs</label>
            <div className="space-y-2">
              {keys.map((kv, i) => (
                <div key={i} className="flex gap-2">
                  <input
                    value={kv.key}
                    onChange={(e) => { const u = [...keys]; u[i].key = e.target.value; setKeys(u) }}
                    placeholder="REDIS_URL"
                    className="input-field flex-1 font-mono text-xs"
                  />
                  <RevealableInput
                    value={kv.value}
                    onChange={(e) => { const u = [...keys]; u[i].value = e.target.value; setKeys(u) }}
                    placeholder="redis://redis:6379"
                    type="password"
                    className="input-field flex-1"
                  />
                  {keys.length > 1 && (
                    <button type="button" onClick={() => setKeys(keys.filter((_, idx) => idx !== i))} className="px-2 text-text-tertiary hover:text-status-failed transition-colors">
                      &times;
                    </button>
                  )}
                </div>
              ))}
            </div>
            <button type="button" onClick={() => setKeys([...keys, { key: '', value: '' }])} className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors mt-2 font-mono">
              + Add key
            </button>
          </div>
          <div className="flex gap-3 pt-1">
            <button type="submit" disabled={!name || !keys.some(k => k.key) || createMutation.isPending} className="btn-primary">
              {createMutation.isPending ? 'Creating...' : 'Create'}
            </button>
            <button type="button" onClick={() => setShowCreate(false)} className="btn-ghost">Cancel</button>
          </div>
          {createMutation.isError && (
            <p className="text-status-failed text-xs">{(createMutation.error as Error).message}</p>
          )}
        </form>
      )}

      {isLoading && <Spinner />}

      {!isLoading && (!data?.items || data.items.length === 0) && (projectId || isAllMode) && (
        <div className="card px-6 py-12 text-center">
          <div className="w-10 h-10 rounded-xl bg-surface-3 flex items-center justify-center mx-auto mb-3">
            <svg className="w-5 h-5 text-text-tertiary" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={1.5}>
              <path strokeLinecap="round" strokeLinejoin="round" d="M13.828 10.172a4 4 0 00-5.656 0l-4 4a4 4 0 105.656 5.656l1.102-1.101m-.758-4.899a4 4 0 005.656 0l4-4a4 4 0 00-5.656-5.656l-1.1 1.1" />
            </svg>
          </div>
          <p className="text-sm text-text-secondary">No shared secrets{!isAllMode ? ` in ${projectId}` : ''}</p>
          <p className="text-xs text-text-tertiary mt-1">Create a shared secret and bind it to apps that need it</p>
        </div>
      )}

      {data?.items?.map((s: any) => (
        <SharedSecretItem
          key={`${s._project || projectId}-${s.name}`}
          secret={s}
          projectId={s._project || projectId}
          isAdmin={isAdmin}
          onDelete={(n) => deleteMutation.mutate({ project: s._project || projectId, name: n })}
          showProject={isAllMode}
        />
      ))}
    </div>
  )
}

function SharedSecretItem({ secret: s, projectId, isAdmin, onDelete, showProject }: { secret: any; projectId: string; isAdmin: boolean; onDelete: (name: string) => void; showProject?: boolean }) {
  const queryClient = useQueryClient()
  const [revealed, setRevealed] = useState<Record<string, string> | null>(null)
  const [revealLoading, setRevealLoading] = useState(false)
  const [editMode, setEditMode] = useState(false)
  const [editKeys, setEditKeys] = useState<{ key: string; value: string; isNew?: boolean }[]>([])
  const [deletedKeys, setDeletedKeys] = useState<string[]>([])
  const isProjectOwner = useIsProjectOwner(projectId)
  const canReveal = isAdmin || isProjectOwner

  useEffect(() => {
    if (!revealed) return
    const timer = setTimeout(() => setRevealed(null), 30000)
    return () => clearTimeout(timer)
  }, [revealed])

  const handleReveal = async () => {
    setRevealLoading(true)
    try {
      const res = await api.revealSharedSecret(projectId, s.name)
      setRevealed(res.values)
    } catch {
      setRevealed(null)
    } finally {
      setRevealLoading(false)
    }
  }

  const updateMutation = useMutation({
    mutationFn: async (payload: { data?: Record<string, string>; deleteKeys?: string[] }) => {
      const result = await api.updateSharedSecret(projectId, s.name, payload)
      await queryClient.invalidateQueries({ queryKey: ['sharedSecrets'] })
      return result
    },
    onSuccess: () => {
      setEditMode(false)
      setEditKeys([])
      setDeletedKeys([])
      setRevealed(null)
    },
  })

  const handleEditSubmit = () => {
    const data: Record<string, string> = {}
    editKeys.forEach(kv => { if (kv.key && kv.value) data[kv.key] = kv.value })
    const payload: { data?: Record<string, string>; deleteKeys?: string[] } = {}
    if (Object.keys(data).length > 0) payload.data = data
    if (deletedKeys.length > 0) payload.deleteKeys = deletedKeys
    if (!payload.data && !payload.deleteKeys) return
    updateMutation.mutate(payload)
  }

  return (
    <div className="card-hover px-5 py-4 group">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-4">
          <div className="w-9 h-9 rounded-lg bg-surface-4 flex items-center justify-center">
            <svg className="w-4 h-4 text-text-primary" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={1.8}>
              <path strokeLinecap="round" strokeLinejoin="round" d="M13.828 10.172a4 4 0 00-5.656 0l-4 4a4 4 0 105.656 5.656l1.102-1.101m-.758-4.899a4 4 0 005.656 0l4-4a4 4 0 00-5.656-5.656l-1.1 1.1" />
            </svg>
          </div>
          <div>
            <p className="text-sm font-medium text-text-primary font-mono">{s.name}</p>
            {showProject && (
              <span className="text-[11px] text-text-primary font-mono">{projectId}</span>
            )}
            {!revealed && (
              <div className="flex items-center gap-3 mt-1 flex-wrap">
                {s.keys?.map((k: string) => (
                  <span key={k} className="px-2 py-0.5 bg-surface-3 rounded text-[11px] font-mono text-text-secondary">{k}</span>
                ))}
              </div>
            )}
            {s.environments?.length > 0 && (
              <div className="flex items-center gap-2 mt-1">
                <span className="text-[11px] text-text-tertiary">Environments:</span>
                {s.environments.map((env: string) => (
                  <span key={env} className="text-[11px] font-mono text-text-secondary">{env}</span>
                ))}
              </div>
            )}
          </div>
        </div>
        <div className="flex items-center gap-2">
          {canReveal && s.keys?.length > 0 && !revealed && !editMode && (
            <button
              onClick={handleReveal}
              disabled={revealLoading}
              className="text-xs text-text-tertiary hover:text-text-primary transition-colors opacity-0 group-hover:opacity-100"
            >
              {revealLoading ? 'Loading...' : 'Reveal'}
            </button>
          )}
          {revealed && (
            <button
              onClick={() => setRevealed(null)}
              className="text-xs text-text-tertiary hover:text-text-primary transition-colors"
            >
              Hide
            </button>
          )}
          {s.keys?.length > 0 && !editMode && (
            <button
              onClick={() => {
                setEditMode(true)
                setEditKeys((s.keys || []).map((k: string) => ({ key: k, value: '' })))
                setDeletedKeys([])
                setRevealed(null)
              }}
              className="text-xs text-text-tertiary hover:text-text-primary transition-colors opacity-0 group-hover:opacity-100"
            >
              Edit
            </button>
          )}
          {editMode && (
            <button onClick={() => setEditMode(false)} className="text-xs text-text-tertiary hover:text-text-primary transition-colors">
              Cancel
            </button>
          )}
          <button
            onClick={() => { if (confirm(`Delete shared secret "${s.name}" from all environments?`)) onDelete(s.name) }}
            className="text-xs text-text-tertiary hover:text-status-failed transition-colors opacity-0 group-hover:opacity-100"
          >
            Delete
          </button>
        </div>
      </div>

      {revealed && (
        <div className="mt-3 ml-13 border-t border-border pt-3">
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

      {editMode && (
        <div className="mt-3 border-t border-border pt-3 space-y-3">
          <div>
            <label className="label">Update Values</label>
            <p className="text-[11px] text-text-tertiary mb-2">Update values, add new keys, or remove existing ones.</p>
            <div className="space-y-2">
              {editKeys.map((kv, i) => (
                <div key={i} className="flex gap-2 items-center">
                  {kv.isNew ? (
                    <input
                      value={kv.key}
                      onChange={(e) => { const u = [...editKeys]; u[i].key = e.target.value; setEditKeys(u) }}
                      placeholder="KEY_NAME"
                      className="input-field font-mono text-xs w-40 flex-shrink-0"
                    />
                  ) : (
                    <span className="font-mono text-xs text-text-secondary w-40 truncate flex-shrink-0">{kv.key}</span>
                  )}
                  <RevealableInput
                    value={kv.value}
                    onChange={(e) => { const u = [...editKeys]; u[i].value = e.target.value; setEditKeys(u) }}
                    placeholder="new value"
                    type="password"
                    className="input-field flex-1"
                  />
                  <button
                    type="button"
                    onClick={() => {
                      if (!kv.isNew && kv.key) setDeletedKeys(prev => [...prev, kv.key])
                      setEditKeys(editKeys.filter((_, idx) => idx !== i))
                    }}
                    className="px-2 text-text-tertiary hover:text-status-failed transition-colors flex-shrink-0"
                    title={`Remove ${kv.key || 'key'}`}
                  >
                    &times;
                  </button>
                </div>
              ))}
            </div>
            <button
              type="button"
              onClick={() => setEditKeys([...editKeys, { key: '', value: '', isNew: true }])}
              className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors mt-2 font-mono"
            >
              + Add key
            </button>
          </div>
          <div className="flex gap-3">
            <button
              type="button"
              onClick={handleEditSubmit}
              disabled={updateMutation.isPending || (!editKeys.some(kv => kv.value) && deletedKeys.length === 0)}
              className="btn-primary text-xs"
            >
              {updateMutation.isPending ? 'Saving...' : 'Update'}
            </button>
            <button type="button" onClick={() => { setEditMode(false); setDeletedKeys([]) }} className="btn-ghost text-xs">Cancel</button>
          </div>
          {updateMutation.isError && (
            <p className="text-status-failed text-xs">{(updateMutation.error as Error).message}</p>
          )}
        </div>
      )}
    </div>
  )
}

// A private Amazon ECR registry host: <account>.dkr.ecr[-fips].<region>.amazonaws.com[.cn].
// Mirrors registry.ECRRegion in the API.
const ECR_HOST = /^\d{12}\.dkr\.ecr(-fips)?\.[a-z0-9-]+\.amazonaws\.com(\.cn)?$/i

function isECRHost(registry: string): boolean {
  const host = registry.trim().replace(/^https?:\/\//i, '').split('/')[0].replace(/:443$/, '')
  return ECR_HOST.test(host)
}

function RegistrySecretsSection() {
  const queryClient = useQueryClient()
  const { data, isLoading } = useQuery({ queryKey: ['registrySecrets'], queryFn: () => api.listRegistrySecrets() })
  // Only needed to populate the project picker when a credential is scoped to one.
  const { data: projects } = useQuery({ queryKey: ['projects'], queryFn: () => api.listProjects() })
  const isAdmin = useUserRole() === 'admin'
  const [showCreate, setShowCreate] = useState(false)
  const [name, setName] = useState('')
  const [registry, setRegistry] = useState('https://index.docker.io/v1/')
  const [flavor, setFlavor] = useState('')
  // A non-admin may only create project-scoped credentials, so the form starts there
  // rather than on an instance default they are not allowed to take.
  const [scope, setScope] = useState('')
  const [scopeProject, setScopeProject] = useState('')
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const isECR = flavor === 'ecr'

  // An ECR host has no usable registry password, so the type that stores an access key is
  // picked for it. Only while the type is still on "Detect": a choice made by hand stands.
  const onRegistryChange = (value: string) => {
    setRegistry(value)
    if (flavor === '' && isECRHost(value)) setFlavor('ecr')
  }

  // Derived rather than seeded into state: useUserRole resolves from the session, and a
  // useState initialiser that ran before it did would leave a non-admin on a scope the
  // server refuses, with no later correction.
  const effectiveScope = isAdmin ? scope : 'project'
  const createMutation = useMutation({
    mutationFn: () => api.createRegistrySecret({
      name, registry, username, password,
      flavor: flavor || undefined,
      // Omitted, the instance default applies. Sending the project only when the credential
      // is actually project-scoped keeps a stale selection from leaking into a global one.
      scope: (effectiveScope || undefined) as 'global' | 'project' | undefined,
      project: effectiveScope === 'project' ? scopeProject : undefined,
    }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['registrySecrets'] })
      setShowCreate(false)
      setName('')
      setRegistry('https://index.docker.io/v1/')
      setFlavor('')
      setUsername('')
      setPassword('')
    },
  })

  const deleteMutation = useMutation({
    mutationFn: (n: string) => api.deleteRegistrySecret(n),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['registrySecrets'] }),
  })

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <p className="text-sm text-text-secondary">
            Docker registry credentials for pulling private images.
          </p>
          <p className="text-xs text-text-tertiary mt-0.5">
            Attach to projects or override per app environment.
          </p>
        </div>
        <button onClick={() => setShowCreate(!showCreate)} className="btn-primary">
          <span className="flex items-center gap-2">
            <svg className="w-4 h-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
              <path strokeLinecap="round" strokeLinejoin="round" d="M12 4v16m8-8H4" />
            </svg>
            Add Registry
          </span>
        </button>
      </div>

      {showCreate && (
        <form onSubmit={(e) => { e.preventDefault(); createMutation.mutate() }} className="card p-5 space-y-4">
          <h3 className="section-title">Add Registry Credential</h3>
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
            <div>
              <label className="label">Name</label>
              <input value={name} onChange={(e) => setName(e.target.value)} className="input-field" placeholder="ghcr-creds" required />
            </div>
            <div>
              <label className="label">Registry URL</label>
              <input value={registry} onChange={(e) => onRegistryChange(e.target.value)} className="input-field font-mono text-xs" placeholder="https://index.docker.io/v1/" required />
              <p className="text-[11px] text-text-tertiary mt-1">
                Stored as the host your images are pulled from. A scheme, a :443 or a trailing
                path are removed, so this matches what the cluster looks for.
              </p>
            </div>
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
            <div>
              <label className="label">Type</label>
              <select value={flavor} onChange={(e) => setFlavor(e.target.value)} className="input-field text-xs">
                <option value="">Detect automatically</option>
                <option value="generic-v2">Docker Registry v2 (Harbor, Distribution, …)</option>
                <option value="harbor">Harbor</option>
                <option value="dockerhub">Docker Hub</option>
                <option value="ghcr">GitHub Container Registry</option>
                <option value="swr">Huawei Cloud SWR</option>
                <option value="ecr">Amazon ECR</option>
              </select>
              <p className="text-[11px] text-text-tertiary mt-1">
                {isECR
                  ? 'Stores an IAM access key. Vesta exchanges it for a registry login and renews the login every 6 hours.'
                  : 'Only affects listing repositories. Set it if the guess from the hostname is wrong.'}
              </p>
            </div>
            {isECR && (
              <div className="text-[11px] text-text-tertiary leading-relaxed sm:pt-6">
                <p>
                  Registry URL: <span className="font-mono text-text-secondary">&lt;account-id&gt;.dkr.ecr.&lt;region&gt;.amazonaws.com</span>
                </p>
                <p className="mt-1">
                  The key needs <span className="font-mono text-text-secondary">ecr:GetAuthorizationToken</span>,{' '}
                  <span className="font-mono text-text-secondary">BatchGetImage</span>,{' '}
                  <span className="font-mono text-text-secondary">GetDownloadUrlForLayer</span>,{' '}
                  <span className="font-mono text-text-secondary">DescribeRepositories</span> and{' '}
                  <span className="font-mono text-text-secondary">ListImages</span>, plus push permissions if Vesta builds push here.
                  Use an IAM user's key (AKIA…), not temporary credentials.
                </p>
              </div>
            )}
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
            <div>
              <label className="label">Scope</label>
              <select value={effectiveScope} onChange={(e) => setScope(e.target.value)} className="input-field text-xs">
                {/*
                  A global credential is usable by everyone who can reach this page, so
                  creating one is an instance-wide act and the server allows it only for
                  admins. Offering the option to someone who cannot use it would produce a
                  403 after they had filled in the whole form.
                */}
                {isAdmin && <option value="">Instance default</option>}
                {isAdmin && <option value="global">Global — usable across the instance</option>}
                <option value="project">Project — private to one project</option>
              </select>
              <p className="text-[11px] text-text-tertiary mt-1">
                {isAdmin
                  ? "A global credential can be listed and used by anyone who can reach this page. Scoping it to a project limits that to the project's members."
                  : 'Credentials you create belong to one project. Only an administrator can add one that works across the whole instance.'}
              </p>
            </div>
            {effectiveScope === 'project' && (
              <div>
                <label className="label">Project</label>
                <select
                  value={scopeProject}
                  onChange={(e) => setScopeProject(e.target.value)}
                  className="input-field text-xs"
                  required
                >
                  <option value="">Select a project...</option>
                  {(projects?.items || []).map((p: any) => (
                    <option key={p.name || p.id} value={p.name || p.id}>{p.displayName || p.name}</option>
                  ))}
                </select>
                <p className="text-[11px] text-text-tertiary mt-1">
                  You need permission to add secrets to whichever project you pick.
                </p>
              </div>
            )}
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
            <div>
              <label className="label">{isECR ? 'Access key ID' : 'Username'}</label>
              <input
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                className={`input-field${isECR ? ' font-mono text-xs' : ''}`}
                placeholder={isECR ? 'AKIA…' : 'username'}
                autoComplete="off"
                spellCheck={false}
                required
              />
            </div>
            <div>
              <label className="label">{isECR ? 'Secret access key' : 'Password / Token'}</label>
              <RevealableInput type="password" value={password} onChange={(e) => setPassword(e.target.value)} className="input-field" placeholder="••••••••" autoComplete="off" required />
            </div>
          </div>
          <div className="flex gap-3 pt-1">
            <button type="submit" disabled={createMutation.isPending} className="btn-primary">
              {createMutation.isPending ? 'Creating...' : 'Create'}
            </button>
            <button type="button" onClick={() => setShowCreate(false)} className="btn-ghost">Cancel</button>
          </div>
          {createMutation.isError && (
            <p className="text-status-failed text-xs">{(createMutation.error as Error).message}</p>
          )}
        </form>
      )}

      {isLoading && <Spinner />}

      {!isLoading && (!data?.items || data.items.length === 0) && (
        <div className="card px-6 py-12 text-center">
          <div className="w-10 h-10 rounded-xl bg-surface-3 flex items-center justify-center mx-auto mb-3">
            <svg className="w-5 h-5 text-text-tertiary" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={1.5}>
              <path strokeLinecap="round" strokeLinejoin="round" d="M12 15v2m-6 4h12a2 2 0 002-2v-6a2 2 0 00-2-2H6a2 2 0 00-2 2v6a2 2 0 002 2zm10-10V7a4 4 0 00-8 0v4h8z" />
            </svg>
          </div>
          <p className="text-sm text-text-secondary">No registry credentials yet</p>
          <p className="text-xs text-text-tertiary mt-1">Add Docker login credentials to pull private images</p>
        </div>
      )}

      {data?.items?.map((s: any) => (
        <div key={s.id} className="card-hover flex items-center justify-between px-5 py-4 group">
          <div className="flex items-center gap-4">
            <div className="w-9 h-9 rounded-lg bg-surface-3 flex items-center justify-center">
              <svg className="w-4 h-4 text-text-tertiary" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={1.8}>
                <path strokeLinecap="round" strokeLinejoin="round" d="M5 12h14M12 5l7 7-7 7" />
              </svg>
            </div>
            <div>
              <p className="text-sm font-medium text-text-primary">{s.name}</p>
              <div className="flex items-center gap-3 mt-0.5">
                <span className="text-xs text-text-tertiary font-mono">{s.registry}</span>
                {s.flavor === 'ecr' ? (
                  <>
                    <span className="text-[11px] text-text-tertiary">Amazon ECR · key {s.username}</span>
                    <ECRLoginState synced={s.synced} expiresAt={s.tokenExpiresAt} />
                  </>
                ) : (
                  <span className="text-[11px] text-text-tertiary">user: {s.username}</span>
                )}
                {/*
                  Shown on every row, including global ones. "Global" is the default and is
                  therefore the easy thing to end up with by accident -- a credential that is
                  usable instance-wide should say so rather than being the silent case.
                */}
                {s.scope === 'project' ? (
                  <span className="text-[11px] text-text-primary">project: {s.project}</span>
                ) : (
                  <span className="text-[11px] text-text-quaternary">global</span>
                )}
              </div>
            </div>
          </div>
          <div className="flex items-center gap-3">
            <RegistryTestButton name={s.name} />
            <button
              onClick={() => { if (confirm(`Delete registry credential "${s.name}"?`)) deleteMutation.mutate(s.name) }}
              className="text-xs text-text-tertiary hover:text-status-failed transition-colors opacity-0 group-hover:opacity-100"
            >
              Delete
            </button>
          </div>
        </div>
      ))}
    </div>
  )
}

// ECRLoginState says whether the operator holds a current ECR login for a credential. The
// access key itself never expires; the login traded for it does, every 12 hours.
function ECRLoginState({ synced, expiresAt }: { synced?: boolean; expiresAt?: string }) {
  if (synced === false) {
    return <span className="text-[11px] text-status-failed">Couldn’t get a login from AWS. Use Test for the reason.</span>
  }
  if (!expiresAt) {
    return <span className="text-[11px] text-text-tertiary">Waiting for the first login</span>
  }
  const when = new Date(expiresAt)
  return (
    <span className="text-[11px] text-text-tertiary" title={`Current login expires ${when.toLocaleString()}`}>
      Login renews automatically
    </span>
  )
}

// RegistryTestButton checks a credential against its registry on demand.
//
// It reports two different things, because they fail independently. The registry can accept
// the credential perfectly while the credential is still never used: the cluster looks it up
// by the host of the image being pulled, and a value stored with a scheme or a port produces
// a key no image matches. That second failure used to be invisible until a deploy sat in
// ImagePullBackOff blaming the image.
function RegistryTestButton({ name }: { name: string }) {
  const [result, setResult] = useState<RegistryTestResult | null>(null)

  const test = useMutation({
    mutationFn: () => api.testRegistrySecret(name),
    onSuccess: setResult,
  })

  return (
    <div className="flex items-center gap-2">
      {result && (
        <span
          className={`text-[11px] font-mono ${result.ok ? 'text-status-running' : 'text-status-failed'}`}
          title={result.error || ''}
        >
          {result.ok ? 'reachable' : (result.error ?? 'failed')}
        </span>
      )}

      {result && !result.normalized && (
        <span
          className="text-[11px] font-mono text-status-degraded"
          title={`Stored as "${result.registry}", but the cluster looks for "${result.authsKey}". Images from this registry will fail to pull with ImagePullBackOff. Recreate the credential to store it in the matching form.`}
        >
          will not match images
        </span>
      )}

      <button
        onClick={() => test.mutate()}
        disabled={test.isPending}
        className="text-xs text-text-tertiary hover:text-text-primary transition-colors"
      >
        {test.isPending ? 'Testing…' : 'Test'}
      </button>
    </div>
  )
}

function groupSecrets(secrets: any[]): Record<string, any[]> {
  const groups: Record<string, any[]> = {}
  for (const s of secrets) {
    const project = s.projectName || s.project || ''
    const app = s.appName || s.app || ''
    const env = s.environment || ''
    const key = [project, app, env].filter(Boolean).join(' / ') || ''
    if (!key) continue
    if (!groups[key]) groups[key] = []
    groups[key].push(s)
  }
  return groups
}

function CreateSecretForm({ apps, onClose }: { apps: any[]; onClose: () => void }) {
  const queryClient = useQueryClient()
  const [selectedAppId, setSelectedAppId] = useState('')
  const [selectedEnv, setSelectedEnv] = useState('')
  const [name, setName] = useState('')
  const [type, setType] = useState('Opaque')
  const [keys, setKeys] = useState([{ key: '', value: '' }])
  const [inputMode, setInputMode] = useState<'manual' | 'env'>('manual')
  const [envInput, setEnvInput] = useState('')
  const fileInputRef = useRef<HTMLInputElement>(null)

  const selectedApp = apps.find((a: any) => a.id === selectedAppId)
  const appEnvironments: string[] = selectedApp?.environments || selectedApp?.spec?.environments || []

  const parsedEnv = inputMode === 'env' ? parseEnvContent(envInput) : { data: {}, invalidKeys: [] }
  const parsedEnvKeys = parsedEnv.data
  const manualKeyErrors = inputMode === 'manual'
    ? keys.map(kv => (kv.key ? secretKeyError(kv.key) : null))
    : []
  const hasInvalidKeys = parsedEnv.invalidKeys.length > 0 || manualKeyErrors.some(Boolean)

  const handleFileUpload = (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    if (!file) return
    const reader = new FileReader()
    reader.onload = (ev) => setEnvInput(ev.target?.result as string)
    reader.readAsText(file)
    e.target.value = ''
  }

  const mutation = useMutation({
    mutationFn: (data: Record<string, string>) => {
      if (selectedAppId && selectedEnv) {
        return api.createAppEnvSecret(selectedAppId, selectedEnv, { data })
      }
      return api.updateSecret('', { data })
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['secrets'] })
      onClose()
    },
  })

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault()
    if (hasInvalidKeys) return
    let data: Record<string, string> = {}
    if (inputMode === 'env') {
      data = parsedEnvKeys
    } else {
      keys.forEach((kv) => { if (kv.key) data[kv.key] = kv.value })
    }
    if (Object.keys(data).length === 0) return
    mutation.mutate(data)
  }

  const hasData = inputMode === 'env'
    ? Object.keys(parsedEnvKeys).length > 0
    : keys.some(kv => kv.key)

  return (
    <form onSubmit={handleSubmit} className="card p-5 space-y-4">
      <h3 className="section-title">Create Secret</h3>

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <div>
          <label className="label">App</label>
          <select
            value={selectedAppId}
            onChange={(e) => { setSelectedAppId(e.target.value); setSelectedEnv('') }}
            className="input-field"
            required
          >
            <option value="">Select an app...</option>
            {apps.map((a: any) => (
              <option key={a.id} value={a.id}>{a.name} ({a.projectName || a.project || '—'})</option>
            ))}
          </select>
        </div>
        <div>
          <label className="label">Environment</label>
          <select
            value={selectedEnv}
            onChange={(e) => setSelectedEnv(e.target.value)}
            className="input-field"
            required
            disabled={!selectedAppId || appEnvironments.length === 0}
          >
            <option value="">Select environment...</option>
            {appEnvironments.map((env: string) => (
              <option key={env} value={env}>{env}</option>
            ))}
          </select>
          {selectedAppId && appEnvironments.length === 0 && (
            <p className="text-[11px] text-text-tertiary mt-1">No environments on this app</p>
          )}
        </div>
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <div>
          <label className="label">Name</label>
          <input value={name} onChange={(e) => setName(e.target.value)} className="input-field" required placeholder="my-secret" />
        </div>
        <div>
          <label className="label">Type</label>
          <select value={type} onChange={(e) => setType(e.target.value)} className="input-field">
            <option value="Opaque">Opaque</option>
            <option value="kubernetes.io/dockerconfigjson">Docker Registry</option>
            <option value="kubernetes.io/tls">TLS</option>
          </select>
        </div>
      </div>

      <div>
        <div className="flex items-center justify-between mb-2">
          <label className="label mb-0">Secret Data</label>
          <div className="flex items-center gap-1 bg-surface-1 border border-border rounded-lg p-0.5">
            <button
              type="button"
              onClick={() => setInputMode('manual')}
              className={`px-3 py-1 text-xs rounded-md transition-colors ${
 inputMode === 'manual'
 ? 'bg-surface-3 text-text-primary'
 : 'text-text-tertiary hover:text-text-secondary'
 }`}
            >
              Key-Value
            </button>
            <button
              type="button"
              onClick={() => setInputMode('env')}
              className={`px-3 py-1 text-xs rounded-md transition-colors ${
 inputMode === 'env'
 ? 'bg-surface-3 text-text-primary'
 : 'text-text-tertiary hover:text-text-secondary'
 }`}
            >
              Paste .env
            </button>
          </div>
        </div>

        {inputMode === 'manual' && (
          <>
            <div className="space-y-2">
              {keys.map((kv, i) => (
                <div key={i} className="space-y-1">
                  <div className="flex gap-2">
                    <input
                      value={kv.key}
                      onChange={(e) => { const u = [...keys]; u[i].key = e.target.value; setKeys(u) }}
                      placeholder="KEY"
                      className={`input-field flex-1 font-mono text-xs ${manualKeyErrors[i] ? 'border-status-failed' : ''}`}
                    />
                    <RevealableInput
                      value={kv.value}
                      onChange={(e) => { const u = [...keys]; u[i].value = e.target.value; setKeys(u) }}
                      placeholder="value"
                      type="password"
                      className="input-field flex-1"
                    />
                    {keys.length > 1 && (
                      <button type="button" onClick={() => setKeys(keys.filter((_, idx) => idx !== i))} className="px-2 text-text-tertiary hover:text-status-failed transition-colors">
                        <svg className="w-4 h-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
                          <path strokeLinecap="round" strokeLinejoin="round" d="M6 18L18 6M6 6l12 12" />
                        </svg>
                      </button>
                    )}
                  </div>
                  {manualKeyErrors[i] && (
                    <p className="text-[11px] text-status-failed">{manualKeyErrors[i]}</p>
                  )}
                </div>
              ))}
            </div>
            <button type="button" onClick={() => setKeys([...keys, { key: '', value: '' }])} className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors mt-2 font-mono">
              + Add key
            </button>
          </>
        )}

        {inputMode === 'env' && (
          <div className="space-y-2">
            <div className="flex flex-wrap items-center justify-between gap-3">
              <p className="text-[11px] text-text-tertiary">Paste .env content or upload a file. Format: KEY=value (one per line, # comments ignored).</p>
              <button
                type="button"
                onClick={() => fileInputRef.current?.click()}
                className="text-xs text-text-primary hover:underline underline-offset-4 transition-colors font-mono flex-shrink-0 ml-2"
              >
                Upload file
              </button>
              <input ref={fileInputRef} type="file" accept=".env,.env.*,text/plain" onChange={handleFileUpload} className="hidden" />
            </div>
            <textarea
              value={envInput}
              onChange={(e) => setEnvInput(e.target.value)}
              placeholder={"DATABASE_URL=postgres://...\nAPI_KEY=sk-...\nSECRET_TOKEN=abc123\n# Comments are ignored"}
              rows={8}
              className="input-field font-mono text-xs w-full"
              spellCheck={false}
            />
            {envInput && (
              <p className="text-[11px] text-text-tertiary">
                {Object.keys(parsedEnvKeys).length} key{Object.keys(parsedEnvKeys).length !== 1 ? 's' : ''} detected
              </p>
            )}
            {parsedEnv.invalidKeys.length > 0 && (
              <div className="text-[11px] text-status-failed space-y-1">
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
        )}
      </div>

      <div className="flex gap-3 pt-1">
        <button type="submit" disabled={!selectedAppId || !selectedEnv || !name || !hasData || hasInvalidKeys || mutation.isPending} className="btn-primary">
          {mutation.isPending ? 'Creating...' : 'Create Secret'}
        </button>
        <button type="button" onClick={onClose} className="btn-ghost">Cancel</button>
      </div>
      {mutation.isError && (
        <p className="text-status-failed text-xs">{(mutation.error as Error).message}</p>
      )}
    </form>
  )
}

