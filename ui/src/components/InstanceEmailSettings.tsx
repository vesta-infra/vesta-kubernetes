import { useEffect, useState } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../lib/api'
import RevealableInput from './RevealableInput'
import { Spinner } from './ui'

const STATUS = {
  instance: 'Password resets and invites are sent from this server.',
  project: "Not set. Password resets and invites are using a project's email channel for now.",
  none: 'Not set. Nobody can reset a forgotten password, and invites are not emailed.',
}

const EMPTY = { host: '', port: '587', username: '', from: '' }

export default function InstanceEmailSettings() {
  const queryClient = useQueryClient()
  const { data, isLoading, error } = useQuery({ queryKey: ['instanceEmail'], queryFn: api.getInstanceEmail })
  const [form, setForm] = useState(EMPTY)
  const [password, setPassword] = useState('')
  const [testTo, setTestTo] = useState('')

  const saved = data?.settings
  useEffect(() => {
    setForm(saved ? { host: saved.host, port: saved.port, username: saved.username, from: saved.from } : EMPTY)
    setPassword('')
  }, [saved])

  const refresh = () => queryClient.invalidateQueries({ queryKey: ['instanceEmail'] })
  const test = useMutation({ mutationFn: () => api.testInstanceEmail(testTo) })
  const save = useMutation({
    // A blank password means "keep the stored one", so it is left out rather than sent empty.
    mutationFn: () => api.setInstanceEmail({ ...form, password: password || undefined }),
    // Cleared here as well as on load: changing only the password returns identical settings,
    // so nothing else would mark the form as saved.
    onSuccess: () => { setPassword(''); test.reset(); return refresh() },
  })
  const remove = useMutation({
    mutationFn: api.deleteInstanceEmail,
    onSuccess: () => { save.reset(); test.reset(); return refresh() },
  })

  if (isLoading) return <Spinner />
  if (error || !data) return <p className="text-xs text-status-failed">{(error as Error)?.message || 'Could not load email settings'}</p>

  const set = (key: keyof typeof EMPTY) => (e: React.ChangeEvent<HTMLInputElement>) => {
    save.reset()
    setForm(prev => ({ ...prev, [key]: e.target.value }))
  }
  const dirty = !saved || password !== '' || (Object.keys(EMPTY) as (keyof typeof EMPTY)[]).some(k => form[k] !== saved[k])

  return (
    <div className="space-y-5">
      <p className="text-xs text-text-secondary">{STATUS[data.source]}</p>

      <form onSubmit={e => { e.preventDefault(); save.mutate() }} className="space-y-3">
        <div className="grid grid-cols-1 sm:grid-cols-[1fr_120px] gap-3">
          <div>
            <label className="label" htmlFor="smtp-host">Mail server</label>
            <input id="smtp-host" value={form.host} onChange={set('host')} className="input-field font-mono text-xs" placeholder="smtp.example.com" required />
          </div>
          <div>
            <label className="label" htmlFor="smtp-port">Port</label>
            <input id="smtp-port" value={form.port} onChange={set('port')} className="input-field font-mono text-xs" placeholder="587" inputMode="numeric" required />
          </div>
        </div>
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div>
            <label className="label" htmlFor="smtp-username">Username</label>
            <input id="smtp-username" value={form.username} onChange={set('username')} className="input-field font-mono text-xs" autoComplete="off" />
          </div>
          <div>
            <label className="label" htmlFor="smtp-password">Password</label>
            <RevealableInput
              id="smtp-password"
              type="password"
              value={password}
              onChange={e => { save.reset(); setPassword(e.target.value) }}
              className="input-field text-xs font-mono"
              placeholder={saved?.hasPassword ? 'saved, leave blank to keep' : ''}
              autoComplete="new-password"
            />
          </div>
        </div>
        <div>
          <label className="label" htmlFor="smtp-from">From</label>
          <input id="smtp-from" value={form.from} onChange={set('from')} className="input-field font-mono text-xs" placeholder="Vesta <vesta@example.com>" required />
        </div>
        <div className="flex gap-3 pt-1">
          <button type="submit" disabled={save.isPending || !dirty} className="btn-primary text-xs">
            {save.isPending ? 'Saving…' : 'Save'}
          </button>
          {saved && (
            <button
              type="button"
              onClick={() => { if (window.confirm('Remove the mail server? Password resets and invites will stop unless a project has an email channel.')) remove.mutate() }}
              disabled={remove.isPending}
              className="btn-ghost text-xs"
            >
              Remove
            </button>
          )}
        </div>
        {save.isSuccess && !dirty && <p className="text-xs text-status-running">Saved. Send a test to check it works.</p>}
        {(save.error || remove.error) && <p className="text-xs text-status-failed">{((save.error || remove.error) as Error).message}</p>}
      </form>

      {saved && (
        <form onSubmit={e => { e.preventDefault(); test.mutate() }} className="border-t border-border pt-4 space-y-2">
          <label className="label" htmlFor="smtp-test">Send a test email</label>
          <div className="flex gap-3">
            <input id="smtp-test" type="email" value={testTo} onChange={e => { test.reset(); setTestTo(e.target.value) }} className="input-field text-xs" placeholder="you@example.com" required />
            <button type="submit" disabled={test.isPending || dirty || !testTo} className="btn-secondary text-xs shrink-0">
              {test.isPending ? 'Sending…' : 'Send test'}
            </button>
          </div>
          {dirty && <p className="text-[11px] text-text-tertiary">Save your changes first.</p>}
          {test.isSuccess && <p className="text-xs text-status-running">The mail server accepted the message.</p>}
          {test.isError && <p className="text-xs text-status-failed">{(test.error as Error).message}</p>}
        </form>
      )}
    </div>
  )
}
