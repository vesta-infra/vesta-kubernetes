import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../lib/api'
import ReauthPrompt from './ReauthPrompt'
import RevealableInput from './RevealableInput'
import { Spinner } from './ui'

const SOURCES = {
  bundled: 'The PostgreSQL that was installed with Vesta',
  chart: 'Set when Vesta was installed',
  ui: 'Set here',
}

/** Shows which database Vesta keeps its own records in, and moves it to another one. */
export default function DatabaseSettings() {
  const queryClient = useQueryClient()
  const [url, setUrl] = useState('')
  const [confirming, setConfirming] = useState(false)

  const { data, error } = useQuery({
    queryKey: ['database'],
    queryFn: api.getDatabase,
    // The API is replaced during a move, so a failed request along the way is expected.
    refetchInterval: (q) => (q.state.data?.moving ? 2000 : false),
    retry: true,
  })
  const { data: mfa } = useQuery({ queryKey: ['mfaStatus'], queryFn: () => api.mfaStatus() })

  const check = useMutation({ mutationFn: () => api.checkDatabase(url) })
  const move = useMutation({
    mutationFn: (grantId: string) => api.moveDatabase({ url, useExisting: check.data?.found.state === 'vesta' }, grantId),
    onSuccess: () => { setUrl(''); check.reset() },
    onSettled: () => { setConfirming(false); queryClient.invalidateQueries({ queryKey: ['database'] }) },
  })

  if (!data) return error ? <p className="text-xs text-status-failed" role="alert">{(error as Error).message}</p> : <Spinner />

  const { connection: now, move: last } = data
  const found = check.data?.found
  const target = check.data?.connection
  const name = target ? `${target.database} on ${target.host}` : ''
  const usable = found?.state === 'empty' || (found?.state === 'vesta' && found.admin)

  return (
    <div className="card p-5 space-y-4">
      <dl className="grid grid-cols-[auto_1fr] gap-x-6 gap-y-1.5 text-xs">
        <dt className="text-text-tertiary">Server</dt>
        <dd className="font-mono text-text-primary break-all">{now.host ? `${now.host}:${now.port}` : 'Unknown'}</dd>
        <dt className="text-text-tertiary">Database</dt>
        <dd className="font-mono text-text-primary break-all">{now.database}{now.user && ` (user ${now.user})`}</dd>
        <dt className="text-text-tertiary">Version</dt>
        <dd className="text-text-primary">PostgreSQL {data.version}</dd>
        <dt className="text-text-tertiary">Configured</dt>
        <dd className="text-text-primary">{SOURCES[data.source]}</dd>
      </dl>

      {data.moving ? (
        <p className="text-xs text-text-secondary" role="status">
          {last?.state === 'copying' ? `Moving to ${last.host}…` : `Restarting Vesta on ${last?.host}…`} Nothing else can be changed until this is done. Your apps keep running.
        </p>
      ) : (
        <>
          {last?.state === 'done' && data.source === 'ui' && <p className="text-xs text-status-running" role="status">Vesta moved to {last.host}.</p>}
          {last?.state === 'failed' && <p className="text-xs text-status-failed" role="alert">The move to {last.host} failed: {last.message}</p>}

          {!data.canChange ? (
            <p className="text-xs text-text-tertiary">To change this here, upgrade Vesta first.</p>
          ) : (
            <form className="space-y-3 border-t border-border-subtle pt-4" onSubmit={(e) => { e.preventDefault(); check.mutate() }}>
              <div>
                <label className="label" htmlFor="database-url">Move to another database</label>
                <RevealableInput id="database-url" type="password" autoComplete="off" spellCheck={false} className="input-field text-xs font-mono"
                  placeholder="postgres://user:password@host:5432/vesta?sslmode=require" value={url} disabled={confirming || move.isPending}
                  onChange={(e) => { setUrl(e.target.value); check.reset(); move.reset() }} />
                <p className="text-[11px] text-text-tertiary mt-1.5">
                  PostgreSQL 13 or newer, reachable from this cluster, with a user that owns the database.
                </p>
              </div>

              {found && (
                <p className={`text-xs ${usable ? 'text-text-secondary' : 'text-status-failed'}`} role="status">
                  {found.state === 'same' && 'Vesta already uses this database.'}
                  {found.state === 'empty' && `Connected to ${name}, PostgreSQL ${found.version}. Vesta will copy everything into it and restart, which usually takes under a minute.`}
                  {found.state === 'vesta' && (found.admin
                    ? `${name} already holds Vesta data, with ${found.users} ${found.users === 1 ? 'user' : 'users'}. Vesta will use it as it is and copy nothing. Only do this with a copy of this installation: secrets saved by another one cannot be read here.`
                    : `${name} holds the data of a Vesta where you are not an admin, so you would be locked out. Use an empty database.`)}
                </p>
              )}

              {confirming ? (
                <ReauthPrompt
                  nested
                  action={found?.state === 'vesta'
                    ? `Switching Vesta to ${name} without copying anything. Whatever is only in the current database disappears from Vesta.`
                    : `Moving Vesta's data to ${name}. The current database is left as it is.`}
                  hasPasskey={(mfa?.methods ?? []).includes('webauthn')}
                  onConfirmed={(grantId) => move.mutate(grantId)}
                  onCancel={() => setConfirming(false)}
                />
              ) : usable ? (
                <button type="button" className="btn-primary text-xs" disabled={move.isPending} onClick={() => setConfirming(true)}>
                  {found?.state === 'vesta' ? 'Use this database' : 'Copy and switch'}
                </button>
              ) : (
                <button type="submit" className="btn-outline text-xs" disabled={!url.trim() || check.isPending}>
                  {check.isPending ? 'Checking…' : 'Check connection'}
                </button>
              )}
              {(check.error || move.error) && <p className="text-xs text-status-failed" role="alert">{((check.error || move.error) as Error).message}</p>}
            </form>
          )}
        </>
      )}
    </div>
  )
}
