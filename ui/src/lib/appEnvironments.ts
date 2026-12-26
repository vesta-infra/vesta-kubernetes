// Turning the app edit form back into spec.environments.
//
// The form shows only some of what an environment holds, and saving replaces the whole list.
// So a save starts from the stored environment and writes only what was edited; anything the
// form does not show, such as rate limits, goes back as it was.

// The cert-manager annotation that used to be the only way to pick an issuer. It is now
// owned by the provider selector: the operator stamps it last, so a copy left in the raw
// annotation map would be silently ignored rather than honoured.
export const CLUSTER_ISSUER_ANNOTATION = 'cert-manager.io/cluster-issuer'

export interface EnvironmentForm {
  replicas: number
  podSize: string
  autoscaleEnabled: boolean
  minReplicas: number
  maxReplicas: number
  targetCPU: number
  imageRepo: string
  imageTag: string
  cpuRequest: string
  cpuLimit: string
  memoryRequest: string
  memoryLimit: string
  domains: string[]
  tls: boolean
  clusterIssuer: string
  redirectDomains: string[]
  redirectTarget: string
  domainPorts: Record<string, string>
  domainPortsTouched: boolean
}

// Fields the API keeps when a save leaves them out. They are left out unless edited, so a
// middleware attached or a tag deployed since the page loaded is not undone.
const KEPT_BY_API = ['clusterIssuer', 'tlsSecretName', 'tlsMode', 'middlewares', 'domainPorts']

// Sets key, or removes it when there is no value.
function put(target: any, key: string, value: any) {
  if (value === '' || value == null || (typeof value === 'object' && Object.keys(value).length === 0)) delete target[key]
  else target[key] = value
}

/**
 * stored is the environment as the app has it now, loaded the form as it was first shown,
 * and form the form as it is being saved.
 */
export function environmentToSave(stored: any, loaded: EnvironmentForm, form: EnvironmentForm): any {
  const edited = (...keys: (keyof EnvironmentForm)[]) =>
    keys.some(k => JSON.stringify(loaded[k]) !== JSON.stringify(form[k]))
  const env: any = { ...stored }

  if (edited('replicas')) env.replicas = form.replicas

  if (edited('autoscaleEnabled', 'minReplicas', 'maxReplicas', 'targetCPU')) {
    if (form.autoscaleEnabled) {
      const metrics: any[] = stored.autoscale?.metrics || []
      const cpu = { type: 'cpu', targetAverageUtilization: form.targetCPU }
      env.autoscale = {
        ...stored.autoscale,
        enabled: true,
        minReplicas: form.minReplicas,
        maxReplicas: form.maxReplicas,
        metrics: metrics.some(m => m.type === 'cpu')
          ? metrics.map(m => (m.type === 'cpu' ? { ...m, ...cpu } : m))
          : metrics.length === 0 || edited('targetCPU') ? [...metrics, cpu] : metrics,
      }
    } else if (stored.autoscale) {
      env.autoscale = { ...stored.autoscale, enabled: false }
    }
  }

  if (edited('podSize', 'cpuRequest', 'cpuLimit', 'memoryRequest', 'memoryLimit')) {
    const { size: _size, requests, limits, ...rest } = stored.resources || {}
    const resources: any = { ...rest }
    if (form.podSize) {
      resources.size = form.podSize
    } else {
      const withForm = (existing: any, cpu: string, memory: string) => {
        const out = { ...existing }
        put(out, 'cpu', cpu)
        put(out, 'memory', memory)
        return out
      }
      put(resources, 'requests', withForm(requests, form.cpuRequest, form.memoryRequest))
      put(resources, 'limits', withForm(limits, form.cpuLimit, form.memoryLimit))
    }
    put(env, 'resources', resources)
  }

  delete env.image
  if (edited('imageRepo', 'imageTag')) {
    const image = { ...stored.image }
    if (edited('imageRepo')) put(image, 'repository', form.imageRepo)
    if (edited('imageTag')) put(image, 'tag', form.imageTag)
    // Null clears the override; leaving the key out would keep it.
    env.image = Object.keys(image).length > 0 ? image : null
  }

  const ingress: any = { ...stored.ingress }
  for (const key of KEPT_BY_API) delete ingress[key]
  const domains = form.domains.map(d => d.trim()).filter(Boolean)
  if (edited('domains')) {
    delete ingress.domain // the older field for a single one
    put(ingress, 'domains', domains)
  }
  if (edited('domainPorts') || form.domainPortsTouched) {
    // Only the listed domains, so a removed or renamed one leaves no stale entry behind.
    // Null clears the map, so every domain is back on the default port.
    const ports = Object.fromEntries(form.domains
      .map(d => [d.trim(), form.domainPorts[d] || ''])
      .filter(([d, port]) => d && port))
    ingress.domainPorts = Object.keys(ports).length > 0 ? ports : null
  }
  if (edited('tls')) ingress.tls = form.tls
  if (edited('clusterIssuer')) {
    // Null means "inherit the app-level provider".
    ingress.clusterIssuer = form.clusterIssuer || null
    if (ingress.annotations) {
      const { [CLUSTER_ISSUER_ANNOTATION]: _legacy, ...annotations } = ingress.annotations
      put(ingress, 'annotations', annotations)
    }
  }
  if (edited('redirectDomains')) put(ingress, 'redirectDomains', form.redirectDomains.map(d => d.trim()).filter(Boolean))
  if (edited('redirectTarget')) put(ingress, 'redirectTarget', form.redirectTarget.trim())
  // An empty one is still sent when there was one: that is what the API adds the fields it
  // keeps to.
  if (stored.ingress || Object.keys(ingress).length > 0) env.ingress = ingress
  else delete env.ingress

  return env
}
