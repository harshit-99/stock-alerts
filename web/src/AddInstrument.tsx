import { useEffect, useRef, useState } from 'react'
import { api, type Instrument, type Market } from './api'

// Search box that adds a stock or index to the watchlist.
export default function AddInstrument({ onAdded }: { onAdded: () => void }) {
  const [q, setQ] = useState('')
  const [market, setMarket] = useState<'' | Market>('')
  const [results, setResults] = useState<Instrument[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [withAlert, setWithAlert] = useState(true)
  const seq = useRef(0)

  useEffect(() => {
    const query = q.trim()
    if (!query) return
    const id = ++seq.current
    const t = setTimeout(async () => {
      setLoading(true)
      try {
        const res = await api<Instrument[]>(`/api/instruments/search?q=${encodeURIComponent(query)}&market=${market}`)
        if (id === seq.current) setResults(res)
      } catch (err) {
        if (id === seq.current) setError((err as Error).message)
      } finally {
        if (id === seq.current) setLoading(false)
      }
    }, 300)
    return () => clearTimeout(t)
  }, [q, market])

  const add = async (ins: Instrument) => {
    setError('')
    try {
      await api('/api/watchlist', { method: 'POST', body: { instrument_id: ins.id, default_alert: withAlert } })
      setQ('')
      setResults([])
      onAdded()
    } catch (err) {
      setError((err as Error).message)
    }
  }

  return (
    <section className="card add">
      <div className="add-row">
        <input
          type="search"
          placeholder="Add a stock or index, e.g. RELIANCE, Nifty Bank, AAPL"
          value={q}
          onChange={(e) => {
            setQ(e.target.value)
            setError('')
            if (!e.target.value.trim()) setResults([])
          }}
          aria-label="Search stocks and indices"
        />
        <select value={market} onChange={(e) => setMarket(e.target.value as '' | Market)} aria-label="Market">
          <option value="">All markets</option>
          <option value="IN">India</option>
          <option value="US">US</option>
        </select>
      </div>
      <label className="check">
        <input type="checkbox" checked={withAlert} onChange={(e) => setWithAlert(e.target.checked)} />
        Also create an alert (1% for indices, 3% for stocks, from previous close)
      </label>
      {error && <p className="error">{error}</p>}
      {q.trim() && (
        <ul className="results">
          {loading && results.length === 0 && <li className="muted">Searching…</li>}
          {!loading && results.length === 0 && <li className="muted">No matches</li>}
          {results.map((r) => (
            <li key={r.id}>
              <button onClick={() => add(r)}>
                <span className="sym">{r.symbol}</span>
                <span className="muted name">{r.name}</span>
                <span className="tag">
                  {r.market === 'IN' ? 'India' : 'US'} {r.kind}
                </span>
              </button>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}
