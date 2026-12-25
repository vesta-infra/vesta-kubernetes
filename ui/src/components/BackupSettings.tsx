import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, type RestoreResult, type VestaBackup } from '../lib/api'
import RevealableInput from './RevealableInput'

const MIN_PASSPHRASE = 12

export function CreateBackup() {
  const [passphrase, setPassphrase] = useState('')
  const [again, setAgain] = useState('')

  const create = useMutation({
    mutationFn: () => api.createBackup(passphrase),
    onSuccess: (file) => {
      const url = URL.createObjectURL(new Blob([JSON.stringify(file)], { type: 'application/json' }))
      const link = document.createElement('a')
      link.href = url
      link.download = `vesta-backup-${file.createdAt.slice(0, 16).replace(/[:T]/g, '-')}.json`
      link.click()
      URL.revokeObjectURL(url)
      setPassphrase('')
      setAgain('')
    },
  })

  const short = passphrase.length > 0 && passphrase.length < MIN_PASSPHRASE
  const mismatch = again.length > 0 && again !== passphrase

  return (
    <form className="card p-5 space-y-4" onSubmit={e => { e.preventDefault(); create.mutate() }}>
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label className="label" htmlFor="backup-passphrase">Passphrase</label>
          <RevealableInput id="backup-passphrase" type="password" autoComplete="new-password" className="input-field text-xs font-mono"
            value={passphrase} onChange={e => setPassphrase(e.target.value)} />
        </div>
        <div>
          <label className="label" htmlFor="backup-passphrase-again">Passphrase again</label>
          <RevealableInput id="backup-passphrase-again" type="password" autoComplete="new-password" className="input-field text-xs font-mono"
            value={again} onChange={e => setAgain(e.target.value)} />
        </div>
      </div>
      {short && <p className="text-xs text-status-failed">Use at least {MIN_PASSPHRASE} characters.</p>}
      {mismatch && <p className="text-xs text-status-failed">The passphrases do not match.</p>}
      <p className="text-xs text-text-tertiary">
        The file cannot be opened without the passphrase, and nobody can recover it. The data inside add-ons and volumes is not included.
      </p>
      <button type="submit" className="btn-primary text-xs" disabled={create.isPending || passphrase.length < MIN_PASSPHRASE || again !== passphrase}>
        {create.isPending ? 'Creating...' : 'Download backup'}
      </button>
      {create.isError && <p className="text-xs text-status-failed">{(create.error as Error).message}</p>}
      {create.isSuccess && <p className="text-xs text-status-running">Backup downloaded. Store it outside this cluster.</p>}
    </form>
  )
}

export function RestoreBackup() {
  const queryClient = useQueryClient()
  const [file, setFile] = useState<VestaBackup | null>(null)
  const [fileError, setFileError] = useState('')
  const [passphrase, setPassphrase] = useState('')
  const [startApps, setStartApps] = useState(false)

  const { data: status } = useQuery({ queryKey: ['backupStatus'], queryFn: api.getBackupStatus })

  const check = useMutation({ mutationFn: () => api.restoreBackup({ backup: file!, passphrase, startApps, preview: true }) })
  const restore = useMutation({
    mutationFn: () => api.restoreBackup({ backup: file!, passphrase, startApps, preview: false }),
    onSuccess: () => { check.reset(); queryClient.invalidateQueries() },
  })
  const start = useMutation({ mutationFn: api.startRestoredApps, onSuccess: () => queryClient.invalidateQueries() })
  const changed = () => { check.reset(); restore.reset() }

  const choose = async (f?: File) => {
    changed()
    setFile(null)
    setFileError('')
    if (!f) return
    try {
      const parsed = JSON.parse(await f.text())
      if (!parsed.vestaBackup) throw new Error()
      setFile(parsed)
    } catch {
      setFileError('This is not a Vesta backup file.')
    }
  }

  const result = restore.data || check.data
  const error = (restore.error || check.error) as Error | null
  const waiting = status?.waitingApps || []

  return (
    <div className="card p-5 space-y-4">
      {waiting.length > 0 && (
        <div className="bg-surface-3 rounded-lg p-3 space-y-2">
          <p className="text-xs text-text-primary">
            {waiting.length} restored {waiting.length === 1 ? 'app is' : 'apps are'} stopped: {waiting.join(', ')}. Load your data first, then start them.
          </p>
          <button className="btn-outline text-xs" disabled={start.isPending} onClick={() => start.mutate()}>
            {start.isPending ? 'Starting...' : 'Start restored apps'}
          </button>
        </div>
      )}
      {start.isError && <p className="text-xs text-status-failed">{(start.error as Error).message}</p>}
      {start.data?.failed.map(f => <p key={f.object} className="text-xs text-status-failed">{f.object}: {f.error}</p>)}

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label className="label" htmlFor="restore-file">Backup file</label>
          <input id="restore-file" type="file" accept=".json,application/json" className="block w-full text-xs text-text-secondary py-2" onChange={e => choose(e.target.files?.[0])} />
        </div>
        <div>
          <label className="label" htmlFor="restore-passphrase">Passphrase</label>
          <RevealableInput id="restore-passphrase" type="password" autoComplete="off" className="input-field text-xs font-mono"
            value={passphrase} onChange={e => { setPassphrase(e.target.value); changed() }} />
        </div>
      </div>
      {fileError && <p className="text-xs text-status-failed">{fileError}</p>}

      <label className="flex items-start gap-2 text-xs text-text-secondary">
        <input type="checkbox" className="mt-0.5" checked={startApps} onChange={e => { setStartApps(e.target.checked); changed() }} />
        <span>
          Start apps straight away. Otherwise they come back stopped, so you can load your databases first. Leave this off while the old cluster is
          still running, or both will do the same work.
        </span>
      </label>

      <button className="btn-outline text-xs" disabled={!file || !passphrase || check.isPending || restore.isPending} onClick={() => { restore.reset(); check.mutate() }}>
        {check.isPending ? 'Checking...' : 'Check backup'}
      </button>
      {error && <p className="text-xs text-status-failed">{error.message}</p>}

      {result && <Report result={result} />}
      {check.data && (
        <button className="btn-primary text-xs" disabled={restore.isPending} onClick={() => restore.mutate()}>
          {restore.isPending ? 'Restoring...' : 'Restore'}
        </button>
      )}
    </div>
  )
}

function Report({ result }: { result: RestoreResult }) {
  return (
    <div className="space-y-3">
      <p className="text-xs text-text-secondary">
        {result.preview
          ? `This backup is from ${new Date(result.createdAt).toLocaleString()}. Nothing has been changed yet, and what is already here will be left alone.`
          : result.failed.length > 0 ? 'Restored in part. Fix the problems below and restore again; what is done will be skipped.' : 'Restored.'}
      </p>
      <div className="overflow-x-auto">
        <table className="w-full text-xs">
          <thead>
            <tr className="text-left text-text-tertiary">
              <th className="py-1 font-normal">Item</th>
              <th className="py-1 font-normal text-right">{result.preview ? 'To add' : 'Added'}</th>
              <th className="py-1 font-normal text-right">Already here</th>
            </tr>
          </thead>
          <tbody>
            {result.items.map(i => (
              <tr key={i.name} className="border-t border-border-subtle">
                <td className="py-1 text-text-secondary">{i.name}</td>
                <td className="py-1 text-right font-mono">{i.created}</td>
                <td className="py-1 text-right font-mono text-text-tertiary">{i.existing}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {result.warnings.map(w => <p key={w} className="text-xs text-text-primary bg-surface-3 rounded-lg p-2">{w}</p>)}
      {result.failed.map(f => <p key={f.object} className="text-xs text-status-failed break-words">{f.object}: {f.error}</p>)}
    </div>
  )
}
