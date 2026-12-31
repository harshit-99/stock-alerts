import { useCallback, useEffect, useState, type FormEvent } from 'react'
import { api, baselineLabel, type Baseline, type Dashboard, type Rule, type WatchItem } from './api'
import ChartLink from './ChartLink'

// One choice in the form covers both the direction and the kind of rule.
type RuleKind = 'down-percent' | 'up-percent' | 'up-price' | 'down-price'

const kindLabel: Record<RuleKind, string> = {
  'down-percent': 'it falls by',
  'up-percent': 'it rises by',
  'up-price': 'it goes above',
  'down-price': 'it goes below',
}

interface Draft {
  kind: RuleKind
  pct: string
  baseline: Baseline
  ref_price: string
  enabled: boolean
}

const isPrice = (k: RuleKind) => k.endsWith('-price')
const isUp = (k: RuleKind) => k.startsWith('up-')

function toBody(d: Draft) {
  const price = isPrice(d.kind)
  return {
    direction: isUp(d.kind) ? 'up' : 'down',
    mode: price ? 'price' : 'percent',
    pct: price ? 0 : Number(d.pct),
    baseline: price ? 'fixed' : d.baseline,
    ref_price: price || d.baseline === 'fixed' ? Number(d.ref_price) : null,
    enabled: d.enabled,
  }
}

function draftFrom(rule: Rule): Draft {
  const price = rule.mode === 'price'
  return {
    kind: `${rule.direction}-${rule.mode}` as RuleKind,
    pct: price ? '2' : String(rule.pct),
    baseline: price ? 'prev_close' : rule.baseline,
    ref_price: rule.ref_price ? String(rule.ref_price) : '',
    enabled: rule.enabled,
  }
}

function RuleFields({ draft, onChange }: { draft: Draft; onChange: (d: Draft) => void }) {
  const price = isPrice(draft.kind)
  // A rise can't be measured from today's high.
  const baselines = (Object.keys(baselineLabel) as Baseline[]).filter((b) => !(isUp(draft.kind) && b === 'day_high'))
  return (
    <>
      <label>
        Alert when
        <select
          value={draft.kind}
          onChange={(e) => {
            const kind = e.target.value as RuleKind
            const baseline = isUp(kind) && draft.baseline === 'day_high' ? 'prev_close' : draft.baseline
            onChange({ ...draft, kind, baseline })
          }}
        >
          {(Object.keys(kindLabel) as RuleKind[]).map((k) => (
            <option key={k} value={k}>
              {kindLabel[k]}
            </option>
          ))}
        </select>
      </label>
      {price ? (
        <label>
          Target price
          <input
            type="number"
            min="0.01"
            step="0.01"
            value={draft.ref_price}
            onChange={(e) => onChange({ ...draft, ref_price: e.target.value })}
            required
          />
        </label>
      ) : (
        <>
          <label>
            Step
            <span className="suffix">
              <input
                type="number"
                min="0.1"
                max="50"
                step="0.1"
                value={draft.pct}
                onChange={(e) => onChange({ ...draft, pct: e.target.value })}
                required
              />
              %
            </span>
          </label>
          <label>
            From
            <select value={draft.baseline} onChange={(e) => onChange({ ...draft, baseline: e.target.value as Baseline })}>
              {baselines.map((b) => (
                <option key={b} value={b}>
                  {baselineLabel[b]}
                </option>
              ))}
            </select>
          </label>
          {draft.baseline === 'fixed' && (
            <label>
              Your price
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
          <strong>Falls by / rises by:</strong> fires when the price moves by your step, then again at each further step. With
          1% you're alerted at −1%, −2%, −3% and so on, once each per trading day.
        </p>
        <p className="muted">
          <strong>Goes above / below:</strong> fires once when the price reaches your target, then switches itself off. Tick{' '}
          <em>On</em> to watch again.
        </p>
        <p className="muted">Alerts only run during market hours.</p>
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
              <RuleRow
                key={`${r.id}-${r.direction}-${r.mode}-${r.pct}-${r.baseline}-${r.ref_price}-${r.enabled}`}
                rule={r}
                onChanged={load}
              />
            ))}
          </ul>
        )}
      </section>
    </div>
  )
}

function NewRule({ watch, onCreated }: { watch: WatchItem[]; onCreated: () => void }) {
  const [instrument, setInstrument] = useState('')
  const [draft, setDraft] = useState<Draft>({ kind: 'down-percent', pct: '2', baseline: 'prev_close', ref_price: '', enabled: true })
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const current = watch.find((w) => w.id === instrument)?.quote?.price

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
          {isPrice(draft.kind) && current !== undefined && (
            <p className="muted small">Current price: {current.toLocaleString('en-IN', { maximumFractionDigits: 2 })}</p>
          )}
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
  const initial = draftFrom(rule)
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
      {!rule.enabled && rule.mode === 'price' && <p className="muted small">Off. Target alerts switch off after they fire.</p>}
      {error && <p className="error">{error}</p>}
    </li>
  )
}
