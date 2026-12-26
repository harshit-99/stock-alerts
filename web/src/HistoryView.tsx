import { useEffect, useState } from 'react'
import { api, formatDateTime, type AlertItem } from './api'

const statusLabel: Record<string, string> = {
  sent: 'sent',
  pending: 'sending',
  failed: 'failed',
  suppressed: 'quiet hours',
}

export default function HistoryView() {
  const [alerts, setAlerts] = useState<AlertItem[] | null>(null)
  const [error, setError] = useState('')

  useEffect(() => {
    const load = () =>
      api<AlertItem[]>('/api/alerts')
        .then(setAlerts)
        .catch((err) => setError(err.message))
    load()
    const t = setInterval(load, 10000)
    return () => clearInterval(t)
  }, [])

  if (!alerts) return <p className="muted">{error || 'Loading history…'}</p>

  return (
    <section className="card">
      <h2>Alert history</h2>
      {alerts.length === 0 ? (
        <p className="muted">No alerts have fired yet.</p>
      ) : (
        <ul className="history">
          {alerts.map((a) => (
            <li key={a.id}>
              <div className="history-head">
                <strong className="down">{a.title}</strong>
                <span className="muted small">{formatDateTime(a.created_at)}</span>
              </div>
              <div>{a.body}</div>
              <div className="deliveries">
                {a.deliveries.length === 0 && <span className="tag">not delivered: no channel set up</span>}
                {a.deliveries.map((d, i) => (
                  <span key={i} className={`tag ${d.status}`} title={d.error}>
                    {d.channel === 'push' ? 'Push' : 'Telegram'}: {statusLabel[d.status] ?? d.status}
                  </span>
                ))}
              </div>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}
