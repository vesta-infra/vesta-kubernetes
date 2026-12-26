import { useQuery } from '@tanstack/react-query'
import { api, type AppCertificate } from '../lib/api'
import { Icon } from './ui/Icon'

const STATES: Record<AppCertificate['state'], { label: string; tone: string; icon: 'lock' | 'clock' | 'alert' }> = {
  issued: { label: 'Certificate active', tone: 'text-status-running', icon: 'lock' },
  expiring: { label: 'Certificate expiring', tone: 'text-status-pending', icon: 'alert' },
  pending: { label: 'Certificate not issued yet', tone: 'text-status-pending', icon: 'clock' },
  failed: { label: 'Certificate problem', tone: 'text-status-failed', icon: 'alert' },
  expired: { label: 'Certificate expired', tone: 'text-status-failed', icon: 'alert' },
  unmanaged: { label: 'TLS managed outside Vesta', tone: 'text-text-secondary', icon: 'lock' },
}

function day(iso: string): string {
  return new Date(iso).toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: 'numeric' })
}

/** Whether each of an environment's certificates exists, until when, and if not, why. */
export default function CertificateStatus({ appId, environment }: { appId: string; environment: string }) {
  const { data, error, isLoading } = useQuery({
    queryKey: ['appCertificates', appId],
    queryFn: () => api.getAppCertificates(appId),
    // Quick while one is on its way, so it turns green on its own; slow once settled.
    refetchInterval: (query) =>
      query.state.data?.items.every((c) => c.state === 'issued' || c.state === 'unmanaged') && query.state.data.items.length > 0
        ? 300000 : 10000,
  })

  if (isLoading) return <p className="text-meta text-text-tertiary">Checking certificate…</p>
  if (error) return <p className="text-meta text-status-failed">Could not check the certificate: {(error as Error).message}</p>

  const certs = (data?.items ?? []).filter((c) => c.environment === environment)
  if (certs.length === 0) {
    return <p className="text-meta text-text-tertiary">TLS is on. The certificate is requested once the domain is set up.</p>
  }

  return (
    <ul className="space-y-1.5">
      {certs.map((cert) => {
        const state = STATES[cert.state]
        return (
          <li key={cert.hosts.join()} className="text-meta">
            <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
              <span className={`inline-flex items-center gap-1 ${state.tone}`}><Icon name={state.icon} size={12} />{state.label}</span>
              {certs.length > 1 && <span className="font-mono text-[12px] text-text-tertiary">{cert.hosts.join(', ')}</span>}
              {cert.issuer && <span className="text-text-tertiary">{cert.issuer}</span>}
              {cert.issuedAt && <span className="text-text-tertiary" title={new Date(cert.issuedAt).toLocaleString()}>issued {day(cert.issuedAt)}</span>}
              {cert.expiresAt && <span className="text-text-tertiary" title={new Date(cert.expiresAt).toLocaleString()}>expires {day(cert.expiresAt)}</span>}
            </div>
            {cert.message && <p className="mt-0.5 text-text-secondary leading-relaxed break-words">{cert.message}</p>}
          </li>
        )
      })}
    </ul>
  )
}
