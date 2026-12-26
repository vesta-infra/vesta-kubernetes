import { useState, useEffect } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { api } from '../lib/api'
import { Spinner } from './ui'

/** Sets the hostname and certificate the dashboard itself is served on. */
export default function UIDomainSettings() {
  const queryClient = useQueryClient()
  const [host, setHost] = useState('')
  const [tls, setTls] = useState(true)
  const [issuer, setIssuer] = useState('')
  const [ingressClass, setIngressClass] = useState('')
  const [confirming, setConfirming] = useState(false)

  const { data, isLoading, error } = useQuery({
    queryKey: ['uiDomain'],
    queryFn: () => api.getUIDomain(),
    // The certificate takes a minute or so to issue after a change.
    refetchInterval: (q) => (q.state.data?.configured && q.state.data.settings.tls && !q.state.data.certReady ? 10000 : false),
  })
  const { data: ssl } = useQuery({ queryKey: ['ssl-providers'], queryFn: api.listSSLProviders, retry: false })

  const current = data?.settings
  useEffect(() => {
    if (!current) return
    setHost(current.host)
    setTls(current.tls)
    setIssuer(current.clusterIssuer)
    setIngressClass(current.ingressClassName)
    // Only when a value changes: this query repeats while a certificate is pending, and
    // must not wipe what is being typed.
  }, [current?.host, current?.tls, current?.clusterIssuer, current?.ingressClassName]) // eslint-disable-line react-hooks/exhaustive-deps

  const save = useMutation({
    mutationFn: () => api.setUIDomain({ host: host.trim(), tls, clusterIssuer: tls ? issuer : '', ingressClassName: ingressClass }),
    onSettled: () => setConfirming(false),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['uiDomain'] })
      queryClient.invalidateQueries({ queryKey: ['dashboardMiddlewares'] })
      queryClient.invalidateQueries({ queryKey: ['networkSettings'] })
    },
  })

  if (isLoading) return <section className="card p-6"><Spinner /></section>
  if (!data || !current) return <section className="card p-6 text-xs text-status-failed">{(error as Error)?.message || 'Could not load the dashboard domain'}</section>

  const changed = !data.configured || host.trim() !== current.host || tls !== current.tls
    || (tls && issuer !== current.clusterIssuer) || ingressClass !== current.ingressClassName
  const providers = ssl?.providers ?? []
  const noIssuer = tls && !issuer && !ssl?.default && !data.certReady
  const classes = data.ingressClasses
  const edit = <T,>(set: (v: T) => void) => (v: T) => { set(v); save.reset(); setConfirming(false) }
  const submit = () => {
    // Nothing is taken away the first time, so there is nothing to confirm.
    if (data.configured && host.trim() !== current.host) setConfirming(true)
    else save.mutate()
  }

  return (
    <section className="card p-6 space-y-5">
      <div>
        <h3 className="section-title">Dashboard Domain</h3>
        <p className="text-xs text-text-tertiary mt-1">
          {data.configured
            ? "The hostname Vesta's own interface is served on. Separate from the domain your apps use."
            : 'Vesta has no hostname yet, so it is only reachable by port-forward. Set one here.'}
        </p>
      </div>

      {classes.length === 0 && (
        <p className="text-xs text-status-degraded">
          This cluster has no ingress controller, and a hostname needs one. Install Traefik or ingress-nginx, then reload this page.
        </p>
      )}

      <form onSubmit={(e) => { e.preventDefault(); submit() }} className="space-y-5">
        <div>
          <label className="label" htmlFor="ui-host">Hostname</label>
          <input
            id="ui-host"
            value={host}
            onChange={(e) => edit(setHost)(e.target.value)}
            placeholder="vesta.example.com"
            spellCheck={false}
            className="input-field font-mono text-sm"
            required
          />
          <p className="text-[11px] text-text-tertiary mt-1">
            {data.addresses.length > 0
              ? <>First point this name at <span className="font-mono text-text-secondary">{data.addresses.join(' or ')}</span> in your DNS.</>
              : 'First point this name at your ingress controller in your DNS.'}
            {' '}Until it resolves, no certificate can be issued.
          </p>
        </div>

        {(classes.length > 1 || (ingressClass && !classes.some((k) => k.name === ingressClass))) && (
          <div>
            <label className="label" htmlFor="ui-class">Ingress class</label>
            <select id="ui-class" value={ingressClass} onChange={(e) => edit(setIngressClass)(e.target.value)} className="input-field text-sm">
              {!current.ingressClassName && <option value="">Use the default</option>}
              {ingressClass && !classes.some((k) => k.name === ingressClass) && <option value={ingressClass}>{ingressClass} (not found)</option>}
              {classes.map((k) => <option key={k.name} value={k.name}>{k.name}{k.default ? ' (cluster default)' : ''}</option>)}
            </select>
          </div>
        )}

        <div className="space-y-2">
          <label className="flex items-center gap-2 text-sm text-text-primary cursor-pointer">
            <input type="checkbox" checked={tls} onChange={(e) => edit(setTls)(e.target.checked)} />
            Serve over HTTPS
          </label>
          {tls && (
            <div className="pl-6">
              <label className="label" htmlFor="ui-issuer">Certificate issuer</label>
              <select id="ui-issuer" value={issuer} onChange={(e) => edit(setIssuer)(e.target.value)} className="input-field text-sm">
                <option value="">Use the instance default</option>
                {issuer && !providers.some((p) => p.name === issuer) && <option value={issuer}>{issuer}</option>}
                {providers.map((p) => (
                  <option key={p.name} value={p.name}>
                    {p.name}{p.isDefault ? ' (default)' : ''}{p.ready ? '' : ' — not ready'}
                  </option>
                ))}
              </select>
              {noIssuer && (
                <p className="text-[11px] text-status-degraded mt-1">
                  There is no default issuer yet. Add one under SSL Certificates below, or turn HTTPS off for now.
                </p>
              )}
            </div>
          )}
        </div>

        {data.configured && current.tls && (
          <div className="flex items-center gap-2 text-[11px]">
            <span className={`w-1.5 h-1.5 rounded-full ${data.certReady ? 'bg-status-running' : 'bg-status-pending'}`} />
            <span className="text-text-tertiary">
              {data.certReady ? 'Certificate issued' : (data.certMessage || 'Certificate pending')}
            </span>
          </div>
        )}

        {confirming ? (
          <div className="bg-surface-1 border border-status-failed/30 rounded-lg p-4 space-y-3" role="alert">
            <p className="text-sm text-text-primary">Move the dashboard to {host.trim()}?</p>
            <p className="text-[11px] text-text-tertiary">
              {current.host} stops working at once. If the new name does not reach your ingress controller, only
              port-forward will until you fix it. Passkeys belong to a hostname, so anyone using one as their second
              step needs a backup code or an authenticator app to sign in at the new one.
            </p>
            <div className="flex gap-3">
              <button type="button" onClick={() => save.mutate()} disabled={save.isPending} className="btn-primary text-xs">
                {save.isPending ? 'Applying…' : 'Move it'}
              </button>
              <button type="button" onClick={() => setConfirming(false)} className="btn-ghost text-xs">Cancel</button>
            </div>
          </div>
        ) : (
          <button type="submit" disabled={!changed || !host.trim() || classes.length === 0 || save.isPending} className="btn-primary text-xs">
            {save.isPending ? 'Applying…' : 'Save'}
          </button>
        )}
      </form>

      {save.isSuccess && (
        <p className="text-xs text-status-running">
          Saved. Vesta will answer at <a href={save.data.url} className="underline underline-offset-4">{save.data.url}</a>
          {save.data.settings.tls ? ' once the certificate is issued, usually within a minute.' : '.'}
        </p>
      )}
      {save.isError && <p className="text-xs text-status-failed">{(save.error as Error).message}</p>}
    </section>
  )
}
