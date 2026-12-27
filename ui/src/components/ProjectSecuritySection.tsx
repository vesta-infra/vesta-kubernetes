import { useState } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { api, type SecurityPosture } from '../lib/api'
import { useIsProjectOwner } from '../lib/useRole'
import { PROFILES } from './SecuritySection'

/** The security level for one project's apps, in place of the platform's. */
export default function ProjectSecuritySection({ projectId, project }: { projectId: string; project: any }) {
  const queryClient = useQueryClient()
  const isOwner = useIsProjectOwner(projectId)
  const [confirmRestricted, setConfirmRestricted] = useState(false)

  const { data: posture } = useQuery({
    queryKey: ['securityPosture'],
    queryFn: () => api.getSecurityPosture(),
  })

  const save = useMutation({
    mutationFn: (profile: string) => api.updateProject(projectId, { securityProfile: profile || null }),
    onSuccess: () => {
      setConfirmRestricted(false)
      return queryClient.invalidateQueries({ queryKey: ['project', projectId] })
    },
  })

  const own: string = project?.spec?.securityProfile ?? ''
  const platform = posture?.profile
  const label = (value?: string) => PROFILES.find(p => p.value === value)?.label ?? value
  const shown = PROFILES.find(p => p.value === (own || platform))

  function choose(value: string) {
    // As in Settings: restricted is the one that breaks images, so it asks.
    if (value === 'restricted') {
      setConfirmRestricted(true)
      return
    }
    setConfirmRestricted(false)
    save.mutate(value)
  }

  return (
    <section className="card p-6">
      <h3 className="section-title mb-1">Security</h3>
      <p className="text-xs text-text-tertiary mb-4">
        How this project&rsquo;s app containers are constrained. An app with its own level keeps
        it. The others restart when this changes.
      </p>

      {isOwner ? (
        <select
          aria-label="Security level for this project"
          value={confirmRestricted ? 'restricted' : own}
          onChange={e => choose(e.target.value)}
          disabled={save.isPending}
          className="input-field text-xs py-1.5 w-full max-w-sm"
        >
          <option value="">Platform default{platform ? ` (${label(platform)})` : ''}</option>
          {PROFILES.map((p: { value: SecurityPosture['profile']; label: string }) => (
            <option key={p.value} value={p.value}>{p.label}</option>
          ))}
        </select>
      ) : (
        <p className="text-sm text-text-primary">
          {own ? label(own) : `Platform default${platform ? ` (${label(platform)})` : ''}`}
        </p>
      )}

      {confirmRestricted ? (
        <div className="mt-3 px-3 py-3 rounded border border-status-pending/40 bg-status-pending-bg">
          <p className="text-[11px] text-status-pending mb-2">
            Restricted runs every app in this project as a non-root user with a read-only root
            filesystem. Images that were not built for that, including most databases, will fail
            to start.
          </p>
          <div className="flex items-center gap-2">
            <button onClick={() => save.mutate('restricted')} disabled={save.isPending} className="btn-primary text-xs">
              Apply to this project
            </button>
            <button onClick={() => setConfirmRestricted(false)} className="btn-ghost text-xs">Cancel</button>
          </div>
        </div>
      ) : shown && (
        <p className="text-[11px] text-text-tertiary mt-2">{shown.detail}</p>
      )}

      {save.error && (
        <p role="alert" className="text-xs text-status-failed mt-3">{(save.error as Error).message}</p>
      )}
    </section>
  )
}
