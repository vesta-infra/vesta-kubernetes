import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../lib/api'
import { useUserRole } from '../lib/useRole'
import RevealableInput from './RevealableInput'

// A private Amazon ECR registry host: <account>.dkr.ecr[-fips].<region>.amazonaws.com[.cn].
// Mirrors registry.ECRRegion in the API.
const ECR_HOST = /^\d{12}\.dkr\.ecr(-fips)?\.[a-z0-9-]+\.amazonaws\.com(\.cn)?$/i

function isECRHost(registry: string): boolean {
  const host = registry.trim().replace(/^https?:\/\//i, '').split('/')[0].replace(/:443$/, '')
  return ECR_HOST.test(host)
}

/**
 * Stores the login for a registry Vesta does not run. Given a project, the credential
 * belongs to it and the scope choice is not shown.
 */
export default function RegistryCredentialForm({ project, onCreated, onCancel }: {
  project?: string
  onCreated: (name: string) => void
  onCancel: () => void
}) {
  const queryClient = useQueryClient()
  // Only needed to populate the project picker when a credential is scoped to one.
  const { data: projects } = useQuery({ queryKey: ['projects'], queryFn: () => api.listProjects(), enabled: !project })
  const isAdmin = useUserRole() === 'admin'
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
  const effectiveScope = isAdmin && !project ? scope : 'project'
  const createMutation = useMutation({
    mutationFn: () => api.createRegistrySecret({
      name, registry, username, password,
      flavor: flavor || undefined,
      // Omitted, the instance default applies. Sending the project only when the credential
      // is actually project-scoped keeps a stale selection from leaking into a global one.
      scope: (effectiveScope || undefined) as 'global' | 'project' | undefined,
      project: effectiveScope === 'project' ? project || scopeProject : undefined,
    }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['registrySecrets'] })
      onCreated(name)
    },
  })

  return (
    <form onSubmit={(e) => { e.preventDefault(); createMutation.mutate() }} className="space-y-4">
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
      {!project && (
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
      )}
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
        <button type="button" onClick={onCancel} className="btn-ghost">Cancel</button>
      </div>
      {createMutation.isError && (
        <p className="text-status-failed text-xs">{(createMutation.error as Error).message}</p>
      )}
    </form>
  )
}
