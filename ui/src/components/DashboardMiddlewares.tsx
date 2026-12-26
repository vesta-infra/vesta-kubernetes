import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../lib/api'
import { Spinner } from './ui'

/** Chooses the middlewares in front of Vesta's own domain. */
export default function DashboardMiddlewares() {
  const queryClient = useQueryClient()
  // null until something is changed, so a refetch never wipes an edit.
  const [edited, setEdited] = useState<string[] | null>(null)
  const [confirming, setConfirming] = useState(false)

  const { data, isLoading, error } = useQuery({
    queryKey: ['dashboardMiddlewares'],
    queryFn: api.getDashboardMiddlewares,
    refetchInterval: (q) => (q.state.data?.pending ? 3000 : false),
  })
  const save = useMutation({
    mutationFn: ({ names, allowLockout }: { names: string[]; allowLockout: boolean }) => api.setDashboardMiddlewares(names, allowLockout),
    onSettled: () => setConfirming(false),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['dashboardMiddlewares'] })
      setEdited(null)
    },
  })

  if (isLoading) return <section className="card p-6"><Spinner /></section>
  if (!data) return <section className="card p-6 text-xs text-status-failed">{(error as Error)?.message || 'Could not load the dashboard middlewares'}</section>
  if (!data.configured) return null

  const names = edited ?? data.middlewares
  const changed = names.join() !== data.middlewares.join()
  const about = (name: string) => data.available.find((m) => m.name === name)
  const lockouts = names.filter((n) => !data.middlewares.includes(n) && about(n)?.lockout)
  const free = data.available.filter((m) => !names.includes(m.name))
  const edit = (next: string[]) => { setEdited(next); setConfirming(false); save.reset() }
  const move = (i: number, by: number) => {
    const next = [...names]
    ;[next[i], next[i + by]] = [next[i + by], next[i]]
    edit(next)
  }

  return (
    <section className="card p-6 space-y-4">
      <div>
        <h3 className="section-title">Dashboard Middlewares</h3>
        <p className="text-xs text-text-tertiary mt-1">
          Checks on every request to the dashboard's hostname, including the API. Applied in order, top to bottom.
        </p>
      </div>

      {names.length === 0 && <p className="text-xs text-text-tertiary">None in use.</p>}
      {names.length > 0 && (
        <ol className="space-y-2">
          {names.map((name, i) => {
            const m = about(name)
            return (
              <li key={name} className="bg-surface-1 rounded-lg px-3 py-2">
                <div className="flex items-center gap-2">
                  <span className="font-mono text-xs text-text-primary">{name}</span>
                  <span className="text-[11px] text-text-tertiary flex-1">{m?.type}</span>
                  <button type="button" aria-label={`Move ${name} up`} onClick={() => move(i, -1)} disabled={i === 0}
                    className="text-xs text-text-tertiary hover:text-text-primary disabled:opacity-30 px-1">↑</button>
                  <button type="button" aria-label={`Move ${name} down`} onClick={() => move(i, 1)} disabled={i === names.length - 1}
                    className="text-xs text-text-tertiary hover:text-text-primary disabled:opacity-30 px-1">↓</button>
                  <button type="button" aria-label={`Remove ${name}`} onClick={() => edit(names.filter((n) => n !== name))}
                    className="text-xs text-text-tertiary hover:text-status-failed px-1">&times;</button>
                </div>
                {!m && <p className="text-[11px] text-status-failed mt-1">This middleware no longer exists. Remove it to save other changes.</p>}
                {m?.refusal && <p className="text-[11px] text-status-failed mt-1">Not in use. {m.refusal}.</p>}
                {m?.warnings.map((w) => <p key={w} className="text-[11px] text-status-degraded mt-1">{w}</p>)}
              </li>
            )
          })}
        </ol>
      )}

      {data.available.length === 0 ? (
        <p className="text-xs text-text-tertiary">
          There are no middlewares yet. Create one under <Link to="/middlewares" className="underline underline-offset-4">Middlewares</Link>.
        </p>
      ) : free.length > 0 && (
        <div>
          <label className="label" htmlFor="dashboard-middleware">Add a middleware</label>
          <select id="dashboard-middleware" value="" className="input-field text-sm"
            onChange={(e) => e.target.value && edit([...names, e.target.value])}>
            <option value="">Choose one…</option>
            {free.map((m) => (
              <option key={m.name} value={m.name} disabled={!!m.refusal}>
                {m.name} ({m.type}){m.refusal ? ' — cannot be used here' : ''}
              </option>
            ))}
          </select>
          {free.some((m) => m.refusal) && (
            <ul className="text-[11px] text-text-tertiary mt-2 space-y-1">
              {free.filter((m) => m.refusal).map((m) => (
                <li key={m.name}><span className="font-mono">{m.name}</span>: {m.refusal}.</li>
              ))}
            </ul>
          )}
        </div>
      )}

      {confirming ? (
        <div className="bg-surface-1 border border-status-failed/30 rounded-lg p-4 space-y-3" role="alert">
          <p className="text-sm text-text-primary">You may lock yourself out</p>
          {lockouts.map((n) => (
            <p key={n} className="text-xs text-text-secondary"><span className="font-mono">{n}</span>: {about(n)?.lockout}</p>
          ))}
          <p className="text-[11px] text-text-tertiary">
            To get back in, reach the dashboard with a port-forward, which skips these checks, and remove it here.
          </p>
          <div className="flex gap-3">
            <button type="button" onClick={() => save.mutate({ names, allowLockout: true })} disabled={save.isPending} className="btn-primary text-xs">
              {save.isPending ? 'Applying…' : 'Apply anyway'}
            </button>
            <button type="button" onClick={() => setConfirming(false)} className="btn-ghost text-xs">Cancel</button>
          </div>
        </div>
      ) : changed && (
        <div className="flex gap-3">
          <button type="button" disabled={save.isPending} className="btn-primary text-xs"
            onClick={() => (lockouts.length > 0 ? setConfirming(true) : save.mutate({ names, allowLockout: false }))}>
            {save.isPending ? 'Applying…' : 'Save'}
          </button>
          <button type="button" onClick={() => edit(data.middlewares)} className="btn-ghost text-xs">Cancel</button>
        </div>
      )}

      {!changed && data.pending && <p className="text-xs text-text-tertiary" role="status">Saved. Waiting for it to be applied…</p>}
      {!changed && !data.pending && save.isSuccess && <p className="text-xs text-status-running" role="status">Applied.</p>}
      {save.isError && <p className="text-xs text-status-failed">{(save.error as Error).message}</p>}
    </section>
  )
}
