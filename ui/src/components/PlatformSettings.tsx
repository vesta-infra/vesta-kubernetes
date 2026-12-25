import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, type NetworkSettings, type PlatformSettings, type PodSize } from '../lib/api'
import { Spinner } from './ui'

const message = (e: unknown) => (e as Error)?.message || 'Something went wrong'

/** The part of `form` that differs from what is saved, which is all that is sent. */
function changes<T extends object>(form: T, saved: T): Partial<T> {
  const keys = Object.keys(form) as (keyof T)[]
  return Object.fromEntries(keys.filter((k) => JSON.stringify(form[k]) !== JSON.stringify(saved[k])).map((k) => [k, form[k]])) as Partial<T>
}

function Result({ saved, error }: { saved: boolean; error: unknown }) {
  if (error) return <p className="text-xs text-status-failed" role="alert">{message(error)}</p>
  return saved ? <p className="text-xs text-status-running" role="status">Saved.</p> : null
}

type AppDefaults = Pick<PlatformSettings,
  'domain' | 'domainTemplate' | 'ingressClassName' | 'httpsRedirect' | 'registryCredentials' | 'prometheusUrl'>

/** Hostnames, ingress, registry credentials and metrics for every app. */
export function AppDefaultsForm() {
  const { data, error } = useQuery({ queryKey: ['platformSettings'], queryFn: api.getPlatformSettings })
  if (error) return <p className="text-xs text-status-failed">{message(error)}</p>
  if (!data) return <Spinner />
  return <AppDefaultsFields data={data} />
}

function AppDefaultsFields({ data }: { data: PlatformSettings }) {
  const queryClient = useQueryClient()
  const saved: AppDefaults = {
    domain: data.domain, domainTemplate: data.domainTemplate, ingressClassName: data.ingressClassName,
    httpsRedirect: data.httpsRedirect, registryCredentials: data.registryCredentials, prometheusUrl: data.prometheusUrl,
  }
  const [form, setForm] = useState(saved)
  const { data: registries } = useQuery({ queryKey: ['registrySecrets'], queryFn: api.listRegistrySecrets })
  const save = useMutation({
    mutationFn: (body: Partial<AppDefaults>) => api.setPlatformSettings(body),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['platformSettings'] }),
  })
  const set = <K extends keyof AppDefaults>(key: K, value: AppDefaults[K]) => {
    save.reset()
    setForm((prev) => ({ ...prev, [key]: value }))
  }

  const changed = changes(form, saved)
  const hostnamesMove = 'domainTemplate' in changed || ('domain' in changed && form.domainTemplate.includes('{{domain}}'))
  const affected = data.generatedHostnames
  const example = form.domainTemplate
    .split('{{app}}').join('shop').split('{{env}}').join('staging').split('{{domain}}').join(form.domain)
  // Kept even when the list cannot name them: the chart may have set a plain Secret.
  const credentials = [
    ...(registries?.items ?? []).filter((r) => r.scope !== 'project').map((r) => ({ name: r.name, registry: r.registry })),
    ...saved.registryCredentials.filter((n) => !registries?.items?.some((r) => r.name === n)).map((name) => ({ name, registry: '' })),
  ]

  const submit = (e: React.FormEvent) => {
    e.preventDefault()
    if (hostnamesMove && affected.length > 0 &&
      !window.confirm(`These have no domain set on their environment, so their hostname changes within a minute and the old one stops working:\n\n${affected.join('\n')}\n\nContinue?`)) return
    save.mutate(changed)
  }

  return (
    <form onSubmit={submit} className="space-y-5">
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <div>
          <label className="label" htmlFor="pf-domain">Domain</label>
          <input id="pf-domain" value={form.domain} onChange={(e) => set('domain', e.target.value)} className="input-field font-mono text-xs" placeholder="apps.example.com" spellCheck={false} required />
        </div>
        <div>
          <label className="label" htmlFor="pf-template">Hostname pattern</label>
          <input id="pf-template" value={form.domainTemplate} onChange={(e) => set('domainTemplate', e.target.value)} className="input-field font-mono text-xs" placeholder="{{app}}-{{env}}.{{domain}}" spellCheck={false} />
        </div>
      </div>
      <p className="text-[11px] text-text-tertiary !mt-2">
        {form.domainTemplate
          ? <>Environments without a domain of their own get one like <span className="font-mono text-text-secondary break-all">{example}</span>. Point <span className="font-mono text-text-secondary">*.{form.domain}</span> at your ingress controller.</>
          : 'With a pattern, environments without a domain of their own get a hostname automatically. Empty means they get none.'}
      </p>

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
        <div>
          <label className="label" htmlFor="pf-class">Ingress class</label>
          <select id="pf-class" value={form.ingressClassName} onChange={(e) => set('ingressClassName', e.target.value)} className="input-field text-xs">
            <option value="">The cluster's default</option>
            {form.ingressClassName && !data.ingressClasses.some((k) => k.name === form.ingressClassName) && (
              <option value={form.ingressClassName}>{form.ingressClassName} (not found)</option>
            )}
            {data.ingressClasses.map((k) => <option key={k.name} value={k.name}>{k.name}{k.default ? ' (cluster default)' : ''}</option>)}
          </select>
        </div>
        <div>
          <label className="label" htmlFor="pf-redirect">HTTP to HTTPS on Traefik</label>
          <select id="pf-redirect" value={form.httpsRedirect} onChange={(e) => set('httpsRedirect', e.target.value as AppDefaults['httpsRedirect'])} className="input-field text-xs">
            <option value="middleware">Redirected by Vesta, per app</option>
            <option value="none">Already redirected by Traefik itself</option>
          </select>
        </div>
      </div>

      <fieldset>
        <legend className="label">Registry credentials for every app</legend>
        {credentials.length === 0 ? (
          <p className="text-[11px] text-text-tertiary">None to choose from. Add one under Secrets that is not limited to a project.</p>
        ) : (
          <div className="space-y-1.5">
            {credentials.map(({ name, registry }) => (
              <label key={name} className="flex items-center gap-2 text-xs text-text-primary cursor-pointer">
                <input
                  type="checkbox"
                  checked={form.registryCredentials.includes(name)}
                  onChange={(e) => set('registryCredentials', e.target.checked
                    ? [...form.registryCredentials, name]
                    : form.registryCredentials.filter((n) => n !== name))}
                />
                <span className="font-mono">{name}</span>
                {registry && <span className="text-text-tertiary">{registry}</span>}
              </label>
            ))}
          </div>
        )}
      </fieldset>

      <div>
        <label className="label" htmlFor="pf-prometheus">Prometheus address</label>
        <input id="pf-prometheus" value={form.prometheusUrl} onChange={(e) => set('prometheusUrl', e.target.value)} className="input-field font-mono text-xs" placeholder="Found automatically" spellCheck={false} />
      </div>

      {('ingressClassName' in changed || 'httpsRedirect' in changed) && (
        <p className="text-[11px] text-status-degraded">This applies to running apps too, within a minute.</p>
      )}
      <button type="submit" disabled={save.isPending || Object.keys(changed).length === 0} className="btn-primary text-xs">
        {save.isPending ? 'Saving…' : 'Save'}
      </button>
      <Result saved={save.isSuccess} error={save.error} />
    </form>
  )
}

const SIZE_FIELDS = [
  ['name', 'Name', 'small'], ['cpu', 'CPU reserved', '250m'], ['cpuLimit', 'CPU limit', '500m'],
  ['memory', 'Memory reserved', '256Mi'], ['memoryLimit', 'Memory limit', '512Mi'],
] as const

/** The resource sizes apps and add-ons choose from. */
export function PodSizesForm() {
  const { data, error } = useQuery({ queryKey: ['podSizes'], queryFn: api.listPodSizes })
  if (error) return <p className="text-xs text-status-failed">{message(error)}</p>
  if (!data) return <Spinner />
  return <PodSizesFields saved={data.items.map((s) => ({
    name: s.name, cpu: s.cpu ?? '', cpuLimit: s.cpuLimit ?? '', memory: s.memory ?? '', memoryLimit: s.memoryLimit ?? '',
  }))} />
}

function PodSizesFields({ saved }: { saved: PodSize[] }) {
  const queryClient = useQueryClient()
  const [sizes, setSizes] = useState(saved)
  const save = useMutation({
    mutationFn: () => api.setPlatformSettings({ podSizes: sizes.map((s) =>
      Object.fromEntries(Object.entries(s).map(([k, v]) => [k, v.trim()])) as PodSize) }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['podSizes'] }),
  })
  const update = (next: PodSize[]) => { save.reset(); setSizes(next) }
  const dirty = JSON.stringify(sizes) !== JSON.stringify(saved)

  return (
    <form onSubmit={(e) => { e.preventDefault(); save.mutate() }} className="space-y-3">
      <div className="overflow-x-auto">
        <table className="w-full min-w-[560px] text-xs">
          <thead>
            <tr>{SIZE_FIELDS.map(([key, label]) => <th key={key} className="text-left font-normal"><span className="label">{label}</span></th>)}<th /></tr>
          </thead>
          <tbody>
            {sizes.map((size, i) => (
              <tr key={i}>
                {SIZE_FIELDS.map(([key, label, example]) => (
                  <td key={key} className="pr-2 pb-2">
                    <input
                      aria-label={`${label}, size ${i + 1}`}
                      value={size[key]}
                      onChange={(e) => update(sizes.map((s, j) => (j === i ? { ...s, [key]: e.target.value } : s)))}
                      placeholder={example}
                      spellCheck={false}
                      required
                      className="input-field font-mono text-xs"
                    />
                  </td>
                ))}
                <td className="pb-2">
                  <button type="button" onClick={() => update(sizes.filter((_, j) => j !== i))} disabled={sizes.length === 1} className="btn-ghost text-[11px]" aria-label={`Remove ${size.name || 'this size'}`}>
                    Remove
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {dirty && <p className="text-[11px] text-status-degraded">Apps on a size whose numbers you change restart with the new ones within a minute.</p>}
      <div className="flex gap-3">
        <button type="submit" disabled={!dirty || save.isPending} className="btn-primary text-xs">{save.isPending ? 'Saving…' : 'Save'}</button>
        <button type="button" onClick={() => update([...sizes, { name: '', cpu: '', cpuLimit: '', memory: '', memoryLimit: '' }])} className="btn-ghost text-xs">Add a size</button>
      </div>
      <Result saved={save.isSuccess && !dirty} error={save.error} />
    </form>
  )
}

const lines = (list: string[]) => list.join('\n')
const parse = (text: string) => text.split(/[\s,]+/).filter(Boolean)

/** How Vesta itself is reached: email links, client addresses and browser origins. */
export function NetworkForm() {
  const { data, error } = useQuery({ queryKey: ['networkSettings'], queryFn: api.getNetworkSettings })
  if (error) return <p className="text-xs text-status-failed">{message(error)}</p>
  if (!data) return <Spinner />
  return <NetworkFields data={data} />
}

function NetworkFields({ data }: { data: NetworkSettings }) {
  const queryClient = useQueryClient()
  const [publicUrl, setPublicUrl] = useState(data.publicUrl)
  const [proxies, setProxies] = useState(lines(data.trustedProxies))
  const [origins, setOrigins] = useState(lines(data.allowedOrigins))
  // Setting the dashboard's domain, on another tab, moves this along.
  useEffect(() => setPublicUrl(data.publicUrl), [data.publicUrl])
  const save = useMutation({
    mutationFn: api.setNetworkSettings,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['networkSettings'] }),
  })

  const changed = changes(
    { publicUrl: publicUrl.trim(), trustedProxies: parse(proxies), allowedOrigins: parse(origins) },
    { publicUrl: data.publicUrl, trustedProxies: data.trustedProxies, allowedOrigins: data.allowedOrigins },
  )
  const { address, connection, forwardedFor } = data.request

  return (
    <form onSubmit={(e) => { e.preventDefault(); save.mutate(changed) }} className="space-y-5">
      <div>
        <label className="label" htmlFor="net-url">Public address</label>
        <input id="net-url" value={publicUrl} onChange={(e) => { save.reset(); setPublicUrl(e.target.value) }} className="input-field font-mono text-xs" placeholder="https://vesta.example.com" spellCheck={false} />
        <p className="text-[11px] text-text-tertiary mt-1">
          Used for links in emails. {publicUrl ? '' : 'Until it is set, invites have no link. '}Setting the dashboard domain fills this in.
        </p>
      </div>
      <div>
        <label className="label" htmlFor="net-proxies">Trusted proxies</label>
        <textarea id="net-proxies" value={proxies} onChange={(e) => { save.reset(); setProxies(e.target.value) }} rows={2} className="input-field font-mono text-xs" placeholder="10.42.0.0/16" spellCheck={false} />
        <p className="text-[11px] text-text-tertiary mt-1">
          Whose word to take for a visitor's address, which the audit log records. This is usually your cluster's pod network. Only list
          addresses you control: a trusted one can claim to be anybody.
        </p>
        <p className="text-[11px] text-text-secondary mt-2 break-words">
          You are recorded as <span className="font-mono text-text-primary">{address}</span>. The request came
          from <span className="font-mono">{connection}</span>
          {forwardedFor ? <>, on behalf of <span className="font-mono">{forwardedFor}</span></> : ' directly'}.
        </p>
      </div>
      <div>
        <label className="label" htmlFor="net-origins">Other allowed origins</label>
        <textarea id="net-origins" value={origins} onChange={(e) => { save.reset(); setOrigins(e.target.value) }} rows={2} className="input-field font-mono text-xs" placeholder="https://vesta-internal.example.com" spellCheck={false} />
        <p className="text-[11px] text-text-tertiary mt-1">
          Other addresses the dashboard is opened from, for live logs and terminals. Once any is listed, passkeys also work only there and on the
          public address.
        </p>
      </div>
      <button type="submit" disabled={save.isPending || Object.keys(changed).length === 0} className="btn-primary text-xs">
        {save.isPending ? 'Saving…' : 'Save'}
      </button>
      <Result saved={save.isSuccess && Object.keys(changed).length === 0} error={save.error} />
    </form>
  )
}
