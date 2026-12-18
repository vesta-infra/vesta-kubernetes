import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../lib/api'
import { ImageTagInput } from './RegistryPicker'
import { Button, Dialog, Drawer, Field, Icon, Notice } from './ui'
import { imageRepo } from '../lib/status'

/**
 * Deploy a known image tag to one explicit environment.
 *
 * Flow: choose target → choose tag → review (old and new reference side by side) →
 * confirm. Protected environments (requireApproval, or named prod/production) also
 * require typing the app name. Uses the existing POST /apps/:id/deploy contract, which
 * only acknowledges the request, so success reads "Deployment requested", never
 * "deployed".
 */
export function DeployDrawer({
  open, onClose, app, appId, projectLabel, environments, envConfigs, initialEnv, pullSecret,
}: {
  open: boolean
  onClose: () => void
  app: any
  appId: string
  projectLabel?: string
  environments: string[]
  /** Project environment records (for requireApproval). */
  envConfigs: any[]
  initialEnv?: string
  pullSecret?: string
}) {
  const queryClient = useQueryClient()
  const [env, setEnv] = useState('')
  const [tag, setTag] = useState('')
  const [reason, setReason] = useState('')
  const [step, setStep] = useState<'form' | 'review' | 'done'>('form')
  const [confirmText, setConfirmText] = useState('')
  const [confirmDiscard, setConfirmDiscard] = useState(false)
  const submitting = useRef(false)
  const ids = { env: useId(), tag: useId(), reason: useId(), confirm: useId() }

  // Fresh state for every opening, and never carried between apps.
  useEffect(() => {
    if (!open) return
    setEnv(initialEnv && environments.includes(initialEnv) ? initialEnv : environments.length === 1 ? environments[0] : '')
    setTag(''); setReason(''); setStep('form'); setConfirmText(''); deploy.reset()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, appId])

  const rawEnv = (app?.spec?.environments || app?.environments || []).find((e: any) => typeof e !== 'string' && e.name === env)
  const repository: string | undefined = rawEnv?.image?.repository || app?.spec?.image?.repository
  const currentTag: string | undefined = rawEnv?.image?.tag || app?.spec?.image?.tag
  const currentRef = repository ? `${repository}:${currentTag || 'latest'}` : app?.status?.currentImage || ''
  const newRef = repository ? `${repository}:${tag.trim()}` : tag.trim()
  const envCfg = envConfigs.find((e: any) => e.name === env)
  const isProtected = !!envCfg?.requireApproval || /^(prod|production)$/i.test(env)
  const dirty = !!(tag || reason) && step !== 'done'

  const deploy = useMutation({
    mutationFn: () => api.deploy(appId, { tag: tag.trim(), environment: env, reason: reason.trim() || undefined }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['app', appId] })
      queryClient.invalidateQueries({ queryKey: ['deployments', appId] })
      setStep('done')
    },
    onSettled: () => { submitting.current = false },
  })

  const changeTarget = (next: string) => {
    // A new target invalidates the chosen tag and any review.
    setEnv(next); setTag(''); setStep('form'); setConfirmText(''); deploy.reset()
  }

  const requestClose = () => {
    if (deploy.isPending) return
    if (dirty) setConfirmDiscard(true)
    else onClose()
  }

  const submit = () => {
    if (submitting.current || deploy.isPending) return
    submitting.current = true
    deploy.mutate()
  }

  const canReview = !!env && !!tag.trim()
  const canSubmit = canReview && (!isProtected || confirmText === app?.name)

  const footer =
    step === 'done' ? (
      <Button variant="primary" onClick={onClose}>Close</Button>
    ) : step === 'review' ? (
      <>
        <Button variant="ghost" onClick={() => { setStep('form'); deploy.reset() }} disabled={deploy.isPending}>Back</Button>
        <Button variant="primary" icon="rocket" onClick={submit} loading={deploy.isPending} disabled={!canSubmit}>
          {deploy.isPending ? 'Requesting…' : `Deploy to ${env}`}
        </Button>
      </>
    ) : (
      <>
        <Button variant="ghost" onClick={requestClose}>Cancel</Button>
        <Button variant="primary" onClick={() => setStep('review')} disabled={!canReview}>
          Review deployment <Icon name="arrowRight" />
        </Button>
      </>
    )

  return (
    <>
      <Drawer
        open={open}
        onClose={requestClose}
        title={step === 'done' ? 'Deployment requested' : `Deploy ${app?.name ?? ''}`}
        description={projectLabel ? `Project ${projectLabel}` : undefined}
        footer={footer}
      >
        {step === 'done' ? (
          <div className="space-y-4">
            <Notice tone="success" title="Request accepted">
              Vesta accepted the deployment of <span className="font-mono text-text-primary break-all">{newRef}</span> to{' '}
              <span className="font-medium text-text-primary">{env}</span>. The rollout runs in the cluster; follow it in Builds or Logs.
            </Notice>
            <div className="flex gap-2">
              <Link to={`/apps/${appId}?tab=builds`} onClick={onClose} className="btn-secondary"><Icon name="rocket" />Builds</Link>
              <Link to={`/apps/${appId}?tab=logs&env=${encodeURIComponent(env)}`} onClick={onClose} className="btn-secondary"><Icon name="logs" />Logs</Link>
            </div>
          </div>
        ) : step === 'review' ? (
          <div className="space-y-5">
            <ReviewRow label="App" value={app?.name} />
            {projectLabel && <ReviewRow label="Project" value={projectLabel} />}
            <ReviewRow label="Target environment" value={<span className="inline-flex items-center gap-2">{env}{isProtected && <span className="chip text-status-pending border-status-pending/30">protected</span>}</span>} />
            <div className="rounded-control border border-border overflow-hidden">
              <div className="px-3 py-2.5 border-b border-border">
                <p className="text-meta text-text-tertiary">Current image</p>
                <p className="mt-0.5 font-mono text-tech text-text-secondary break-all">{currentRef || '—'}</p>
              </div>
              <div className="px-3 py-2.5 bg-surface-3">
                <p className="text-meta text-text-tertiary">New image</p>
                <p className="mt-0.5 font-mono text-tech text-text-primary break-all">{newRef}</p>
              </div>
            </div>
            {reason.trim() && <ReviewRow label="Reason" value={reason.trim()} />}
            {isProtected && (
              <Field
                label={<>Type <span className="font-mono text-text-primary">{app?.name}</span> to deploy to {env}</>}
                htmlFor={ids.confirm}
                hint={`${env} is a protected environment.`}
              >
                <input id={ids.confirm} value={confirmText} onChange={(e) => setConfirmText(e.target.value)} className="input-field font-mono" autoComplete="off" spellCheck={false} data-autofocus />
              </Field>
            )}
            {deploy.isError && (
              <Notice tone="danger" title="The deployment wasn’t requested">
                {(deploy.error as Error).message}. Your entries are kept; check the tag and try again.
              </Notice>
            )}
          </div>
        ) : (
          <form className="space-y-5" onSubmit={(e) => { e.preventDefault(); if (canReview) setStep('review') }}>
            <Field label="Target environment" htmlFor={ids.env}>
              <select id={ids.env} value={env} onChange={(e) => changeTarget(e.target.value)} className="input-field" required data-autofocus={!env || undefined}>
                <option value="">Select environment…</option>
                {environments.map((e) => <option key={e} value={e}>{e}</option>)}
              </select>
            </Field>

            <div className="rounded-control border border-border bg-surface-1 px-3 py-2.5">
              <p className="text-meta text-text-tertiary">Current image{env ? ` in ${env}` : ''}</p>
              <p className="mt-0.5 font-mono text-tech text-text-secondary break-all">{env ? currentRef || '—' : 'Choose an environment'}</p>
            </div>

            <div>
              <label className="label" htmlFor={ids.tag}>Image tag</label>
              {env ? (
                <ImageTagInput
                  key={`${env}:${repository}`}
                  id={ids.tag}
                  secretName={pullSecret}
                  repository={repository}
                  value={tag}
                  onChange={setTag}
                  className="input-field font-mono"
                />
              ) : (
                <input id={ids.tag} disabled className="input-field" placeholder="Choose an environment first" />
              )}
              {repository && <p className="mt-1.5 hint font-mono break-all">{imageRepo(repository)}:<span className="text-text-primary">{tag || '…'}</span></p>}
            </div>

            <Field label="Reason" hint="Optional. Recorded with the deployment." htmlFor={ids.reason}>
              <input id={ids.reason} value={reason} onChange={(e) => setReason(e.target.value)} placeholder="CI build #123" className="input-field" />
            </Field>
          </form>
        )}
      </Drawer>

      <Dialog
        open={confirmDiscard}
        onClose={() => setConfirmDiscard(false)}
        title="Discard this deployment?"
        size="sm"
        footer={
          <>
            <Button variant="ghost" onClick={() => setConfirmDiscard(false)}>Keep editing</Button>
            <Button variant="danger" onClick={() => { setConfirmDiscard(false); onClose() }}>Discard</Button>
          </>
        }
      >
        <p className="text-body text-text-secondary">The tag and reason you entered will be lost.</p>
      </Dialog>
    </>
  )
}

function ReviewRow({ label, value }: { label: string; value: ReactNode }) {
  return (
    <div className="flex items-baseline justify-between gap-4">
      <span className="text-meta text-text-tertiary shrink-0">{label}</span>
      <span className="text-body text-text-primary text-right min-w-0 break-words">{value}</span>
    </div>
  )
}
