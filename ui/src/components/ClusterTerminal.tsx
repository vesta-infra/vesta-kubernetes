import { useEffect, useRef, useState } from 'react'
import { api } from '../lib/api'
import { openSocket } from '../lib/socket'

/**
 * A shell with kubectl, running in its own pod as the cluster-wide account.
 *
 * Mounted only once cluster access is unlocked. Closing it closes the connection, and the
 * server removes the pod.
 */
export default function ClusterTerminal({ unlock }: { unlock: string }) {
  const box = useRef<HTMLDivElement>(null)
  const [error, setError] = useState('')
  const [attempt, setAttempt] = useState(0)
  const [ended, setEnded] = useState(false)

  useEffect(() => {
    let closed = false
    const cleanup: (() => void)[] = []
    setError(''); setEnded(false)

    const start = async () => {
      const [{ Terminal }, { FitAddon }] = await Promise.all([import('@xterm/xterm'), import('@xterm/addon-fit')])
      // Checked before creating the pod: React mounts twice in development, and leaving
      // early must not leave a pod behind.
      if (closed || !box.current) return
      const { pod } = await api.createClusterTerminal(unlock)
      const params = new URLSearchParams({ pod })
      const ws = openSocket(`/api/v1/cluster/terminal/ws?${params}`)
      cleanup.push(() => ws.close())
      if (closed || !box.current) {
        // Connect anyway, then hang up: that is what removes the pod.
        ws.onopen = () => ws.close()
        cleanup.pop()
        return
      }

      const term = new Terminal({
        cursorBlink: true,
        fontSize: 13,
        fontFamily: "'JetBrains Mono', 'Fira Code', monospace",
        theme: { background: '#000000', foreground: '#E5E5E5', cursor: '#FF9500', selectionBackground: 'rgba(255, 149, 0, 0.28)' },
      })
      const fit = new FitAddon()
      term.loadAddon(fit)
      term.open(box.current)
      fit.fit()
      cleanup.push(() => term.dispose())

      const send = (msg: object) => { if (ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify(msg)) }
      const resize = () => send({ type: 'resize', cols: term.cols, rows: term.rows })
      ws.onopen = () => { resize(); term.focus() }
      ws.onclose = () => { if (!closed) setEnded(true) }
      ws.onmessage = (e) => {
        const msg = JSON.parse(e.data)
        if (msg.type === 'output') term.write(msg.data)
        else if (msg.type === 'error') setError(msg.message)
      }
      term.onData((data) => send({ type: 'input', data }))
      term.onResize(resize)
      const observer = new ResizeObserver(() => fit.fit())
      observer.observe(box.current)
      cleanup.push(() => observer.disconnect())
    }
    start().catch((e) => { if (!closed) { setError(e.message); setEnded(true) } })
    return () => { closed = true; cleanup.reverse().forEach((f) => f()) }
  }, [unlock, attempt])

  return (
    <div className="space-y-3">
      {error && <p role="alert" className="text-meta text-status-failed">{error}</p>}
      <div ref={box} className="border border-border rounded-lg overflow-hidden bg-black p-2 h-[60vh]" />
      <div className="flex items-center justify-between gap-3">
        <p className="text-meta text-text-tertiary">Full admin rights on the whole cluster. Closes after 4 hours, and files in it are not kept.</p>
        {ended && <button type="button" className="btn-secondary text-xs" onClick={() => setAttempt((n) => n + 1)}>Start again</button>}
      </div>
    </div>
  )
}
