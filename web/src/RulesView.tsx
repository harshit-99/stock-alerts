import { useCallback, useEffect, useState, type FormEvent } from 'react'
import { api, baselineLabel, type Baseline, type Dashboard, type Rule, type WatchItem } from './api'
import ChartLink from './ChartLink'

interface Draft {
  drop_pct: string
  baseline: Baseline
  ref_price: string
  enabled: boolean
}

function toBody(d: Draft) {
  return {
    drop_pct: Number(d.drop_pct),
    baseline: d.baseline,
    ref_price: d.baseline === 'fixed' ? Number(d.ref_price) : null,
    enabled: d.enabled,
  }
}

function RuleFields({ draft, onChange }: { draft: Draft; onChange: (d: Draft) => void }) {
  return (
    <>
      <label>
        Drop of
        <span className="suffix">
          <input
            type="number"
            min="0.1"
            max="50"
            step="0.1"
            value={draft.drop_pct}
            onChange={(e) => onChange({ ...draft, drop_pct: e.target.value })}
            required
          />
          %
        </span>
      </label>
      <label>
        From
        <select value={draft.baseline} onChange={(e) => onChange({ ...draft, baseline: e.target.value as Baseline })}>
          {(Object.keys(baselineLabel) as Baseline[]).map((b) => (
            <option key={b} value={b}>
              {baselineLabel[b]}
            </option>
          ))}
        </select>
      </label>
      {draft.baseline === 'fixed' && (
        <label>
          Price
          <input
            type="number"
            min="0.01"
            step="0.01"
            value={draft.ref_price}
            onChange={(e) => onChange({ ...draft, ref_price: e.target.value })}
            required
          />
        </label>
      )}
    </>
  )
}

export default function RulesView() {
  const [rules, setRules] = useState<Rule[] | null>(null)
  const [watch, setWatch] = useState<WatchItem[]>([])
  const [error, setError] = useState('')

  const load = useCallback(async () => {
    try {
      const [r, d] = await Promise.all([api<Rule[]>('/api/rules'), api<Dashboard>('/api/dashboard')])
      setRules(r)
      setWatch(d.items)
    } catch (err) {
      setError((err as Error).message)
    }
  }, [])

  useEffect(() => {
    load()
  }, [load])

  if (!rules) return <p className="muted">{error || 'Loading alerts…'}</p>

  return (
    <div className="stack">
      <section className="card">
        <h2>How alerts work</h2>
        <p className="muted">
          An alert fires when the price falls by your chosen percentage, then again at each further step. For example, with 1%
          you are alerted at −1%, −2%, −3% and so on, once each per trading day. Alerts only run during market hours.
        </p>
      </section>
      <NewRule watch={watch} onCreated={load} />
      <section className="card">
        <h2>Your alerts</h2>
        {error && <p className="error">{error}</p>}
        {rules.length === 0 ? (
          <p className="muted">No alerts yet.</p>
        ) : (
          <ul className="rules">
            {rules.map((r) => (
              <RuleRow key={`${r.id}-${r.drop_pct}-${r.baseline}-${r.ref_price}-${r.enabled}`} rule={r} onChanged={load} />
            ))}
          </ul>
        )}
      </section>
    </div>
  )
}

function NewRule({ watch, onCreated }: { watch: WatchItem[]; onCreated: () => void }) {
  const [instrument, setInstrument] = useState('')
  const [draft, setDraft] = useState<Draft>({ drop_pct: '2', baseline: 'prev_close', ref_price: '', enabled: true })
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await api('/api/rules', { method: 'POST', body: { instrument_id: instrument, ...toBody(draft) } })
      setInstrument('')
      onCreated()
    } catch (err) {
      setError((err as Error).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <form className="card rule-form" onSubmit={submit}>
      <h2>New alert</h2>
      {watch.length === 0 ? (
        <p className="muted">Add stocks or indices on the dashboard first.</p>
      ) : (
        <>
          <div className="fields">
            <label>
              Stock or index
              <select value={instrument} onChange={(e) => setInstrument(e.target.value)} required>
                <option value="">Choose…</option>
                {watch.map((w) => (
                  <option key={w.id} value={w.id}>
                    {w.symbol} ({w.market === 'IN' ? 'India' : 'US'})
                  </option>
                ))}
              </select>
            </label>
            <RuleFields draft={draft} onChange={setDraft} />
          </div>
          {error && <p className="error">{error}</p>}
          <button className="primary" disabled={busy}>
            Create alert
          </button>
        </>
      )}
    </form>
  )
}

function RuleRow({ rule, onChanged }: { rule: Rule; onChanged: () => void }) {
  const initial: Draft = {
    drop_pct: String(rule.drop_pct),
    baseline: rule.baseline,
    ref_price: rule.ref_price ? String(rule.ref_price) : '',
    enabled: rule.enabled,
  }
  const [draft, setDraft] = useState(initial)
  const [error, setError] = useState('')
  const dirty = JSON.stringify(draft) !== JSON.stringify(initial)

  const save = async (d: Draft) => {
    setError('')
    try {
      await api(`/api/rules/${rule.id}`, { method: 'PUT', body: toBody(d) })
      onChanged()
    } catch (err) {
      setError((err as Error).message)
    }
  }

  const remove = async () => {
    if (!confirm(`Delete this ${rule.symbol} alert?`)) return
    await api(`/api/rules/${rule.id}`, { method: 'DELETE' })
    onChanged()
  }

  return (
    <li className={rule.enabled ? '' : 'disabled'}>
      <form
        onSubmit={(e) => {
          e.preventDefault()
          save(draft)
        }}
      >
        <div className="rule-name">
          <ChartLink item={{ ...rule, id: rule.instrument_id }} />
          <span className="tag">{rule.market === 'IN' ? 'India' : 'US'}</span>
        </div>
        <div className="fields">
          <RuleFields draft={draft} onChange={setDraft} />
        </div>
        <div className="rule-actions">
          <label className="check">
            <input
              type="checkbox"
              checked={draft.enabled}
              onChange={(e) => {
                const d = { ...draft, enabled: e.target.checked }
                setDraft(d)
                if (!dirty) save(d)
              }}
            />
            On
          </label>
          {dirty && <button className="primary small">Save</button>}
          <button type="button" className="icon" onClick={remove} aria-label={`Delete ${rule.symbol} alert`} title="Delete">
            ×
          </button>
        </div>
      </form>
      {error && <p className="error">{error}</p>}
    </li>
  )
}
