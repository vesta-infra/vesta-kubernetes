import { useState } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { api } from '../lib/api'
import { PageHeader } from '../components/ui'
import RegistrySetupModal from '../components/RegistrySetupModal'

const CATEGORIES = [
  { key: '', label: 'All' },
  { key: 'web', label: 'Web' },
  { key: 'runtime', label: 'Runtime' },
  { key: 'database', label: 'Database' },
  { key: 'messaging', label: 'Messaging' },
  { key: 'storage', label: 'Storage' },
  { key: 'registry', label: 'Registry' },
]

export default function TemplatesPage() {
  const [category, setCategory] = useState('')
  const [search, setSearch] = useState('')
  const [deployingId, setDeployingId] = useState<string | null>(null)

  const { data: templates, isLoading } = useQuery({
    queryKey: ['templates', category, search],
    queryFn: () => api.listTemplates({ category: category || undefined, search: search || undefined }),
  })

  return (
    <div className="space-y-6">
      <PageHeader
        title="Templates"
        meta="One-click deploys for databases, caches and tooling."
        actions={
          <input
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder="Search templates"
            aria-label="Search templates"
            className="input-field w-56"
          />
        }
      />

      <div className="flex flex-wrap gap-2">
        {CATEGORIES.map((cat) => (
          <button
            key={cat.key}
            onClick={() => setCategory(cat.key)}
            aria-pressed={category === cat.key}
            className={`h-8 px-3 rounded-control text-meta font-medium transition-colors ${
 category === cat.key
 ? 'bg-surface-4 text-text-primary border border-border-hover'
 : 'bg-surface-2 text-text-secondary border border-border hover:text-text-primary'
 }`}
          >
            {cat.label}
          </button>
        ))}
      </div>

      {isLoading && (
        <div className="flex items-center justify-center py-12">
          <svg className="w-5 h-5 animate-spin text-text-primary" fill="none" viewBox="0 0 24 24">
            <circle className="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" strokeWidth="4" />
            <path className="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4z" />
          </svg>
        </div>
      )}

      {templates?.items?.length === 0 && !isLoading && (
        <div className="card px-6 py-12 text-center">
          <p className="text-sm text-text-tertiary">No templates found</p>
        </div>
      )}

      <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
        {templates?.items?.map((tmpl: any) => {
          // tag is optional -- joining it unconditionally rendered "postgres:16:".
          const ref = [tmpl.image, tmpl.tag].filter(Boolean).join(':')
          return (
            <div
              key={tmpl.id}
              className="card-hover p-5 h-full flex flex-col group"
            >
              <div className="flex items-start gap-3">
                <div className="w-9 h-9 rounded-lg bg-surface-3 border border-border/80 flex items-center justify-center shrink-0 text-sm group-hover:border-border-hover group-hover:bg-surface-4 transition-all duration-300">
                  {tmpl.icon || (
                    <span className="text-xs font-mono font-semibold text-text-secondary group-hover:text-text-primary transition-colors">
                      {(tmpl.displayName || tmpl.name || '?').charAt(0).toUpperCase()}
                    </span>
                  )}
                </div>
                <div className="flex-1 min-w-0">
                  <h3 className="text-sm font-semibold text-text-primary truncate group-hover:text-text-primary transition-colors">
                    {tmpl.displayName || tmpl.name}
                  </h3>
                  {tmpl.category && <span className="chip mt-1.5">{tmpl.category}</span>}
                </div>
              </div>

              <p className="text-xs text-text-secondary leading-relaxed mt-4 line-clamp-2">{tmpl.description}</p>

              <div className="mt-auto flex items-center justify-between gap-3 pt-4 mt-5 border-t border-border/50">
                <span className="text-[11px] font-mono text-text-tertiary truncate" title={ref}>{ref}</span>
                {/* Outline until intent is shown -- three filled buttons per row all
                    shouted at once and none read as primary. */}
                <button
                  onClick={() => setDeployingId(tmpl.id)}
                  className="shrink-0 px-3 py-1.5 rounded-lg text-[11px] font-semibold border border-border bg-surface-2/60 text-text-secondary
 transition-all duration-200 group-hover:border-border-hover group-hover:text-text-primary
 hover:!bg-accent hover:!text-surface-0 hover:!border-accent"
                >
                  {tmpl.id === 'registry' ? 'Set up' : 'Deploy'}
                </button>
              </div>
            </div>
          )
        })}
      </div>

      {deployingId === 'registry' && (
        <RegistrySetupModal
          template={templates?.items?.find((t: any) => t.id === deployingId)}
          onClose={() => setDeployingId(null)}
        />
      )}

      {deployingId && deployingId !== 'registry' && (
        <DeployTemplateModal
          templateId={deployingId}
          template={templates?.items?.find((t: any) => t.id === deployingId)}
          onClose={() => setDeployingId(null)}
        />
      )}
    </div>
  )
}

function DeployTemplateModal({ templateId, template, onClose }: {
  templateId: string
  template: any
  onClose: () => void
}) {
  const templateName = template?.name || templateId
  const hasStorage = !!template?.dataPath
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [name, setName] = useState(templateId)
  const [project, setProject] = useState('')
  const [selectedEnvs, setSelectedEnvs] = useState<string[]>([])
  const [storageSize, setStorageSize] = useState('1Gi')
  const { data: projects } = useQuery({
    queryKey: ['projects'],
    queryFn: () => api.listProjects(),
  })

  const { data: environments } = useQuery({
    queryKey: ['environments', project],
    queryFn: () => api.listEnvironments(project),
    enabled: !!project,
  })

  const deployMutation = useMutation({
    mutationFn: () => api.deployTemplate(templateId, {
      project,
      name,
      environments: selectedEnvs,
      ...(hasStorage ? { storageSize } : {}),
    }),
    onSuccess: (res) => {
      queryClient.invalidateQueries({ queryKey: ['apps'] })
      onClose()
      if (res?.id) navigate(`/apps/${res.id}`)
    },
  })

  return (
    <div className="fixed inset-0 bg-black/50 flex items-center justify-center p-4 z-50" onClick={onClose}>
      <div className="card p-5 sm:p-6 w-full max-w-md max-h-[90dvh] overflow-y-auto" onClick={(e) => e.stopPropagation()}>
        <h3 className="section-title mb-4">Deploy {templateName}</h3>
        <form onSubmit={(e) => { e.preventDefault(); deployMutation.mutate() }} className="space-y-4">
          <div>
            <label className="label">App Name</label>
            <input value={name} onChange={(e) => setName(e.target.value)} className="input-field" required />
          </div>
          <div>
            <label className="label">Project</label>
            <select value={project} onChange={(e) => { setProject(e.target.value); setSelectedEnvs([]) }} className="input-field" required>
              <option value="">Select project...</option>
              {projects?.items?.map((p: any) => (
                <option key={p.name || p.id} value={p.name || p.id}>
                  {p.displayName || p.name}
                </option>
              ))}
            </select>
          </div>
          {project && environments?.items && environments.items.length > 0 && (
            <div>
              <label className="label">Environments</label>
              <div className="flex flex-wrap gap-2">
                {environments.items.map((env: any) => (
                  <label key={env.name} className="flex items-center gap-1.5 cursor-pointer">
                    <input
                      type="checkbox"
                      checked={selectedEnvs.includes(env.name)}
                      onChange={(e) => {
                        setSelectedEnvs(prev =>
                          e.target.checked ? [...prev, env.name] : prev.filter(n => n !== env.name)
                        )
                      }}
                      className="w-3.5 h-3.5 rounded border-border bg-surface-1 text-text-primary focus:ring-accent/20"
                    />
                    <span className="text-xs font-mono text-text-secondary">{env.name}</span>
                  </label>
                ))}
              </div>
            </div>
          )}
          {hasStorage && (
            <div>
              <label className="label">Storage Size</label>
              <select value={storageSize} onChange={(e) => setStorageSize(e.target.value)} className="input-field">
                <option value="1Gi">1 GB</option>
                <option value="5Gi">5 GB</option>
                <option value="10Gi">10 GB</option>
                <option value="20Gi">20 GB</option>
                <option value="50Gi">50 GB</option>
              </select>
              <p className="text-[11px] text-text-tertiary mt-1">Persistent volume for {template?.dataPath}</p>
            </div>
          )}
          <div className="flex gap-3 pt-2">
            <button type="submit" disabled={deployMutation.isPending || !project || !name} className="btn-primary">
              {deployMutation.isPending ? 'Deploying...' : 'Deploy'}
            </button>
            <button type="button" onClick={onClose} className="btn-ghost">Cancel</button>
          </div>
          {deployMutation.isError && (
            <p className="text-status-failed text-xs">{(deployMutation.error as Error).message}</p>
          )}
        </form>
      </div>
    </div>
  )
}
