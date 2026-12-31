import { useCallback, useEffect, useState } from 'react'
import { api, changePct, earningsDetail, formatPrice, timeAgo, type Dashboard, type FeedStatus, type Market, type WatchItem } from './api'
import AddInstrument from './AddInstrument'
import ChartLink from './ChartLink'
import NewsPanel from './NewsPanel'

const REFRESH_MS = 5000

const feedNames: Record<string, string> = {
  upstox: 'Upstox (Indian prices and US indices)',
  finnhub: 'Finnhub (US stocks)',
}

function feedProblem(f: FeedStatus): string | null {
  const name = feedNames[f.provider] ?? f.provider
  switch (f.state) {
    case 'not_configured':
      return `${name}: API key not set, so these prices are unavailable.`
    case 'auth_error':
      return `${name} rejected the API key. Replace it to resume prices and alerts.`
    case 'down':
      return `${name} is not responding, so alerts are paused. ${f.message}`
    default:
      return null
  }
}

export default function DashboardView() {
  const [data, setData] = useState<Dashboard | null>(null)
  const [error, setError] = useState('')

  const load = useCallback(async () => {
    try {
      setData(await api<Dashboard>('/api/dashboard'))
      setError('')
    } catch (err) {
      setError((err as Error).message)
    }
  }, [])

  useEffect(() => {
    load()
    const t = setInterval(() => {
      if (document.visibilityState === 'visible') load()
    }, REFRESH_MS)
    const onVisible = () => document.visibilityState === 'visible' && load()
    document.addEventListener('visibilitychange', onVisible)
    return () => {
      clearInterval(t)
      document.removeEventListener('visibilitychange', onVisible)
    }
  }, [load])

  const remove = async (item: WatchItem) => {
    if (!confirm(`Remove ${item.symbol}? Its alerts will be deleted too.`)) return
    await api(`/api/watchlist?instrument_id=${encodeURIComponent(item.id)}`, { method: 'DELETE' })
    load()
  }

  const simulate = async (item: WatchItem, pct: number) => {
    await api('/api/dev/price', { method: 'POST', body: { instrument_id: item.id, change_pct: pct } })
    setTimeout(load, 600)
  }

  if (!data) return <p className="muted">{error || 'Loading prices…'}</p>

  const problems = data.feeds.map(feedProblem).filter(Boolean) as string[]
  const markets: { id: Market; label: string }[] = [
    { id: 'IN', label: 'India' },
    { id: 'US', label: 'United States' },
  ]

  return (
    <div className="stack">
      {data.fake_mode && (
        <div className="banner info">Test mode: prices are simulated. Use the drop buttons to trigger alerts.</div>
      )}
      {problems.map((p) => (
        <div key={p} className="banner warn" role="status">
          {p}
        </div>
      ))}
      {error && <div className="banner warn">Could not refresh: {error}</div>}

      <AddInstrument onAdded={load} />

      {markets.map((m) => {
        const items = data.items.filter((i) => i.market === m.id)
        return (
          <section key={m.id} className="card">
            <div className="section-head">
              <h2>{m.label}</h2>
              <span className={`pill ${data.markets[m.id] ? 'open' : ''}`}>{data.markets[m.id] ? 'Market open' : 'Market closed'}</span>
            </div>
            {items.length === 0 ? (
              <p className="muted">Nothing here yet. Search above to add {m.id === 'IN' ? 'Indian' : 'US'} stocks or indices.</p>
            ) : (
              <table className="quotes">
                <thead>
                  <tr>
                    <th>Name</th>
                    <th className="num">Price</th>
                    <th className="num">Change</th>
                    <th className="num hide-sm">Day high</th>
                    <th className="num hide-sm">Updated</th>
                    <th aria-label="Actions" />
                  </tr>
                </thead>
                <tbody>
                  {items.map((item) => (
                    <QuoteRow
                      key={item.id}
                      item={item}
                      now={data.server_time}
                      fake={data.fake_mode}
                      onRemove={() => remove(item)}
                      onSimulate={(pct) => simulate(item, pct)}
                    />
                  ))}
                </tbody>
              </table>
            )}
          </section>
        )
      })}
    </div>
  )
}

function QuoteRow(props: {
  item: WatchItem
  now: number
  fake: boolean
  onRemove: () => void
  onSimulate: (pct: number) => void
}) {
  const { item, now, fake } = props
  const [showNews, setShowNews] = useState(false)
  const q = item.quote
  const pct = changePct(q)
  const dir = pct === null ? '' : pct < 0 ? 'down' : pct > 0 ? 'up' : ''
  const drop = item.kind === 'index' ? -1.5 : -3.5
  return (
    <>
      <tr className={showNews ? 'has-news' : ''}>
        <td>
          <div>
            <ChartLink item={item} />
            {item.earnings_tomorrow && (
              <span className="badge earnings" title={earningsDetail(item.earnings_tomorrow)}>
                Earnings tomorrow
              </span>
            )}
          </div>
          <div className="muted name">{item.name}</div>
        </td>
        <td className="num">{q ? formatPrice(item, q.price) : '—'}</td>
        <td className={`num ${dir}`}>
          {q && pct !== null ? (
            <>
              {pct > 0 ? '+' : ''}
              {pct.toFixed(2)}%
              <div className="muted small">
                {q.price - q.prev_close > 0 ? '+' : ''}
                {formatPrice({ ...item, kind: 'index' }, q.price - q.prev_close)}
              </div>
            </>
          ) : (
            '—'
          )}
        </td>
        <td className="num hide-sm">{q && q.day_high > 0 ? formatPrice(item, q.day_high) : '—'}</td>
        <td className="num hide-sm muted small">{q ? timeAgo(q.fetched_at, now) : 'waiting'}</td>
        <td className="actions">
          {fake && (
            <>
              <button className="small" onClick={() => props.onSimulate(drop)} title="Simulate a drop">
                {drop}%
              </button>
              <button className="small" onClick={() => props.onSimulate(-drop)} title="Simulate a rise">
                +{-drop}%
              </button>
              <button className="small" onClick={() => props.onSimulate(0)} title="Back to previous close">
                Reset
              </button>
            </>
          )}
          {item.kind === 'stock' && (
            <button
              className={`small${item.big_news ? ' news-big' : ''}`}
              onClick={() => setShowNews(!showNews)}
              aria-expanded={showNews}
              aria-label={item.big_news ? `${item.symbol} news: big news today` : `${item.symbol} news`}
              title={item.big_news ? `Big news: ${item.big_news.headline}` : `Latest ${item.symbol} news`}
            >
              News
            </button>
          )}
          <button className="icon" onClick={props.onRemove} aria-label={`Remove ${item.symbol}`} title="Remove">
            ×
          </button>
        </td>
      </tr>
      {showNews && (
        <tr className="news-row">
          <td colSpan={6}>
            <NewsPanel instrumentId={item.id} symbol={item.symbol} />
          </td>
        </tr>
      )}
    </>
  )
}
