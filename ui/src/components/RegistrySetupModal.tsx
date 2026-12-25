import { useState } from 'react'
import type { ReactNode } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { api } from '../lib/api'
import CopyEnvButton from './CopyEnvButton'
import RegistryCredentialForm from './RegistryCredentialForm'
import RevealableInput from './RevealableInput'

/**
 * Gives a project somewhere to keep its images: a registry hosted here, or one that already
 * exists. Both end the same way, with a registry credential to pick when creating an app.
 */
export default function RegistrySetupModal({ template, onClose }: { template: any; onClose: () => void }) {
  const [mode, setMode] = useState<'host' | 'external'>('host')
  const [project, setProject] = useState('')
  const [hosted, setHosted] = useState<any>(null)
  const [external, setExternal] = useState('')
  const { data: projects } = useQuery({ queryKey: ['projects'], queryFn: () => api.listProjects() })

  // Once a registry is created its password is on screen for the only time, so a stray
  // click outside must not close the dialog.
  const dismiss = hosted ? undefined : onClose

  let body: ReactNode
  if (hosted) {
    body = <HostedResult result={hosted} onClose={onClose} />
  } else if (external) {
    body = <ExternalResult name={external} onClose={onClose} />
  } else {
    body = (
      <div className="space-y-4">
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-2" role="group" aria-label="Which registry to use">
          {([
            ['host', 'Host one here', 'Runs in this cluster. Needs a hostname.'],
            ['external', 'Use an existing one', 'Docker Hub, GHCR, ECR, Harbor and others.'],
          ] as const).map(([key, title, detail]) => (
            <button
              key={key}
              type="button"
              aria-pressed={mode === key}
              onClick={() => setMode(key)}
              className={`text-left rounded-lg border p-3 transition-colors ${
                mode === key ? 'border-accent bg-surface-4' : 'border-border bg-surface-1 hover:border-border-hover'
              }`}
            >
              <span className="block text-sm font-medium text-text-primary">{title}</span>
              <span className="block text-[11px] text-text-tertiary mt-0.5">{detail}</span>
            </button>
          ))}
        </div>
        <div>
          <label className="label" htmlFor="registry-project">Project</label>
          <select id="registry-project" value={project} onChange={(e) => setProject(e.target.value)} className="input-field">
            <option value="">Select project...</option>
            {projects?.items?.map((p: any) => (
              <option key={p.name || p.id} value={p.name || p.id}>{p.displayName || p.name}</option>
            ))}
          </select>
        </div>
        {!project ? (
          <button type="button" onClick={onClose} className="btn-ghost">Cancel</button>
        ) : mode === 'external' ? (
          <RegistryCredentialForm key={project} project={project} onCreated={setExternal} onCancel={onClose} />
        ) : (
          <HostForm key={project} project={project} template={template} onCreated={setHosted} onCancel={onClose} />
        )}
      </div>
    )
  }

  return (
    <div className="fixed inset-0 bg-black/50 flex items-center justify-center p-4 z-50" onClick={dismiss}>
      <div
        role="dialog"
        aria-modal="true"
        aria-label="Container registry"
        className="card p-5 sm:p-6 w-full max-w-xl max-h-[90dvh] overflow-y-auto"
        onClick={(e) => e.stopPropagation()}
      >
        <h3 className="section-title mb-4">Container registry</h3>
        {body}
      </div>
    </div>
  )
}

function HostForm({ project, template, onCreated, onCancel }: {
  project: string
  template: any
  onCreated: (result: any) => void
  onCancel: () => void
}) {
  const queryClient = useQueryClient()
  const [name, setName] = useState(template.id)
  const [environment, setEnvironment] = useState('')
  const [domain, setDomain] = useState('')
  const [clusterIssuer, setClusterIssuer] = useState('')
  const [storageSize, setStorageSize] = useState(template.storageSize || '20Gi')

  const { data: environments } = useQuery({
    queryKey: ['environments', project],
    queryFn: () => api.listEnvironments(project),
  })
  const { data: ssl } = useQuery({ queryKey: ['sslProviders'], queryFn: () => api.listSSLProviders(), retry: false })

  const deploy = useMutation({
    mutationFn: () => api.deployTemplate(template.id, {
      project, name, environments: [environment], storageSize, domain,
      clusterIssuer: clusterIssuer || undefined,
    }),
    onSuccess: (res) => {
      queryClient.invalidateQueries({ queryKey: ['apps'] })
      queryClient.invalidateQueries({ queryKey: ['registrySecrets'] })
      onCreated(res)
    },
  })

  return (
    <form onSubmit={(e) => { e.preventDefault(); deploy.mutate() }} className="space-y-4">
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <div>
          <label className="label" htmlFor="registry-name">App name</label>
          <input id="registry-name" value={name} onChange={(e) => setName(e.target.value)} className="input-field" required />
        </div>
        <div>
          <label className="label" htmlFor="registry-env">Runs in environment</label>
          <select id="registry-env" value={environment} onChange={(e) => setEnvironment(e.target.value)} className="input-field" required>
            <option value="">Select environment...</option>
            {environments?.items?.map((env: any) => <option key={env.name} value={env.name}>{env.name}</option>)}
          </select>
          {environments?.items?.length === 0 && (
            <p className="text-[11px] text-status-degraded mt-1">This project has no environments. Add one first.</p>
          )}
        </div>
      </div>
      <div>
        <label className="label" htmlFor="registry-domain">Hostname</label>
        <input
          id="registry-domain"
          value={domain}
          onChange={(e) => setDomain(e.target.value)}
          className="input-field font-mono text-sm"
          placeholder="registry.example.com"
          spellCheck={false}
          required
        />
        <p className="text-[11px] text-text-tertiary mt-1">
          Point this name at your ingress controller first. Your nodes pull images from it over HTTPS,
          so it needs a certificate they trust.
        </p>
      </div>
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <div>
          <label className="label" htmlFor="registry-issuer">Certificate issuer</label>
          <select id="registry-issuer" value={clusterIssuer} onChange={(e) => setClusterIssuer(e.target.value)} className="input-field text-sm">
            <option value="">Use the instance default</option>
            {ssl?.providers?.map((p) => (
              <option key={p.name} value={p.name}>
                {p.name}{p.isDefault ? ' (default)' : ''}{p.ready ? '' : ' — not ready'}
              </option>
            ))}
          </select>
          {ssl && ssl.providers.length === 0 && (
            <p className="text-[11px] text-status-degraded mt-1">No issuers configured. Add one in Settings, under SSL Certificates.</p>
          )}
        </div>
        <div>
          <label className="label" htmlFor="registry-storage">Storage size</label>
          <select id="registry-storage" value={storageSize} onChange={(e) => setStorageSize(e.target.value)} className="input-field">
            {[10, 20, 50, 100, 200].map((gb) => <option key={gb} value={`${gb}Gi`}>{gb} GB</option>)}
          </select>
        </div>
      </div>
      <div className="flex gap-3 pt-1">
        <button type="submit" disabled={deploy.isPending} className="btn-primary">
          {deploy.isPending ? 'Deploying...' : 'Deploy registry'}
        </button>
        <button type="button" onClick={onCancel} className="btn-ghost">Cancel</button>
      </div>
      {deploy.isError && <p className="text-status-failed text-xs">{(deploy.error as Error).message}</p>}
    </form>
  )
}

function HostedResult({ result, onClose }: { result: any; onClose: () => void }) {
  const navigate = useNavigate()
  const { host, credential, username, password } = result.registry
  return (
    <div className="space-y-4">
      <p className="text-sm text-text-secondary">
        The registry is starting. It can be used once its certificate is issued.
      </p>
      <UseIt repository={`${host}/my-app`} credential={credential} />
      <div className="rounded-lg border border-border bg-surface-1 p-3 space-y-3">
        <p className="text-xs text-text-secondary">
          To push from CI outside Vesta, sign in with this. The password is not shown again.
        </p>
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div>
            <label className="label">Username</label>
            <input readOnly value={username} className="input-field font-mono text-xs" />
          </div>
          <div>
            <label className="label">Password</label>
            <RevealableInput type="password" readOnly value={password} className="input-field font-mono text-xs" />
          </div>
        </div>
        <CopyEnvButton
          label="Copy login as .env"
          values={{ REGISTRY_HOST: host, REGISTRY_USERNAME: username, REGISTRY_PASSWORD: password }}
        />
      </div>
      <div className="flex gap-3">
        <button type="button" className="btn-primary" onClick={() => { onClose(); navigate(`/apps/${result.id}`) }}>Open the registry app</button>
        <button type="button" className="btn-ghost" onClick={onClose}>Done</button>
      </div>
    </div>
  )
}

function ExternalResult({ name, onClose }: { name: string; onClose: () => void }) {
  const { data: test, isLoading, error } = useQuery({
    queryKey: ['registry-test', name],
    queryFn: () => api.testRegistrySecret(name),
    retry: false,
  })
  const problem = (error as Error | null)?.message || (test && !test.ok ? test.error || 'the registry refused the login' : '')
  const host = test?.flavor === 'dockerhub' ? 'docker.io' : test?.authsKey

  return (
    <div className="space-y-4">
      {isLoading && <p className="text-sm text-text-secondary">Saved. Checking the login…</p>}
      {problem && (
        <p className="text-sm text-status-failed break-words" role="alert">
          Saved, but the check failed: {problem}. To correct it, delete {name} under Secrets and add it again.
        </p>
      )}
      {test?.ok && (
        <>
          <p className="text-sm text-text-secondary">Connected. The registry accepted the login.</p>
          <UseIt repository={`${host}/my-org/my-app`} credential={name} />
        </>
      )}
      <button type="button" className="btn-primary" onClick={onClose}>Done</button>
    </div>
  )
}

function UseIt({ repository, credential }: { repository: string; credential: string }) {
  return (
    <div className="text-xs text-text-secondary space-y-1">
      <p>When you create an app that builds from Git:</p>
      <ul className="list-disc pl-5 space-y-1">
        <li>set its image repository to a name like <span className="font-mono text-text-primary break-all">{repository}</span></li>
        <li>choose <span className="font-mono text-text-primary break-all">{credential}</span> as its pull secret; builds push with it too</li>
      </ul>
    </div>
  )
}
