import { useEffect, useState } from 'react'
import { api, timeAgo, type NewsResponse } from './api'

// Latest headlines for one stock, loaded when the panel opens.
export default function NewsPanel({ instrumentId, symbol }: { instrumentId: string; symbol: string }) {
  const [data, setData] = useState<NewsResponse | null>(null)
  const [error, setError] = useState('')

  useEffect(() => {
    let live = true
    api<NewsResponse>(`/api/news?instrument_id=${encodeURIComponent(instrumentId)}`)
      .then((d) => live && setData(d))
      .catch((err) => live && setError(err.message))
    return () => {
      live = false
    }
  }, [instrumentId])

  if (error) return <p className="error">{error}</p>
  if (!data) return <p className="muted small">Loading news…</p>
  if (!data.available) return <p className="muted small">No news source for {symbol}.</p>
  if (data.items.length === 0) return <p className="muted small">No {symbol} news in the past week.</p>

  return (
    <div className="news">
      <ul>
        {data.items.map((n) => (
          <li key={n.url} className={n.big ? 'big' : ''}>
            {n.big && <span className="badge news-tag">Big news</span>}
            <a href={n.url} target="_blank" rel="noopener noreferrer">
              {n.headline}
            </a>
            <div className="muted small">
              {n.source} · {timeAgo(n.published_at)}
            </div>
          </li>
        ))}
      </ul>
      <p className="muted small">Past week, via {data.source}.</p>
    </div>
  )
}
