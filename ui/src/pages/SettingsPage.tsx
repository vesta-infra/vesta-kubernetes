import { useState, useEffect, useCallback } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../lib/api'
import RevealableInput from '../components/RevealableInput'
import { CreateBackup, RestoreBackup } from '../components/BackupSettings'
import { useUserRole, useCurrentUsername } from '../lib/useRole'
import MFAEnrollment from '../components/MFAEnrollment'
import ReauthPrompt from '../components/ReauthPrompt'
import UIDomainSettings from '../components/UIDomainSettings'
import DashboardMiddlewares from '../components/DashboardMiddlewares'
import { BackupCodes } from '../components/MFAChallenge'
import SSLProvidersSection from '../components/SSLProviders'
import DatabaseSettings from '../components/DatabaseSettings'
import { AppDefaultsForm, NetworkForm, PodSizesForm } from '../components/PlatformSettings'
import SecuritySection from '../components/SecuritySection'
import CostSettings from '../components/CostSettings'
import SecretStoresSection from '../components/SecretStoresSection'
import InstanceEmailSettings from '../components/InstanceEmailSettings'
import { PageHeader, Spinner, TabBar } from '../components/ui'

const SETTINGS_TABS = ['general', 'teams', 'users', 'roles', 'audit', 'webhooks', 'notifications', 'integrations', 'platform', 'ssl', 'security', 'cost', 'system', 'backup'] as const
type SettingsTab = typeof SETTINGS_TABS[number]

export default function SettingsPage() {
  // The tab lives in the URL, so a refresh, a shared link or the back button lands on the
  // same tab. It used to be component state that read ?tab= once, for four tabs only, and
  // never wrote it back -- so every refresh returned to General.
  const [searchParams, setSearchParams] = useSearchParams()
  const tabParam = searchParams.get('tab') as SettingsTab | null
  const activeTab: SettingsTab = tabParam && SETTINGS_TABS.includes(tabParam) ? tabParam : 'general'
  const setActiveTab = useCallback((tab: SettingsTab) => {
    setSearchParams(prev => { prev.set('tab', tab); return prev }, { replace: true })
  }, [setSearchParams])
  const role = useUserRole()
  const isAdmin = role === 'admin'

  const tabs = [
    { key: 'general' as const, label: 'General' },
    { key: 'teams' as const, label: 'Teams' },
    { key: 'users' as const, label: 'Users' },
    { key: 'roles' as const, label: 'Roles' },
    ...(isAdmin ? [
      { key: 'platform' as const, label: 'Platform' },
      { key: 'ssl' as const, label: 'SSL Certificates' },
      { key: 'security' as const, label: 'Security' },
      { key: 'cost' as const, label: 'Cost' },
      { key: 'system' as const, label: 'System' },
      { key: 'backup' as const, label: 'Backup' },
      { key: 'notifications' as const, label: 'Notifications' },
      { key: 'integrations' as const, label: 'Integrations' },
      { key: 'audit' as const, label: 'Audit Log' },
      { key: 'webhooks' as const, label: 'Webhooks' },
    ] : []),
  ]

  return (
    <div className="space-y-6">
      <PageHeader title="Settings" meta="Manage your profile, teams, access and integrations." />

      <TabBar label="Settings sections" tabs={tabs as any} active={activeTab as any} onChange={(k: any) => setActiveTab(k)} />

      {activeTab === 'general' && (
        <div className="space-y-8">
          <ProfileSection />
          <ChangePasswordSection />
          <TwoFactorSection />
          <APIKeysSection />
          <InstanceIdentitySection />
        </div>
      )}

      {activeTab === 'teams' && (
        <div className="space-y-8">
          <TeamsSection />
        </div>
      )}

      {activeTab === 'users' && (
        <div className="space-y-8">
          <UserManagementSection />
        </div>
      )}

      {activeTab === 'roles' && (
        <div className="space-y-8">
          <RolesSection />
          {isAdmin && <MFAPolicySection />}
        </div>
      )}

      {activeTab === 'audit' && isAdmin && (
        <div className="space-y-8">
          <AuditLogSection />
        </div>
      )}

      {activeTab === 'webhooks' && isAdmin && (
        <div className="space-y-8">
          <WebhookDeliveriesSection />
        </div>
      )}

      {activeTab === 'platform' && isAdmin && (
        <div className="space-y-8">
          <SettingsSection
            title="App defaults"
            description="What apps get unless they set their own. The certificate they use by default is under SSL Certificates."
          >
            <AppDefaultsForm />
          </SettingsSection>
          <SettingsSection title="App sizes" description="The CPU and memory choices offered for apps and add-ons.">
            <PodSizesForm />
          </SettingsSection>
          <SettingsSection
            title="Access to Vesta"
            description="How this dashboard is reached from outside. Its own hostname is set under SSL Certificates."
          >
            <NetworkForm />
          </SettingsSection>
        </div>
      )}

      {activeTab === 'ssl' && isAdmin && (
        <div className="space-y-8">
          <UIDomainSettings />
          <DashboardMiddlewares />
          <SettingsSection
            title="SSL Certificates"
            description="Certificate providers apps can issue TLS certificates from. Vesta creates these as cert-manager ClusterIssuers; the default is used by any app that does not pick its own."
          >
            <SSLProvidersSection />
          </SettingsSection>
        </div>
      )}

      {activeTab === 'security' && isAdmin && (
        <div className="space-y-8">
          <SecuritySection />
        </div>
      )}

      {activeTab === 'cost' && isAdmin && (
        <div className="space-y-8">
          <CostSettings />
        </div>
      )}

      {activeTab === 'system' && isAdmin && (
        <div className="space-y-8">
          <SystemVersionSection />
          <SettingsSection
            title="Database"
            description="Where Vesta keeps users, settings and history. Your apps' own databases are not affected."
          >
            <DatabaseSettings />
          </SettingsSection>
        </div>
      )}

      {activeTab === 'backup' && isAdmin && (
        <div className="space-y-8">
          <SettingsSection
            title="Back up"
            description="Save projects, apps, settings, secrets, certificates, users and API keys to one encrypted file, to restore in another cluster."
          >
            <CreateBackup />
          </SettingsSection>
          <SettingsSection
            title="Restore"
            description="Add a backup's contents to this installation. Nothing that already exists is changed, so it is safe to run again."
          >
            <RestoreBackup />
          </SettingsSection>
        </div>
      )}

      {activeTab === 'notifications' && isAdmin && (
        <div className="space-y-8">
          <SettingsSection
            title="Email"
            description="The mail server Vesta sends password resets and invites from. Deploy and build notifications are set up in each project."
          >
            <InstanceEmailSettings />
          </SettingsSection>
        </div>
      )}

      {activeTab === 'integrations' && isAdmin && (
        <div className="space-y-8">
          <GitConnectionsSection />
          <GitHubAppSection />
          <SecretStoresSection />
        </div>
      )}
    </div>
  )
}

// Settings sections put their heading and a one-line explanation in a left column
// so the form isn't a narrow ribbon in a very wide card.
function SettingsSection({ title, description, children }: { title: string; description?: string; children: React.ReactNode }) {
  return (
    <section className="card p-6 grid grid-cols-1 lg:grid-cols-[220px_1fr] gap-5 lg:gap-10">
      <div>
        <h3 className="section-title">{title}</h3>
        {description && <p className="text-xs text-text-tertiary leading-relaxed mt-2">{description}</p>}
      </div>
      <div className="min-w-0">{children}</div>
    </section>
  )
}

function ProfileSection() {
  const queryClient = useQueryClient()
  const { data: user, isLoading } = useQuery({
    queryKey: ['currentUser'],
    queryFn: () => api.getCurrentUser(),
  })

  const [displayName, setDisplayName] = useState('')
  const [email, setEmail] = useState('')
  const [saved, setSaved] = useState(false)

  useEffect(() => {
    if (user) {
      setDisplayName(user.displayName || '')
      setEmail(user.email || '')
    }
  }, [user])

  const mutation = useMutation({
    mutationFn: () => api.updateProfile({ displayName, email }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['currentUser'] })
      const stored = localStorage.getItem('vesta-user')
      if (stored) {
        try {
          const parsed = JSON.parse(stored)
          parsed.email = email
          localStorage.setItem('vesta-user', JSON.stringify(parsed))
        } catch { /* ignore */ }
      }
      setSaved(true)
      setTimeout(() => setSaved(false), 3000)
    },
  })

  if (isLoading) return <Spinner />

  return (
    <SettingsSection title="Profile" description="How you appear across the platform. Your username can't be changed.">
      <form
        onSubmit={(e) => { e.preventDefault(); mutation.mutate() }}
        className="space-y-4 max-w-xl"
      >
        <div>
          <label className="label">Username</label>
          <input value={user?.username || ''} className="input-field opacity-60 cursor-not-allowed" disabled />
        </div>
        <div>
          <label className="label">Display Name</label>
          <input
            value={displayName}
            onChange={(e) => setDisplayName(e.target.value)}
            className="input-field"
            placeholder="Your display name"
          />
        </div>
        <div>
          <label className="label">Email</label>
          <input
            type="email"
            value={email}
            onChange={(e) => setEmail(e.target.value)}
            className="input-field"
          />
        </div>
        <div className="flex items-center gap-3">
          <button type="submit" disabled={mutation.isPending} className="btn-primary">
            {mutation.isPending ? 'Saving...' : 'Save Changes'}
          </button>
          {saved && <span className="text-xs text-status-running">Saved</span>}
          {mutation.isError && (
            <span className="text-xs text-status-failed">{(mutation.error as Error).message}</span>
          )}
        </div>
      </form>
    </SettingsSection>
  )
}

function ChangePasswordSection() {
  const [currentPassword, setCurrentPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')
  const [confirmPassword, setConfirmPassword] = useState('')
  const [error, setError] = useState('')
  const [success, setSuccess] = useState(false)

  const mutation = useMutation({
    mutationFn: () => api.changePassword({ currentPassword, newPassword }),
    onSuccess: () => {
      setCurrentPassword('')
      setNewPassword('')
      setConfirmPassword('')
      setSuccess(true)
      setError('')
      setTimeout(() => setSuccess(false), 3000)
    },
    onError: (err: Error) => {
      setError(err.message)
      setSuccess(false)
    },
  })

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault()
    setError('')
    if (newPassword !== confirmPassword) {
      setError('Passwords do not match')
      return
    }
    if (newPassword.length < 8) {
      setError('Password must be at least 8 characters')
      return
    }
    mutation.mutate()
  }

  return (
    <SettingsSection title="Change Password" description="Use at least 8 characters. You'll stay signed in on this device.">
      <form onSubmit={handleSubmit} className="space-y-4 max-w-xl">
        <div>
          <label className="label">Current Password</label>
          <input
            type="password"
            value={currentPassword}
            onChange={(e) => setCurrentPassword(e.target.value)}
            className="input-field"
            required
          />
        </div>
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
          <div>
            <label className="label">New Password</label>
            <input
              type="password"
              value={newPassword}
              onChange={(e) => setNewPassword(e.target.value)}
              className="input-field"
              required
              minLength={8}
            />
          </div>
          <div>
            <label className="label">Confirm New Password</label>
            <input
              type="password"
              value={confirmPassword}
              onChange={(e) => setConfirmPassword(e.target.value)}
              className="input-field"
              required
            />
          </div>
        </div>
        {error && (
          <p className="text-status-failed text-xs">{error}</p>
        )}
        <div className="flex items-center gap-3">
          <button type="submit" disabled={mutation.isPending} className="btn-primary">
            {mutation.isPending ? 'Changing...' : 'Change Password'}
          </button>
          {success && <span className="text-xs text-status-running">Password changed</span>}
        </div>
      </form>
    </SettingsSection>
  )
}

function TeamsSection() {
  const queryClient = useQueryClient()
  const { data: teams, isLoading } = useQuery({ queryKey: ['teams'], queryFn: () => api.listTeams() })
  const [showCreate, setShowCreate] = useState(false)
  const [expandedTeam, setExpandedTeam] = useState<string | null>(null)

  const deleteMutation = useMutation({
    mutationFn: (id: string) => api.deleteTeam(id),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['teams'] }),
  })

  return (
    <section className="card p-6">
      <div className="flex items-center justify-between mb-5">
        <h3 className="section-title">Teams</h3>
        <button onClick={() => setShowCreate(!showCreate)} className="btn-ghost text-xs">
          <span className="flex items-center gap-1.5">
            <svg className="w-3.5 h-3.5" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
              <path strokeLinecap="round" strokeLinejoin="round" d="M12 4v16m8-8H4" />
            </svg>
            Create Team
          </span>
        </button>
      </div>

      {showCreate && <CreateTeamForm onClose={() => setShowCreate(false)} />}

      {isLoading && <Spinner />}

      {!isLoading && (!teams?.items || teams.items.length === 0) && (
        <p className="text-sm text-text-tertiary">No teams yet</p>
      )}

      <div className="space-y-2">
        {teams?.items?.map((team: any) => (
          <div key={team.id}>
            <div
              className="card-hover flex items-center justify-between px-5 py-4 group cursor-pointer"
              onClick={() => setExpandedTeam(expandedTeam === team.id ? null : team.id)}
            >
              <div className="flex items-center gap-4">
                <div className="w-9 h-9 rounded-lg bg-surface-3 flex items-center justify-center">
                  <svg className="w-4 h-4 text-text-tertiary" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={1.8}>
                    <path strokeLinecap="round" strokeLinejoin="round" d="M17 20h5v-2a3 3 0 00-5.356-1.857M17 20H7m10 0v-2c0-.656-.126-1.283-.356-1.857M7 20H2v-2a3 3 0 015.356-1.857M7 20v-2c0-.656.126-1.283.356-1.857m0 0a5.002 5.002 0 019.288 0M15 7a3 3 0 11-6 0 3 3 0 016 0zm6 3a2 2 0 11-4 0 2 2 0 014 0zM7 10a2 2 0 11-4 0 2 2 0 014 0z" />
                  </svg>
                </div>
                <div>
                  <p className="text-sm font-medium text-text-primary">{team.displayName || team.name}</p>
                  <p className="text-xs text-text-tertiary font-mono mt-0.5">{team.name}</p>
                </div>
              </div>
              <div className="flex items-center gap-4">
                <span className="text-xs font-mono text-text-tertiary">
                  {team.memberCount ?? team.members?.length ?? 0} member{(team.memberCount ?? team.members?.length ?? 0) !== 1 ? 's' : ''}
                </span>
                <button
                  onClick={(e) => {
                    e.stopPropagation()
                    if (confirm(`Delete team "${team.name}"?`))
                      deleteMutation.mutate(team.id)
                  }}
                  className="text-xs text-text-tertiary hover:text-status-failed transition-colors opacity-0 group-hover:opacity-100"
                >
                  Delete
                </button>
                <svg
                  className={`w-4 h-4 text-text-tertiary transition-transform ${expandedTeam === team.id ? 'rotate-180' : ''}`}
                  fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}
                >
                  <path strokeLinecap="round" strokeLinejoin="round" d="M19 9l-7 7-7-7" />
                </svg>
              </div>
            </div>

            {expandedTeam === team.id && (
              <TeamMembers teamId={team.id} />
            )}
          </div>
        ))}
      </div>
    </section>
  )
}

function CreateTeamForm({ onClose }: { onClose: () => void }) {
  const queryClient = useQueryClient()
  const [name, setName] = useState('')
  const [displayName, setDisplayName] = useState('')

  const mutation = useMutation({
    mutationFn: () => api.createTeam({ name, displayName: displayName || undefined }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['teams'] })
      onClose()
    },
  })

  return (
    <form
      onSubmit={(e) => { e.preventDefault(); mutation.mutate() }}
      className="bg-surface-1 border border-border rounded-lg p-4 space-y-4 mb-4"
    >
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <div>
          <label className="label">Name</label>
          <input value={name} onChange={(e) => setName(e.target.value)} className="input-field" required placeholder="engineering" />
        </div>
        <div>
          <label className="label">Display Name</label>
          <input value={displayName} onChange={(e) => setDisplayName(e.target.value)} className="input-field" placeholder="Engineering Team" />
        </div>
      </div>
      <div className="flex gap-3">
        <button type="submit" disabled={mutation.isPending} className="btn-primary">
          {mutation.isPending ? 'Creating...' : 'Create Team'}
        </button>
        <button type="button" onClick={onClose} className="btn-ghost">Cancel</button>
      </div>
      {mutation.isError && (
        <p className="text-status-failed text-xs">{(mutation.error as Error).message}</p>
      )}
    </form>
  )
}

function TeamMembers({ teamId }: { teamId: string }) {
  const queryClient = useQueryClient()
  const [userId, setUserId] = useState('')
  const [role, setRole] = useState('developer')

  const { data: team, isLoading: teamLoading } = useQuery({
    queryKey: ['team', teamId],
    queryFn: () => api.getTeam(teamId),
  })

  const { data: users } = useQuery({
    queryKey: ['users'],
    queryFn: () => api.listUsers(),
  })

  const members = team?.members || []
  const memberIds = new Set(members.map((m: any) => m.userId || m.id))
  const availableUsers = (users?.items || []).filter((u: any) => !memberIds.has(u.id))

  const addMutation = useMutation({
    mutationFn: () => api.addTeamMember(teamId, { userId, role }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['team', teamId] })
      queryClient.invalidateQueries({ queryKey: ['teams'] })
      setUserId('')
      setRole('developer')
    },
  })

  const removeMutation = useMutation({
    mutationFn: (uid: string) => api.removeTeamMember(teamId, uid),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['team', teamId] })
      queryClient.invalidateQueries({ queryKey: ['teams'] })
    },
  })

  return (
    <div className="ml-14 mr-5 mb-3 bg-surface-1 border border-border rounded-lg p-4">
      {teamLoading && <Spinner />}

      {!teamLoading && (
        <>
      <p className="text-xs font-semibold text-text-secondary mb-3">Members</p>

      {members.length === 0 && (
        <p className="text-xs text-text-tertiary mb-3">No members</p>
      )}

      <div className="space-y-1.5 mb-4">
        {members.map((m: any) => (
          <div key={m.userId || m.id} className="flex items-center justify-between py-1.5 group">
            <div className="flex items-center gap-2">
              <span className="text-sm text-text-primary">{m.username || m.userId || m.id}</span>
              <span className="text-[11px] font-mono bg-surface-3 text-text-tertiary px-2 py-0.5 rounded">{m.role}</span>
            </div>
            <button
              onClick={() => removeMutation.mutate(m.userId || m.id)}
              className="text-xs text-text-tertiary hover:text-status-failed transition-colors opacity-0 group-hover:opacity-100"
            >
              Remove
            </button>
          </div>
        ))}
      </div>

      <form
        onSubmit={(e) => { e.preventDefault(); addMutation.mutate() }}
        className="flex items-end gap-3"
      >
        <div className="flex-1">
          <label className="label">User</label>
          <select value={userId} onChange={(e) => setUserId(e.target.value)} className="input-field" required>
            <option value="">Select user...</option>
            {availableUsers.map((u: any) => (
              <option key={u.id} value={u.id}>
                {u.displayName || u.username}{u.email ? ` (${u.email})` : ''}
              </option>
            ))}
          </select>
        </div>
        <div className="w-36">
          <label className="label">Role</label>
          <select value={role} onChange={(e) => setRole(e.target.value)} className="input-field">
            <option value="admin">Admin</option>
            <option value="developer">Developer</option>
            <option value="viewer">Viewer</option>
          </select>
        </div>
        <button type="submit" disabled={addMutation.isPending || !userId} className="btn-primary whitespace-nowrap">
          {addMutation.isPending ? 'Adding...' : 'Add'}
        </button>
      </form>
      {addMutation.isError && (
        <p className="text-status-failed text-xs mt-2">{(addMutation.error as Error).message}</p>
      )}
        </>
      )}
    </div>
  )
}

function APIKeysSection() {
  const queryClient = useQueryClient()
  const [showCreate, setShowCreate] = useState(false)
  const [createdToken, setCreatedToken] = useState<string | null>(null)
  const [copied, setCopied] = useState(false)

  const { data: tokens, isLoading } = useQuery({
    queryKey: ['apiTokens'],
    queryFn: () => api.listTokens(),
  })

  const revokeMutation = useMutation({
    mutationFn: (id: string) => api.revokeToken(id),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['apiTokens'] }),
  })

  const copyToken = () => {
    if (createdToken) {
      navigator.clipboard.writeText(createdToken)
      setCopied(true)
      setTimeout(() => setCopied(false), 2000)
    }
  }

  return (
    <section className="card p-6">
      <div className="flex items-center justify-between mb-5">
        <div>
          <h3 className="section-title">API Keys</h3>
          <p className="text-xs text-text-tertiary mt-1">Create keys to trigger deployments via CI/CD or scripts</p>
        </div>
        <button onClick={() => { setShowCreate(!showCreate); setCreatedToken(null) }} className="btn-ghost text-xs">
          <span className="flex items-center gap-1.5">
            <svg className="w-3.5 h-3.5" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
              <path strokeLinecap="round" strokeLinejoin="round" d="M12 4v16m8-8H4" />
            </svg>
            Create Key
          </span>
        </button>
      </div>

      {createdToken && (
        <div className="bg-status-running/10 border border-status-running/20 rounded-lg p-4 mb-4">
          <p className="text-xs font-semibold text-status-running mb-2">API Key Created — copy it now, it won't be shown again</p>
          <div className="flex items-center gap-2">
            <code className="flex-1 text-xs font-mono bg-surface-3 text-text-primary px-3 py-2 rounded break-all select-all">{createdToken}</code>
            <button onClick={copyToken} className="btn-ghost text-xs shrink-0">
              {copied ? 'Copied!' : 'Copy'}
            </button>
          </div>
        </div>
      )}

      {showCreate && <CreateAPIKeyForm onClose={() => setShowCreate(false)} onCreated={(token) => { setCreatedToken(token); setShowCreate(false) }} />}

      {isLoading && <Spinner />}

      {!isLoading && (!tokens?.items || tokens.items.length === 0) && (
        <p className="text-sm text-text-tertiary">No API keys</p>
      )}

      <div className="space-y-2">
        {tokens?.items?.map((token: any) => (
          <div key={token.id} className="card-hover flex items-center justify-between px-5 py-4 group">
            <div className="flex items-center gap-4">
              <div className="w-9 h-9 rounded-lg bg-surface-3 flex items-center justify-center">
                <svg className="w-4 h-4 text-text-tertiary" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={1.8}>
                  <path strokeLinecap="round" strokeLinejoin="round" d="M15 7a2 2 0 012 2m4 0a6 6 0 01-7.743 5.743L11 17H9v2H7v2H4a1 1 0 01-1-1v-2.586a1 1 0 01.293-.707l5.964-5.964A6 6 0 1121 9z" />
                </svg>
              </div>
              <div>
                <p className="text-sm font-medium text-text-primary">{token.name}</p>
                <div className="flex items-center gap-3 mt-1">
                  <div className="flex gap-1">
                    {(token.scopes || []).map((s: string) => (
                      <span key={s} className="text-[10px] font-mono bg-surface-4 text-text-primary px-1.5 py-0.5 rounded">{s}</span>
                    ))}
                  </div>
                  {token.lastUsedAt && (
                    <span className="text-[11px] text-text-tertiary">
                      Last used {new Date(token.lastUsedAt).toLocaleDateString()}
                    </span>
                  )}
                  {token.expiresAt && (
                    <span className={`text-[11px] ${new Date(token.expiresAt) < new Date() ? 'text-status-failed' : 'text-text-tertiary'}`}>
                      {new Date(token.expiresAt) < new Date() ? 'Expired' : `Expires ${new Date(token.expiresAt).toLocaleDateString()}`}
                    </span>
                  )}
                </div>
              </div>
            </div>
            <button
              onClick={() => {
                if (confirm(`Revoke API key "${token.name}"?`))
                  revokeMutation.mutate(token.id)
              }}
              className="text-xs text-text-tertiary hover:text-status-failed transition-colors opacity-0 group-hover:opacity-100"
            >
              Revoke
            </button>
          </div>
        ))}
      </div>
    </section>
  )
}

// What is running, whether something newer exists, and the button that applies it.
// Runs that add something rather than change the version say so in their job's name.
function installedPart(run: { jobName: string }) {
  if (run.jobName.startsWith('vesta-cert-manager-')) return 'cert-manager'
  if (run.jobName.startsWith('vesta-cpanel-webhook-')) return 'cPanel DNS webhook'
  return ''
}

function describeRun(run: { jobName: string; toVersion: string }) {
  const part = installedPart(run)
  return part ? `Installing ${part}` : `Upgrading to ${run.toVersion}`
}

function SystemVersionSection() {
  const queryClient = useQueryClient()
  const [confirming, setConfirming] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')

  const { data: sys } = useQuery({ queryKey: ['systemVersion'], queryFn: () => api.getSystemVersion() })
  const { data: status } = useQuery({ queryKey: ['updateStatus'], queryFn: () => api.getUpdateStatus() })
  const { data: progress } = useQuery({
    queryKey: ['updateProgress'],
    queryFn: () => api.getUpdateProgress(),
    // While an upgrade runs the API is replaced underneath us, so poll rather than wait
    // on a response that will never arrive.
    refetchInterval: (q) => (q.state.data?.current?.status === 'running' ? 5000 : false),
    retry: true,
  })
  const { data: mfa } = useQuery({ queryKey: ['mfaStatus'], queryFn: () => api.mfaStatus() })

  const check = useMutation({
    mutationFn: () => api.checkForUpdates(),
    onSuccess: () => { setError(''); queryClient.invalidateQueries({ queryKey: ['updateStatus'] }) },
    onError: (e: Error) => setError(e.message),
  })

  const toggleChecks = useMutation({
    mutationFn: (enabled: boolean) => api.setUpdateSettings(enabled),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['updateStatus'] }),
    onError: (e: Error) => setError(e.message),
  })

  const start = useMutation({
    mutationFn: (grantId: string) => api.triggerUpdate(status!.latest, grantId),
    onSuccess: (res) => {
      setConfirming(false)
      setError('')
      setNotice(res.note)
      queryClient.invalidateQueries({ queryKey: ['updateProgress'] })
    },
    onError: (e: Error) => { setConfirming(false); setError(e.message) },
  })

  const running = progress?.current?.status === 'running'

  return (
    <section className="card p-6 space-y-5">
      <div>
        <h3 className="section-title">Version</h3>
        <p className="text-xs text-text-tertiary mt-1">
          What this installation is running, read from the deployments rather than from the chart.
        </p>
      </div>

      <div className="space-y-1">
        {sys?.components?.map((c) => (
          <div key={c.component} className="flex items-center justify-between px-3 py-2 bg-surface-1 border border-border rounded-lg">
            <span className="text-xs text-text-secondary capitalize">{c.component}</span>
            <span className="flex items-center gap-3">
              <span className="text-xs font-mono text-text-primary">{c.tag}</span>
              <span className={`w-1.5 h-1.5 rounded-full ${c.ready ? 'bg-status-running' : 'bg-status-failed'}`}
                    title={c.ready ? 'ready' : 'not ready'} />
            </span>
          </div>
        ))}
      </div>

      <div className="pt-4 border-t border-border space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <p className="text-sm text-text-primary">
              {running ? `${describeRun(progress!.current!)}…`
                : status?.updateAvailable ? `Version ${status.latest} is available`
                : 'Up to date'}
            </p>
            <p className="text-[11px] text-text-tertiary mt-0.5">
              {status?.checkedAt ? `Last checked ${new Date(status.checkedAt).toLocaleString()}` : 'Never checked'}
              {!status?.isRelease && ' · development build, updates are not offered'}
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-2 sm:gap-3">
            <button onClick={() => check.mutate()} disabled={check.isPending || !status?.checkEnabled}
                    className="text-xs text-text-primary hover:underline underline-offset-4 font-mono disabled:opacity-40">
              {check.isPending ? 'Checking...' : 'Check now'}
            </button>
            {status?.updateAvailable && !running && (
              <button onClick={() => { setError(''); setNotice(''); setConfirming(true) }} className="btn-primary text-xs">
                Update to {status.latest}
              </button>
            )}
          </div>
        </div>

        {running && !installedPart(progress!.current!) && (
          <p className="text-[11px] text-text-tertiary">
            The API restarts partway through, so this page may briefly fail to load. It will reconnect on its own.
          </p>
        )}

        {confirming && (
          <ReauthPrompt
            action={`Upgrading Vesta from ${status?.current} to ${status?.latest}. All three components restart, and the API will drop this connection partway through.`}
            hasPasskey={(mfa?.methods ?? []).includes('webauthn')}
            onConfirmed={(grantId) => start.mutate(grantId)}
            onCancel={() => setConfirming(false)}
          />
        )}

        <label className="flex items-center gap-2 text-xs text-text-tertiary cursor-pointer">
          <input
            type="checkbox"
            checked={status?.checkEnabled ?? true}
            onChange={(e) => toggleChecks.mutate(e.target.checked)}
          />
          Check for new releases automatically (turn off for an air-gapped cluster)
        </label>
      </div>

      {progress?.history && progress.history.length > 0 && (
        <div className="pt-4 border-t border-border">
          <p className="label mb-2">Recent upgrades</p>
          <div className="space-y-1">
            {progress.history.slice(0, 5).map((h) => (
              <div key={h.id} className="flex items-center justify-between text-[11px] font-mono">
                <span className="text-text-tertiary">
                  {installedPart(h) || `${h.fromVersion || '?'} → ${h.toVersion}`}
                </span>
                <span className={
                  h.status === 'succeeded' ? 'text-status-running'
                  : h.status === 'failed' ? 'text-status-failed'
                  : 'text-text-tertiary'
                }>
                  {h.status}
                </span>
              </div>
            ))}
          </div>
        </div>
      )}

      {notice && <p className="text-xs text-text-primary">{notice}</p>}
      {error && <p className="text-xs text-status-failed">{error}</p>}
    </section>
  )
}

// Instance-wide rule for who must carry a second factor.
function MFAPolicySection() {
  const queryClient = useQueryClient()
  const [error, setError] = useState('')

  const { data, isLoading } = useQuery({
    queryKey: ['mfaPolicy'],
    queryFn: () => api.getMFAPolicy(),
  })

  const update = useMutation({
    mutationFn: (requireAdmin: boolean) => api.updateMFAPolicy(requireAdmin),
    onSuccess: () => {
      setError('')
      queryClient.invalidateQueries({ queryKey: ['mfaPolicy'] })
      queryClient.invalidateQueries({ queryKey: ['mfaStatus'] })
    },
    onError: (e: Error) => setError(e.message),
  })

  if (isLoading) return <section className="card p-6"><Spinner /></section>

  const enabled = data?.requireAdmin ?? false

  return (
    <section className="card p-6">
      <div className="mb-5">
        <h3 className="section-title">Two-Factor Policy</h3>
        <p className="text-xs text-text-tertiary mt-1">Who must hold a second factor to sign in.</p>
      </div>

      <label className="flex items-start gap-3 cursor-pointer">
        <input
          type="checkbox"
          checked={enabled}
          disabled={update.isPending}
          onChange={(e) => update.mutate(e.target.checked)}
          className="mt-0.5"
        />
        <span>
          <span className="block text-sm text-text-primary">Require two-factor authentication for admins</span>
          <span className="block text-[11px] text-text-tertiary mt-0.5">
            Admins without a factor are asked to enrol at their next sign-in rather than being locked out, and
            cannot remove their last one.
          </span>
        </span>
      </label>

      {enabled && (
        <p className="text-[11px] text-text-tertiary mt-3 pt-3 border-t border-border">
          Make sure you can enrol before relying on this: passkeys need HTTPS, and authenticator apps need this
          instance to have an encryption key configured.
        </p>
      )}

      {error && <p className="text-status-failed text-xs mt-3">{error}</p>}
    </section>
  )
}

// Manage this account's second factors.
function TwoFactorSection() {
  const queryClient = useQueryClient()
  const [adding, setAdding] = useState(false)
  const [newCodes, setNewCodes] = useState<string[] | null>(null)
  const [error, setError] = useState('')

  // The action waiting on a confirmation. Held rather than executed so the grant, which
  // is single-use, is spent on exactly the change the user approved.
  const [pending, setPending] = useState<
    { kind: 'removeTotp' } | { kind: 'removePasskey'; id: string; name: string } | { kind: 'regenerate' } | { kind: 'add' } | null
  >(null)

  // Grant held for an enrollment in progress. Adding a factor to an account that already
  // has one needs the same proof as removing one, or an attacker on a stolen session
  // simply registers their own alongside the victim's and keeps access.
  const [addGrant, setAddGrant] = useState<string | null>(null)

  const { data: status, isLoading } = useQuery({
    queryKey: ['mfaStatus'],
    queryFn: () => api.mfaStatus(),
  })

  const refresh = () => queryClient.invalidateQueries({ queryKey: ['mfaStatus'] })

  const run = useMutation({
    mutationFn: async (grantId: string) => {
      if (!pending) return
      if (pending.kind === 'add') { setAddGrant(grantId); setAdding(true); return }
      if (pending.kind === 'removeTotp') return api.totpDisable(grantId)
      if (pending.kind === 'removePasskey') return api.deletePasskey(pending.id, grantId)
      const res = await api.regenerateBackupCodes(grantId)
      setNewCodes(res.backupCodes)
    },
    onSuccess: () => { setError(''); setPending(null); refresh() },
    onError: (e: Error) => { setError(e.message); setPending(null) },
  })

  const describePending = () => {
    if (pending?.kind === 'add') return 'Adding another second factor to your account.'
    if (pending?.kind === 'removeTotp') return 'Removing your authenticator app.'
    if (pending?.kind === 'removePasskey') return `Removing the passkey "${pending.name}".`
    return 'Generating new recovery codes. Your existing codes will stop working.'
  }

  // The first factor needs no proof -- there is nothing to prove possession of yet.
  const startAdding = () => {
    setNewCodes(null); setError('')
    if ((status?.enrollments.length ?? 0) === 0) {
      setAddGrant(null)
      setAdding(true)
      return
    }
    setPending({ kind: 'add' })
  }

  if (isLoading) return <section className="card p-6"><Spinner /></section>

  const enrollments = status?.enrollments ?? []

  return (
    <section className="card p-6">
      <div className="flex items-start justify-between mb-5">
        <div>
          <h3 className="section-title">Two-Factor Authentication</h3>
          <p className="text-xs text-text-tertiary mt-1">
            {status?.required
              ? 'Required for your role. You must keep at least one factor.'
              : 'A second factor after your password. Strongly recommended.'}
          </p>
        </div>
        {!adding && !pending && (
          <button onClick={startAdding} className="btn-ghost text-xs">Add factor</button>
        )}
      </div>

      {newCodes && <div className="mb-5"><BackupCodes codes={newCodes} onDone={() => setNewCodes(null)} /></div>}

      {pending && (
        <div className="mb-5">
          <ReauthPrompt
            action={describePending()}
            hasPasskey={(status?.methods ?? []).includes('webauthn')}
            onConfirmed={(grantId) => run.mutate(grantId)}
            onCancel={() => setPending(null)}
          />
        </div>
      )}

      {adding && (
        <div className="mb-5 bg-surface-1 border border-border rounded-lg p-4">
          <MFAEnrollment
            totpAvailable={status?.totpAvailable ?? false}
            reauthGrant={addGrant ?? undefined}
            onEnrolled={() => { setAdding(false); setAddGrant(null); refresh() }}
            onCancel={() => { setAdding(false); setAddGrant(null) }}
            onReauthRequired={() => {
              // A grant is single-use, so a cancelled passkey prompt burns it. Collect
              // another rather than leaving the user with an error they cannot clear.
              setAdding(false)
              setAddGrant(null)
              setError('That confirmation was already used. Please confirm again.')
              setPending({ kind: 'add' })
            }}
          />
        </div>
      )}

      {enrollments.length === 0 && !adding && (
        <p className="text-xs text-text-tertiary">No second factor is enrolled on this account.</p>
      )}

      <div className="space-y-2">
        {enrollments.map((e) => (
          <div key={e.id || e.method} className="flex items-center justify-between px-3 py-2.5 bg-surface-1 border border-border rounded-lg group">
            <div className="min-w-0">
              <p className="text-sm text-text-primary">{e.name || (e.method === 'totp' ? 'Authenticator app' : 'Passkey')}</p>
              <p className="text-[11px] text-text-tertiary mt-0.5">
                {e.method === 'totp' ? 'Authenticator app' : 'Passkey'}
                {e.lastUsedAt ? ` · last used ${new Date(e.lastUsedAt).toLocaleDateString()}` : ' · never used'}
              </p>
            </div>
            <button
              onClick={() => {
                setError('')
                setAdding(false)
                if (e.method === 'totp') setPending({ kind: 'removeTotp' })
                else if (e.id) setPending({ kind: 'removePasskey', id: e.id, name: e.name || 'Passkey' })
              }}
              className="text-xs text-text-tertiary hover:text-status-failed transition-colors opacity-0 group-hover:opacity-100"
            >
              Remove
            </button>
          </div>
        ))}
      </div>

      {enrollments.length > 0 && (
        <div className="flex items-center justify-between mt-4 pt-4 border-t border-border">
          <p className="text-xs text-text-tertiary">
            {status?.backupCodesLeft ?? 0} recovery code{(status?.backupCodesLeft ?? 0) !== 1 ? 's' : ''} remaining
          </p>
          <button
            onClick={() => { setError(''); setAdding(false); setPending({ kind: 'regenerate' }) }}
            disabled={run.isPending}
            className="text-xs text-text-primary hover:underline underline-offset-4 font-mono"
          >
            {run.isPending ? 'Working...' : 'Regenerate codes'}
          </button>
        </div>
      )}

      {error && <p className="text-status-failed text-xs mt-3">{error}</p>}
    </section>
  )
}

// The public half of this instance's transfer keypair. Operators hand it to whoever is
// exporting a project to them; bundles sealed with it can only be opened here.
function InstanceIdentitySection() {
  const [copied, setCopied] = useState(false)

  const { data, isLoading, isError, error } = useQuery({
    queryKey: ['instanceIdentity'],
    queryFn: () => api.getInstanceIdentity(),
    staleTime: Infinity,
  })

  const copyKey = () => {
    if (!data) return
    navigator.clipboard.writeText(data.publicKey)
    setCopied(true)
    setTimeout(() => setCopied(false), 2000)
  }

  return (
    <section className="card p-6">
      <div className="mb-5">
        <h3 className="section-title">Instance Identity</h3>
        <p className="text-xs text-text-tertiary mt-1">
          Send this key to anyone exporting a project to this instance. Only this instance can open a bundle sealed
          with it.
        </p>
      </div>

      {isLoading && <Spinner />}
      {isError && <p className="text-status-failed text-xs">{(error as Error).message}</p>}

      {data && (
        <div className="space-y-3">
          <div>
            <label className="label">Public Key</label>
            <div className="flex items-start gap-3">
              <code className="flex-1 text-xs font-mono text-text-secondary bg-surface-1 border border-border rounded-lg px-3 py-2.5 break-all select-all">
                {data.publicKey}
              </code>
              <button onClick={copyKey} className="btn-outline text-xs whitespace-nowrap">
                {copied ? 'Copied' : 'Copy'}
              </button>
            </div>
          </div>
          <div>
            <label className="label">Fingerprint</label>
            <p className="text-xs font-mono text-text-primary tracking-wider">{data.fingerprint}</p>
            <p className="text-[11px] text-text-tertiary mt-1">
              Read this aloud to confirm the key arrived intact before a bundle is sealed with it.
            </p>
          </div>
        </div>
      )}
    </section>
  )
}

function CreateAPIKeyForm({ onClose, onCreated }: { onClose: () => void; onCreated: (token: string) => void }) {
  const queryClient = useQueryClient()
  const [name, setName] = useState('')
  const [scopes, setScopes] = useState<string[]>(['deploy', 'read'])
  const [expiresIn, setExpiresIn] = useState('2160h') // 90 days

  const allScopes = ['deploy', 'read', 'write', 'admin']

  const toggleScope = (scope: string) => {
    setScopes((prev) =>
      prev.includes(scope) ? prev.filter((s) => s !== scope) : [...prev, scope]
    )
  }

  const mutation = useMutation({
    mutationFn: () => api.createToken({ name, scopes, expiresIn: expiresIn || undefined }),
    onSuccess: (data) => {
      queryClient.invalidateQueries({ queryKey: ['apiTokens'] })
      onCreated(data.token)
    },
  })

  return (
    <form
      onSubmit={(e) => { e.preventDefault(); mutation.mutate() }}
      className="bg-surface-1 border border-border rounded-lg p-4 space-y-4 mb-4"
    >
      <div>
        <label className="label">Name</label>
        <input value={name} onChange={(e) => setName(e.target.value)} className="input-field" required placeholder="ci-deploy-key" />
      </div>
      <div>
        <label className="label">Scopes</label>
        <div className="flex gap-2 mt-1">
          {allScopes.map((scope) => (
            <button
              key={scope}
              type="button"
              onClick={() => toggleScope(scope)}
              className={`text-xs font-mono px-3 py-1.5 rounded-lg border transition-colors ${
 scopes.includes(scope)
 ? 'bg-surface-4 border-border-hover text-text-primary'
 : 'bg-surface-3 border-border text-text-tertiary hover:text-text-secondary'
 }`}
            >
              {scope}
            </button>
          ))}
        </div>
        <p className="text-[11px] text-text-tertiary mt-2">
          <strong>deploy</strong> — trigger deployments, restarts, rollbacks &nbsp;
          <strong>read</strong> — read apps, projects &nbsp;
          <strong>write</strong> — create/update resources &nbsp;
          <strong>admin</strong> — full access
        </p>
      </div>
      <div>
        <label className="label">Expires In</label>
        <select value={expiresIn} onChange={(e) => setExpiresIn(e.target.value)} className="input-field w-48">
          <option value="720h">30 days</option>
          <option value="2160h">90 days</option>
          <option value="8760h">1 year</option>
          <option value="">Never</option>
        </select>
      </div>
      <div className="flex gap-3">
        <button type="submit" disabled={mutation.isPending || scopes.length === 0} className="btn-primary">
          {mutation.isPending ? 'Creating...' : 'Create API Key'}
        </button>
        <button type="button" onClick={onClose} className="btn-ghost">Cancel</button>
      </div>
      {mutation.isError && (
        <p className="text-status-failed text-xs">{(mutation.error as Error).message}</p>
      )}
    </form>
  )
}

function UserManagementSection() {
  const queryClient = useQueryClient()
  const { data: users, isLoading } = useQuery({
    queryKey: ['users'],
    queryFn: () => api.listUsers(),
  })
  const [showRegister, setShowRegister] = useState(false)

  // Whose factors are being cleared, held until the admin confirms their own identity.
  const [resetting, setResetting] = useState<{ id: string; name: string } | null>(null)
  const [notice, setNotice] = useState('')
  const [error, setError] = useState('')

  const currentUsername = useCurrentUsername()
  const { data: ownStatus } = useQuery({
    queryKey: ['mfaStatus'],
    queryFn: () => api.mfaStatus(),
  })

  const reset = useMutation({
    mutationFn: (grantId: string) => api.resetUserMFA(resetting!.id, grantId),
    onSuccess: (res) => {
      setError('')
      setNotice(
        `Two-factor authentication cleared for ${res.user}.` +
        (res.mustReenroll ? ' They will be asked to enrol again at their next sign-in.' : '')
      )
      setResetting(null)
      queryClient.invalidateQueries({ queryKey: ['users'] })
    },
    onError: (e: Error) => { setError(e.message); setResetting(null) },
  })

  return (
    <section className="card p-6">
      <div className="flex items-center justify-between mb-5">
        <h3 className="section-title">Users</h3>
        <button onClick={() => setShowRegister(!showRegister)} className="btn-ghost text-xs">
          <span className="flex items-center gap-1.5">
            <svg className="w-3.5 h-3.5" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
              <path strokeLinecap="round" strokeLinejoin="round" d="M12 4v16m8-8H4" />
            </svg>
            Add User
          </span>
        </button>
      </div>

      {showRegister && <RegisterUserForm onClose={() => { setShowRegister(false); queryClient.invalidateQueries({ queryKey: ['users'] }) }} />}

      {notice && <p className="text-xs text-text-primary mb-4">{notice}</p>}
      {error && <p className="text-xs text-status-failed mb-4">{error}</p>}

      {resetting && (
        <div className="mb-5">
          <ReauthPrompt
            action={`Clearing every second factor for ${resetting.name}. They will sign in with their password alone until they enrol again.`}
            hasPasskey={(ownStatus?.methods ?? []).includes('webauthn')}
            onConfirmed={(grantId) => reset.mutate(grantId)}
            onCancel={() => setResetting(null)}
          />
        </div>
      )}

      {isLoading && <Spinner />}

      {!isLoading && (!users?.items || users.items.length === 0) && (
        <p className="text-sm text-text-tertiary">No users</p>
      )}

      <div className="space-y-2">
        {users?.items?.map((user: any) => (
          <div key={user.id} className="card-hover flex items-center justify-between px-5 py-4">
            <div className="flex items-center gap-4">
              <div className="w-9 h-9 rounded-lg bg-surface-3 flex items-center justify-center">
                <span className="text-sm font-semibold text-text-tertiary">{(user.username || '?')[0]}</span>
              </div>
              <div>
                <p className="text-sm font-medium text-text-primary">{user.displayName || user.username}</p>
                <p className="text-xs text-text-tertiary mt-0.5">{user.email}</p>
              </div>
            </div>
            <div className="flex items-center gap-3">
              {/* Self-reset is refused by the API: an admin clearing their own factors
                  here would bypass the anti-lockout rule their own settings enforce. */}
              {user.username !== currentUsername && (
                <button
                  onClick={() => {
                    setNotice(''); setError('')
                    setResetting({ id: user.id, name: user.displayName || user.username })
                  }}
                  className="text-xs text-text-tertiary hover:text-status-failed transition-colors"
                  title="Clear this user's two-factor authentication"
                >
                  Reset 2FA
                </button>
              )}
              <span className={`text-[11px] font-mono px-2 py-0.5 rounded ${
 user.role === 'admin' ? 'bg-surface-4 text-text-primary' :
 user.role === 'viewer' ? 'bg-surface-3 text-text-tertiary' :
 'bg-status-running/10 text-status-running'
 }`}>
                {user.role}
              </span>
            </div>
          </div>
        ))}
      </div>
    </section>
  )
}

function RegisterUserForm({ onClose }: { onClose: () => void }) {
  const queryClient = useQueryClient()
  const [username, setUsername] = useState('')
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [role, setRole] = useState('developer')

  const mutation = useMutation({
    mutationFn: () => api.register({ username, email, password, role } as any),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['users'] })
      onClose()
    },
  })

  return (
    <form
      onSubmit={(e) => { e.preventDefault(); mutation.mutate() }}
      className="bg-surface-1 border border-border rounded-lg p-4 space-y-4 mb-4"
    >
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <div>
          <label className="label">Username</label>
          <input value={username} onChange={(e) => setUsername(e.target.value)} className="input-field" required placeholder="jdoe" />
        </div>
        <div>
          <label className="label">Email</label>
          <input type="email" value={email} onChange={(e) => setEmail(e.target.value)} className="input-field" required placeholder="jdoe@example.com" />
        </div>
      </div>
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <div>
          <label className="label">Password</label>
          <input type="password" value={password} onChange={(e) => setPassword(e.target.value)} className="input-field" required minLength={8} />
        </div>
        <div>
          <label className="label">Role</label>
          <select value={role} onChange={(e) => setRole(e.target.value)} className="input-field">
            <option value="admin">Admin</option>
            <option value="developer">Developer</option>
            <option value="viewer">Viewer</option>
          </select>
        </div>
      </div>
      <div className="flex gap-3">
        <button type="submit" disabled={mutation.isPending} className="btn-primary">
          {mutation.isPending ? 'Creating...' : 'Create User'}
        </button>
        <button type="button" onClick={onClose} className="btn-ghost">Cancel</button>
      </div>
      {mutation.isError && (
        <p className="text-status-failed text-xs">{(mutation.error as Error).message}</p>
      )}
    </form>
  )
}

function RolesSection() {
  const queryClient = useQueryClient()
  const [confirming, setConfirming] = useState(false)

  const { data, isLoading } = useQuery({
    queryKey: ['rbac-settings'],
    queryFn: () => api.getRBACSettings(),
  })

  const setEnforcement = useMutation({
    mutationFn: (enforced: boolean) => api.setRBACEnforcement(enforced),
    onSuccess: () => {
      setConfirming(false)
      queryClient.invalidateQueries({ queryKey: ['rbac-settings'] })
      queryClient.invalidateQueries({ queryKey: ['my-permissions'] })
    },
  })

  const enforced = data?.enforced ?? false
  const wouldLose = data?.wouldLoseAllAccess ?? []

  // The matrix, stated once and matching api/internal/rbac exactly. Secrets sit above
  // deploy because exec and pod file access grant the same thing by another route.
  const matrix: { role: string; scope: string; can: string[]; cannot: string[] }[] = [
    {
      role: 'Admin', scope: 'Global',
      can: ['Everything, in every project'],
      cannot: [],
    },
    {
      role: 'Owner', scope: 'Project or environment',
      can: ['Add and remove members', 'Change configuration', 'Read and write secrets', 'Deploy', 'View'],
      cannot: ['Change instance settings'],
    },
    {
      role: 'Maintainer', scope: 'Project or environment',
      can: ['Change configuration', 'Read and write secrets', 'Shell into pods', 'Deploy', 'View'],
      cannot: ['Add or remove members'],
    },
    {
      role: 'Deployer', scope: 'Project or environment',
      can: ['Deploy, roll back, restart, scale', 'Trigger builds', 'View'],
      cannot: ['Read secrets', 'Shell into pods', 'Change configuration'],
    },
    {
      role: 'Viewer', scope: 'Project or environment',
      can: ['View apps, logs and metrics'],
      cannot: ['Deploy', 'Read secrets', 'Change anything'],
    },
  ]

  return (
    <div className="space-y-8">
      <section className="card p-6">
        <h3 className="section-title mb-1">Project Access</h3>
        <p className="text-xs text-text-tertiary mb-5">
          Roles are granted per project, and optionally narrowed per environment — so somebody
          can deploy to staging without being able to touch production.
        </p>

        <div className="rounded-lg border border-border bg-surface-1 p-4">
          <div className="flex items-start justify-between gap-4">
            <div>
              <p className="text-sm text-text-primary">
                {enforced ? 'Memberships are enforced' : 'Memberships are recorded but not enforced'}
              </p>
              <p className="text-xs text-text-tertiary mt-1 max-w-2xl">
                {enforced
                  ? 'Access to a project requires membership of it. A global role alone grants nothing outside the projects it has been added to.'
                  : 'Access still follows the old global roles, so a developer can reach every project. Memberships you set now take effect when you switch this on.'}
              </p>
            </div>

            {!isLoading && (
              enforced ? (
                <button
                  onClick={() => setEnforcement.mutate(false)}
                  disabled={setEnforcement.isPending}
                  className="btn-ghost text-xs whitespace-nowrap"
                >
                  Stop enforcing
                </button>
              ) : (
                <button
                  onClick={() => setConfirming(true)}
                  disabled={setEnforcement.isPending || confirming}
                  className="btn-primary text-xs whitespace-nowrap"
                >
                  Enforce memberships
                </button>
              )
            )}
          </div>

          {confirming && (
            <div className="mt-4 pt-4 border-t border-border space-y-3">
              {wouldLose.length > 0 ? (
                <>
                  <p className="text-xs text-status-degraded">
                    {wouldLose.length} {wouldLose.length === 1 ? 'user holds' : 'users hold'} no
                    project membership. Once enforced they will not be able to reach any project.
                  </p>
                  <ul className="text-[11px] text-text-tertiary font-mono space-y-0.5 max-h-40 overflow-y-auto">
                    {wouldLose.map(u => (
                      <li key={u.userId}>{u.username} ({u.globalRole})</li>
                    ))}
                  </ul>
                  <p className="text-[11px] text-text-tertiary">
                    Add them to the projects they work on first, then come back. You can switch
                    this off again at any time.
                  </p>
                </>
              ) : (
                <p className="text-xs text-text-tertiary">
                  Every non-admin user already holds at least one membership, so nobody loses access.
                </p>
              )}

              <div className="flex gap-3">
                <button
                  onClick={() => setEnforcement.mutate(true)}
                  disabled={setEnforcement.isPending}
                  className="btn-primary text-xs"
                >
                  {setEnforcement.isPending ? 'Applying…' : 'Enforce anyway'}
                </button>
                <button onClick={() => setConfirming(false)} className="btn-ghost text-xs">Cancel</button>
              </div>
            </div>
          )}

          {setEnforcement.isError && (
            <p className="text-xs text-status-failed mt-3">{(setEnforcement.error as Error).message}</p>
          )}
        </div>
      </section>

      <section className="card p-6">
        <h3 className="section-title mb-1">What each role can do</h3>
        <p className="text-xs text-text-tertiary mb-5">
          Each role includes everything below it.
        </p>

        <div className="space-y-3">
          {matrix.map(r => (
            <div key={r.role} className="rounded-lg border border-border bg-surface-1 p-4">
              <div className="flex items-center gap-2 mb-2">
                <span className="text-sm font-medium text-text-primary">{r.role}</span>
                <span className="chip">{r.scope}</span>
              </div>
              <div className="grid md:grid-cols-2 gap-x-6 gap-y-1">
                <ul className="space-y-0.5">
                  {r.can.map(p => (
                    <li key={p} className="text-[11px] text-text-secondary">+ {p}</li>
                  ))}
                </ul>
                <ul className="space-y-0.5">
                  {r.cannot.map(p => (
                    <li key={p} className="text-[11px] text-text-quaternary">− {p}</li>
                  ))}
                </ul>
              </div>
            </div>
          ))}
        </div>
      </section>
    </div>
  )
}

const AUDIT_ACTIONS: Record<string, { label: string; color: string }> = {
  deploy: { label: 'Deploy', color: 'bg-status-running/10 text-status-running' },
  redeploy: { label: 'Redeploy', color: 'bg-status-running/10 text-status-running' },
  rollback: { label: 'Rollback', color: 'bg-status-pending/10 text-status-pending' },
  restart: { label: 'Restart', color: 'bg-surface-4 text-text-primary' },
  scale: { label: 'Scale', color: 'bg-surface-4 text-text-primary' },
  create_app: { label: 'Create App', color: 'bg-status-running/10 text-status-running' },
  update_app: { label: 'Update App', color: 'bg-surface-4 text-text-primary' },
  delete_app: { label: 'Delete App', color: 'bg-status-failed/10 text-status-failed' },
  clone_app: { label: 'Clone App', color: 'bg-surface-4 text-text-primary' },
  create_project: { label: 'Create Project', color: 'bg-status-running/10 text-status-running' },
  update_project: { label: 'Update Project', color: 'bg-surface-4 text-text-primary' },
  delete_project: { label: 'Delete Project', color: 'bg-status-failed/10 text-status-failed' },
  create_env: { label: 'Create Env', color: 'bg-status-running/10 text-status-running' },
  delete_env: { label: 'Delete Env', color: 'bg-status-failed/10 text-status-failed' },
  change_database: { label: 'Change Database', color: 'bg-status-pending/10 text-status-pending' },
  clone_env: { label: 'Clone Env', color: 'bg-surface-4 text-text-primary' },
  create_secret: { label: 'Create Secret', color: 'bg-status-running/10 text-status-running' },
  delete_secret: { label: 'Delete Secret', color: 'bg-status-failed/10 text-status-failed' },
}

function AuditLogSection() {
  const [actionFilter, setActionFilter] = useState('')
  const [page, setPage] = useState(0)
  const limit = 25

  const { data, isLoading } = useQuery({
    queryKey: ['auditLogs', actionFilter, page],
    queryFn: () => api.listAuditLogs({
      action: actionFilter || undefined,
      limit,
      offset: page * limit,
    }),
  })

  if (isLoading) return <Spinner />

  const entries = data?.items || []
  const total = data?.total || 0

  return (
    <section>
      <div className="flex items-center justify-between mb-4">
        <h3 className="section-title">Audit Log</h3>
        <div className="flex items-center gap-2">
          <select
            value={actionFilter}
            onChange={(e) => { setActionFilter(e.target.value); setPage(0) }}
            className="input-field text-xs"
          >
            <option value="">All actions</option>
            {Object.entries(AUDIT_ACTIONS).map(([key, { label }]) => (
              <option key={key} value={key}>{label}</option>
            ))}
          </select>
          <span className="text-[11px] text-text-tertiary">{total} entries</span>
        </div>
      </div>

      {entries.length === 0 ? (
        <p className="text-sm text-text-tertiary">No audit log entries found</p>
      ) : (
        <div className="border border-border rounded-lg overflow-x-auto">
          <table className="w-full text-xs">
            <thead>
              <tr className="bg-surface-1 border-b border-border">
                <th className="text-left px-4 py-2.5 text-text-tertiary font-mono font-normal">Time</th>
                <th className="text-left px-4 py-2.5 text-text-tertiary font-mono font-normal">User</th>
                <th className="text-left px-4 py-2.5 text-text-tertiary font-mono font-normal">Action</th>
                <th className="text-left px-4 py-2.5 text-text-tertiary font-mono font-normal">Resource</th>
                <th className="text-left px-4 py-2.5 text-text-tertiary font-mono font-normal">Project</th>
                <th className="text-left px-4 py-2.5 text-text-tertiary font-mono font-normal">Environment</th>
                <th className="text-left px-4 py-2.5 text-text-tertiary font-mono font-normal">Method</th>
              </tr>
            </thead>
            <tbody>
              {entries.map((entry: any) => {
                const actionInfo = AUDIT_ACTIONS[entry.action] || { label: entry.action, color: 'bg-surface-3 text-text-secondary' }
                return (
                  <tr key={entry.id} className="border-b border-border/50 hover:bg-surface-1/50 transition-colors">
                    <td className="px-4 py-2.5 text-text-secondary font-mono">{new Date(entry.createdAt).toLocaleString()}</td>
                    <td className="px-4 py-2.5 text-text-primary">{entry.username || entry.userId?.slice(0, 8) || '—'}</td>
                    <td className="px-4 py-2.5">
                      <span className={`text-[10px] font-mono px-2 py-0.5 rounded ${actionInfo.color}`}>
                        {actionInfo.label}
                      </span>
                    </td>
                    <td className="px-4 py-2.5 text-text-secondary font-mono">{entry.resourceName || '—'}</td>
                    <td className="px-4 py-2.5 text-text-secondary">{entry.projectId || '—'}</td>
                    <td className="px-4 py-2.5 text-text-secondary">{entry.environment || '—'}</td>
                    <td className="px-4 py-2.5">
                      <span className="text-[10px] font-mono text-text-tertiary">{entry.authMethod || '—'}</span>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}

      {total > limit && (
        <div className="flex items-center justify-between mt-3">
          <button
            onClick={() => setPage(Math.max(0, page - 1))}
            disabled={page === 0}
            className="btn-ghost text-xs disabled:opacity-30"
          >
            Previous
          </button>
          <span className="text-[11px] text-text-tertiary">
            {page * limit + 1}–{Math.min((page + 1) * limit, total)} of {total}
          </span>
          <button
            onClick={() => setPage(page + 1)}
            disabled={(page + 1) * limit >= total}
            className="btn-ghost text-xs disabled:opacity-30"
          >
            Next
          </button>
        </div>
      )}
    </section>
  )
}

const DELIVERY_STATUS_COLORS: Record<string, string> = {
  received: 'bg-status-pending/10 text-status-pending',
  processed: 'bg-status-running/10 text-status-running',
  failed: 'bg-status-failed/10 text-status-failed',
  ignored: 'bg-surface-3 text-text-tertiary',
}

function WebhookDeliveriesSection() {
  const [expandedId, setExpandedId] = useState<string | null>(null)
  const [page, setPage] = useState(0)
  const limit = 25

  const { data, isLoading } = useQuery({
    queryKey: ['webhookDeliveries', page],
    queryFn: () => api.listWebhookDeliveries({ limit, offset: page * limit }),
  })

  if (isLoading) return <Spinner />

  const entries = data?.items || []
  const total = data?.total || 0

  return (
    <section>
      <div className="flex items-center justify-between mb-4">
        <h3 className="section-title">Webhook Deliveries</h3>
        <span className="text-[11px] text-text-tertiary">{total} deliveries</span>
      </div>

      {entries.length === 0 ? (
        <p className="text-sm text-text-tertiary">No webhook deliveries recorded</p>
      ) : (
        <div className="space-y-2">
          {entries.map((d: any) => (
            <div key={d.id} className="border border-border rounded-lg overflow-hidden">
              <button
                onClick={() => setExpandedId(expandedId === d.id ? null : d.id)}
                className="w-full bg-surface-1 px-4 py-2.5 flex items-center justify-between hover:bg-surface-2 transition-colors"
              >
                <div className="flex items-center gap-3">
                  <span className="text-[12px] px-1.5 py-0.5 rounded bg-surface-3 text-text-secondary">{d.provider}</span>
                  <span className="text-xs font-mono text-text-primary">{d.eventType || '—'}</span>
                  <span className="text-xs text-text-secondary">{d.repository}</span>
                  {d.branch && <span className="text-[11px] font-mono text-text-primary">{d.branch}</span>}
                </div>
                <div className="flex items-center gap-3">
                  {d.appsTriggered?.length > 0 && (
                    <span className="text-[10px] text-text-tertiary">{d.appsTriggered.length} app{d.appsTriggered.length !== 1 ? 's' : ''}</span>
                  )}
                  <span className={`text-[10px] font-mono px-2 py-0.5 rounded ${DELIVERY_STATUS_COLORS[d.status] || 'bg-surface-3 text-text-tertiary'}`}>
                    {d.status}
                  </span>
                  <span className="text-[11px] text-text-tertiary">{d.durationMs}ms</span>
                  <span className="text-[11px] text-text-tertiary font-mono">{new Date(d.createdAt).toLocaleString()}</span>
                </div>
              </button>
              {expandedId === d.id && (
                <div className="px-4 py-3 border-t border-border space-y-2">
                  {d.commitSha && (
                    <div className="text-xs"><span className="text-text-tertiary">Commit:</span> <span className="font-mono text-text-secondary">{d.commitSha.slice(0, 12)}</span></div>
                  )}
                  {d.processingResult && (
                    <div className="text-xs"><span className="text-text-tertiary">Result:</span> <span className="text-text-secondary">{d.processingResult}</span></div>
                  )}
                  {d.appsTriggered?.length > 0 && (
                    <div className="text-xs"><span className="text-text-tertiary">Apps:</span> <span className="font-mono text-text-secondary">{d.appsTriggered.join(', ')}</span></div>
                  )}
                  {d.payload && (
                    <details className="text-xs">
                      <summary className="text-text-tertiary cursor-pointer hover:text-text-secondary">Payload</summary>
                      <pre className="mt-1 bg-black text-[#E5E5E5] text-[11px] p-3 rounded overflow-x-auto max-h-60 overflow-y-auto font-mono">
                        {JSON.stringify(d.payload, null, 2)}
                      </pre>
                    </details>
                  )}
                </div>
              )}
            </div>
          ))}
        </div>
      )}

      {total > limit && (
        <div className="flex items-center justify-between mt-3">
          <button onClick={() => setPage(Math.max(0, page - 1))} disabled={page === 0} className="btn-ghost text-xs disabled:opacity-30">Previous</button>
          <span className="text-[11px] text-text-tertiary">{page * limit + 1}–{Math.min((page + 1) * limit, total)} of {total}</span>
          <button onClick={() => setPage(page + 1)} disabled={(page + 1) * limit >= total} className="btn-ghost text-xs disabled:opacity-30">Next</button>
        </div>
      )}
    </section>
  )
}

function GitConnectionsSection() {
  const queryClient = useQueryClient()
  const [confirmId, setConfirmId] = useState<string | null>(null)
  const [adding, setAdding] = useState(false)

  const { data, isLoading, error } = useQuery({
    queryKey: ['git-connections'],
    queryFn: () => api.listGitConnections(),
  })

  const remove = useMutation({
    mutationFn: (id: string) => api.deleteGitConnection(id),
    onSuccess: () => {
      setConfirmId(null)
      queryClient.invalidateQueries({ queryKey: ['git-connections'] })
      queryClient.invalidateQueries({ queryKey: ['github-app-status'] })
    },
  })

  const connections = data?.items ?? []

  return (
    <section className="card p-6">
      <div className="flex items-baseline justify-between mb-1">
        <h3 className="section-title">Git Connections</h3>
        <div className="flex items-center gap-3">
          <span className="text-[11px] text-text-tertiary font-mono">{connections.length}</span>
          <button onClick={() => setAdding(v => !v)} className="text-xs text-text-primary hover:underline underline-offset-4">
            {adding ? 'Cancel' : '+ Add with access token'}
          </button>
        </div>
      </div>
      <p className="text-xs text-text-tertiary mb-5">
        Every git server Vesta can reach. More than one may be connected at a time, including
        two accounts on the same host.
      </p>

      {adding && <AddTokenConnectionForm onDone={() => {
        setAdding(false)
        queryClient.invalidateQueries({ queryKey: ['git-connections'] })
      }} />}

      {isLoading && <p className="text-xs text-text-tertiary">Loading…</p>}

      {error && (
        <p className="text-xs text-status-failed">
          Could not load connections: {(error as Error).message}
        </p>
      )}

      {!isLoading && !error && connections.length === 0 && (
        <p className="text-xs text-text-tertiary">
          No connections yet. Set one up below and it will appear here.
        </p>
      )}

      <div className="space-y-3">
        {connections.map(conn => (
          <div key={conn.id} className="rounded-lg border border-border bg-surface-1 p-4">
            <div className="flex items-start justify-between gap-4">
              <div className="min-w-0">
                <div className="flex items-center gap-2 flex-wrap">
                  <span className="font-mono text-xs text-text-primary">{conn.displayName}</span>
                  <span className="chip">{conn.provider}</span>
                  {conn.account && <span className="chip">{conn.account}</span>}
                  {conn.isLegacy && (
                    <span
                      className="chip"
                      title="Connected before Vesta supported more than one. Webhooks created back then still point at the old URL and keep working."
                    >
                      original
                    </span>
                  )}
                </div>
                <p className="text-[11px] text-text-tertiary mt-1 font-mono truncate">{conn.host}</p>
                <p className="text-[11px] text-text-quaternary mt-2 font-mono break-all">
                  webhook: {conn.webhookPath}
                </p>
              </div>

              <div className="flex items-center gap-3 shrink-0">
                {conn.installUrl && (
                  <a
                    href={conn.installUrl}
                    target="_blank"
                    rel="noreferrer"
                    className="text-xs text-text-primary hover:underline underline-offset-4 whitespace-nowrap"
                  >
                    Add repositories →
                  </a>
                )}
                {confirmId === conn.id ? (
                  <>
                    <button
                      onClick={() => remove.mutate(conn.id)}
                      disabled={remove.isPending}
                      className="text-xs text-status-failed hover:underline"
                    >
                      {remove.isPending ? 'Removing…' : 'Confirm'}
                    </button>
                    <button
                      onClick={() => setConfirmId(null)}
                      className="text-xs text-text-tertiary hover:text-text-secondary"
                    >
                      Cancel
                    </button>
                  </>
                ) : (
                  <button
                    onClick={() => setConfirmId(conn.id)}
                    className="text-xs text-text-tertiary hover:text-status-failed"
                  >
                    Remove
                  </button>
                )}
              </div>
            </div>

            {confirmId === conn.id && (
              <p className="text-[11px] text-text-tertiary mt-3">
                Apps using this connection keep their repository settings but stop deploying on
                push until another connection can reach the same host.
              </p>
            )}
          </div>
        ))}
      </div>

      {remove.isError && (
        <p className="text-xs text-status-failed mt-3">{(remove.error as Error).message}</p>
      )}
    </section>
  )
}

type TokenProvider = 'github' | 'gitlab' | 'bitbucket'

const TOKEN_PROVIDERS: Record<TokenProvider, { label: string; url: string; accountLabel: string; accountExample: string }> = {
  github: { label: 'GitHub', url: 'https://github.com', accountLabel: 'Owner (optional)', accountExample: 'my-org' },
  gitlab: { label: 'GitLab', url: 'https://gitlab.com', accountLabel: 'Group (optional)', accountExample: 'my-group' },
  bitbucket: { label: 'Bitbucket', url: 'https://bitbucket.org', accountLabel: 'Workspace', accountExample: 'my-workspace' },
}

// AddTokenConnectionForm connects a git server with an access token.
//
// Access follows the token's scope, so connecting is storing a token and saying where it
// points. GitHub can also be connected through an App, which has its own wizard below.
function AddTokenConnectionForm({ onDone }: { onDone: () => void }) {
  const [provider, setProvider] = useState<TokenProvider>('github')
  const [displayName, setDisplayName] = useState('')
  const [baseUrl, setBaseUrl] = useState('')
  const [account, setAccount] = useState('')
  const [token, setToken] = useState('')
  const [webhookSecret, setWebhookSecret] = useState('')
  const [created, setCreated] = useState<{ webhookPath: string; webhookSecret?: string } | null>(null)
  const info = TOKEN_PROVIDERS[provider]

  const create = useMutation({
    mutationFn: () => api.createGitConnection({
      provider,
      displayName: displayName || undefined,
      // Hidden for GitHub, so a value typed for another provider must not be sent.
      baseUrl: (provider !== 'github' && baseUrl) || undefined,
      account: account || undefined,
      token,
      webhookSecret: webhookSecret || undefined,
    }),
    onSuccess: setCreated,
  })

  // Shown after creating, because a hook pointed at the wrong URL silently never fires and
  // there is no error anywhere to notice.
  if (created) {
    return (
      <div className="rounded-lg border border-border bg-surface-1 p-4 mb-4 space-y-2">
        <p className="text-xs text-text-primary">Connection added. Point its webhook here:</p>
        <p className="font-mono text-xs text-text-primary break-all">{window.location.origin}{created.webhookPath}</p>
        {created.webhookSecret && (
          <>
            <p className="text-xs text-text-primary pt-1">With this secret, which is not shown again:</p>
            <p className="font-mono text-xs text-text-primary break-all">{created.webhookSecret}</p>
          </>
        )}
        <p className="text-[11px] text-text-tertiary">
          {provider === 'bitbucket'
            ? 'Bitbucket Cloud cannot sign webhooks, so this URL is the only thing identifying the sender — treat it as a secret.'
            : provider === 'github'
              ? 'In each repository that should deploy on push, open Settings → Webhooks → Add webhook. Choose application/json as the content type and only the push event. If Vesta\'s API has its own hostname, use that instead.'
              : 'Set the same webhook token on the hook that you entered above.'}
        </p>
        <button onClick={onDone} className="btn-ghost text-xs">Done</button>
      </div>
    )
  }

  return (
    <form
      onSubmit={e => { e.preventDefault(); create.mutate() }}
      className="rounded-lg border border-border bg-surface-1 p-4 mb-4 space-y-3"
    >
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label className="text-xs text-text-tertiary mb-1 block">Provider</label>
          <select
            value={provider}
            onChange={e => setProvider(e.target.value as TokenProvider)}
            className="input-field text-xs w-full"
          >
            {Object.entries(TOKEN_PROVIDERS).map(([key, p]) => <option key={key} value={key}>{p.label}</option>)}
          </select>
        </div>
        <div>
          <label className="text-xs text-text-tertiary mb-1 block">Name</label>
          <input
            value={displayName}
            onChange={e => setDisplayName(e.target.value)}
            className="input-field text-xs w-full"
            placeholder={info.label}
          />
        </div>
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        {provider !== 'github' && <div>
          <label className="text-xs text-text-tertiary mb-1 block">Server URL</label>
          <input
            value={baseUrl}
            onChange={e => setBaseUrl(e.target.value)}
            className="input-field font-mono text-xs w-full"
            placeholder={info.url}
          />
          <p className="text-[11px] text-text-tertiary mt-1">
            Leave blank for the hosted service. Set it for self-managed
            {provider === 'gitlab' ? ' GitLab.' : ' Bitbucket Data Center.'}
          </p>
        </div>}
        <div>
          <label className="text-xs text-text-tertiary mb-1 block">
            {info.accountLabel}
          </label>
          <input
            value={account}
            onChange={e => setAccount(e.target.value)}
            className="input-field font-mono text-xs w-full"
            placeholder={info.accountExample}
          />
          {provider === 'github' && (
            <p className="text-[11px] text-text-tertiary mt-1">
              Fill this in if you connect GitHub more than once, so each repository uses the right one.
            </p>
          )}
          {provider === 'bitbucket' && (
            <p className="text-[11px] text-text-tertiary mt-1">
              Required on Bitbucket Cloud — repositories are listed per workspace.
            </p>
          )}
        </div>
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label className="text-xs text-text-tertiary mb-1 block">Access token</label>
          <RevealableInput
            type="password"
            value={token}
            onChange={e => setToken(e.target.value)}
            className="input-field text-xs w-full"
            placeholder="••••••••"
            required
          />
          {provider === 'github' && (
            <p className="text-[11px] text-text-tertiary mt-1">
              A{' '}
              <a href="https://github.com/settings/personal-access-tokens/new" target="_blank" rel="noreferrer" className="underline underline-offset-2">fine-grained token</a>{' '}
              with Contents: read and Commit statuses: write, or a classic token with the repo scope.
            </p>
          )}
        </div>
        <div>
          <label className="text-xs text-text-tertiary mb-1 block">Webhook secret</label>
          <RevealableInput
            type="password"
            value={webhookSecret}
            onChange={e => setWebhookSecret(e.target.value)}
            className="input-field text-xs w-full"
            placeholder={provider === 'bitbucket' ? 'Data Center only' : provider === 'github' ? 'generated if blank' : 'recommended'}
          />
        </div>
      </div>

      <div className="flex gap-3 pt-1">
        <button type="submit" disabled={create.isPending || !token} className="btn-primary text-xs">
          {create.isPending ? 'Connecting…' : 'Connect'}
        </button>
        <button type="button" onClick={onDone} className="btn-ghost text-xs">Cancel</button>
      </div>

      {create.isError && (
        <p className="text-xs text-status-failed">{(create.error as Error).message}</p>
      )}
    </form>
  )
}

function GitHubAppSection() {
  const queryClient = useQueryClient()
  const [apiBaseUrl, setApiBaseUrl] = useState('')
  const [organization, setOrganization] = useState('')
  const [appName, setAppName] = useState('')
  const [showSetup, setShowSetup] = useState(false)

  const githubSuccess = new URLSearchParams(window.location.search).get('github') === 'success'

  const { data: status, isLoading } = useQuery({
    queryKey: ['github-app-status'],
    queryFn: () => api.getGitHubAppStatus(),
  })

  const { data: installations } = useQuery({
    queryKey: ['github-app-installations'],
    queryFn: () => api.listGitHubAppInstallations(),
    enabled: status?.configured === true,
  })

  const deleteMutation = useMutation({
    mutationFn: () => api.deleteGitHubApp(),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['github-app-status'] })
      queryClient.invalidateQueries({ queryKey: ['github-app-installations'] })
    },
  })

  const manifestMutation = useMutation({
    mutationFn: () => api.getGitHubAppManifest({ appName, apiBaseUrl, organization: organization || undefined, uiBaseUrl: window.location.origin }),
  })

  const handleCreateApp = async () => {
    if (!apiBaseUrl) return
    try {
      const result = await manifestMutation.mutateAsync()
      // Create a hidden form and submit it to GitHub
      const form = document.createElement('form')
      form.method = 'POST'
      form.action = `${result.githubUrl}?state=${result.state}`
      const input = document.createElement('input')
      input.type = 'hidden'
      input.name = 'manifest'
      input.value = JSON.stringify(result.manifest)
      form.appendChild(input)
      document.body.appendChild(form)
      form.submit()
    } catch {
      // error handled by react-query
    }
  }

  if (isLoading) {
    return (
      <section className="bg-surface border border-border rounded-lg p-6">
        <div className="text-text-tertiary text-sm">Loading...</div>
      </section>
    )
  }

  return (
    <section className="bg-surface border border-border rounded-lg p-6 space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h3 className="text-sm font-medium text-text-primary">GitHub App</h3>
          <p className="text-xs text-text-tertiary mt-1">Connect a GitHub App for automatic webhook delivery, private repo access, and commit status reporting. To use an access token instead, add one under Git Connections.</p>
        </div>
        {status?.configured && (
          <span className="px-2 py-1 bg-green-500/10 text-green-400 text-[11px] font-mono rounded">Connected</span>
        )}
      </div>

      {githubSuccess && (
        <div className="bg-green-500/10 border border-green-500/20 rounded-lg p-4 text-sm text-green-400">
          GitHub App created successfully! Install it on your repositories to start using it.
        </div>
      )}

      {status?.configured ? (
        <div className="space-y-4">
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-4">
            <div>
              <span className="text-[12px] text-text-tertiary">App Name</span>
              <p className="text-sm text-text-primary mt-1 font-mono">{status.appName || '—'}</p>
            </div>
            <div>
              <span className="text-[12px] text-text-tertiary">App ID</span>
              <p className="text-sm text-text-primary mt-1 font-mono">{status.appId}</p>
            </div>
            <div>
              <span className="text-[12px] text-text-tertiary">Installations</span>
              <p className="text-sm text-text-primary mt-1 font-mono">{status.installations ?? 0}</p>
            </div>
          </div>

          {installations?.installations && installations.installations.length > 0 && (
            <div>
              <h4 className="text-xs text-text-tertiary mb-2">Installed On</h4>
              <div className="space-y-2">
                {installations.installations.map((inst: any) => (
                  <div key={inst.id} className="flex items-center gap-3 bg-bg-primary rounded-lg px-3 py-2">
                    {inst.account?.avatar_url && (
                      <img src={inst.account.avatar_url} alt="" className="w-6 h-6 rounded-full" />
                    )}
                    <span className="text-sm text-text-primary font-mono">{inst.account?.login}</span>
                    <span className="text-[11px] text-text-tertiary">{inst.account?.type}</span>
                  </div>
                ))}
              </div>
            </div>
          )}

          <div className="flex items-center gap-3 pt-2 border-t border-border">
            <a
              href={status?.ownerType === 'Organization'
                ? `https://github.com/organizations/${status.ownerLogin}/settings/apps/${status.appSlug}/installations`
                : `https://github.com/settings/apps/${status?.appSlug}/installations`
              }
              target="_blank"
              rel="noopener noreferrer"
              className="text-xs text-text-primary hover:underline"
            >
              Manage installations on GitHub →
            </a>
            <div className="flex-1" />
            <button
              onClick={() => {
                if (confirm('Remove GitHub App configuration? This will not delete the app on GitHub.')) {
                  deleteMutation.mutate()
                }
              }}
              className="btn-ghost text-xs text-red-400 hover:text-red-300"
              disabled={deleteMutation.isPending}
            >
              {deleteMutation.isPending ? 'Removing...' : 'Remove'}
            </button>
          </div>
        </div>
      ) : (
        <div className="space-y-4">
          {!showSetup ? (
            <button
              onClick={() => setShowSetup(true)}
              className="btn-primary text-xs"
            >
              Create GitHub App
            </button>
          ) : (
            <div className="space-y-3 max-w-lg">
              <div>
                <label className="block text-xs text-text-secondary mb-1">API Base URL <span className="text-red-400">*</span></label>
                <input
                  type="url"
                  value={apiBaseUrl}
                  onChange={(e) => setApiBaseUrl(e.target.value)}
                  placeholder="https://vesta-api.yourdomain.com"
                  className="input w-full"
                />
                <p className="text-[11px] text-text-tertiary mt-1">The publicly accessible URL of your Vesta API server.</p>
              </div>
              <div>
                <label className="block text-xs text-text-secondary mb-1">App Name</label>
                <input
                  type="text"
                  value={appName}
                  onChange={(e) => setAppName(e.target.value)}
                  placeholder="Leave empty for vesta-XXXX"
                  className="input w-full"
                />
              </div>
              <div>
                <label className="block text-xs text-text-secondary mb-1">Organization (optional)</label>
                <input
                  type="text"
                  value={organization}
                  onChange={(e) => setOrganization(e.target.value)}
                  placeholder="Leave empty for personal account"
                  className="input w-full"
                />
                <p className="text-[11px] text-text-tertiary mt-1">Create the app under an organization instead of your personal account.</p>
              </div>
              <div className="flex items-center gap-3 pt-2">
                <button
                  onClick={handleCreateApp}
                  disabled={!apiBaseUrl || manifestMutation.isPending}
                  className="btn-primary text-xs disabled:opacity-50"
                >
                  {manifestMutation.isPending ? 'Redirecting...' : 'Create on GitHub'}
                </button>
                <button
                  onClick={() => setShowSetup(false)}
                  className="btn-ghost text-xs"
                >
                  Cancel
                </button>
              </div>
              {manifestMutation.isError && (
                <p className="text-xs text-red-400">{(manifestMutation.error as Error).message}</p>
              )}
            </div>
          )}
        </div>
      )}
    </section>
  )
}
