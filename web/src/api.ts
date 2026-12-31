export type Market = 'IN' | 'US'
export type Baseline = 'prev_close' | 'day_high' | 'fixed'

export interface Instrument {
  id: string
  market: Market
  provider: string
  symbol: string
  name: string
  kind: 'index' | 'stock'
}

export interface Quote {
  price: number
  prev_close: number
  day_high: number
  day_low: number
  quote_time: number
  fetched_at: number
}

export interface EarningsInfo {
  date: string
  hour: string
}

export interface WatchItem extends Instrument {
  quote: Quote | null
  earnings_tomorrow?: EarningsInfo
  big_news?: { count: number; headline: string; published_at: number }
}

const earningsHour: Record<string, string> = {
  bmo: 'before the US market opens',
  amc: 'after the US market closes',
  dmh: 'during US market hours',
}

export function earningsDetail(e: EarningsInfo): string {
  const day = new Date(`${e.date}T00:00:00`).toLocaleDateString('en-IN', { weekday: 'short', day: 'numeric', month: 'short' })
  return `Reports ${day} (US date), ${earningsHour[e.hour] ?? 'time not announced yet'}`
}

export interface FeedStatus {
  provider: string
  state: 'starting' | 'ok' | 'idle' | 'down' | 'auth_error' | 'not_configured'
  message: string
  last_success: number
  market_open: boolean
}

export interface Dashboard {
  items: WatchItem[]
  feeds: FeedStatus[]
  markets: Record<Market, boolean>
  fake_mode: boolean
  server_time: number
}

export type Direction = 'down' | 'up'
export type RuleMode = 'percent' | 'price'

export interface Rule {
  id: number
  instrument_id: string
  direction: Direction
  mode: RuleMode
  pct: number
  baseline: Baseline
  ref_price: number | null
  enabled: boolean
  symbol: string
  name: string
  market: Market
  kind: 'index' | 'stock'
}

export interface NewsItem {
  headline: string
  summary: string
  source: string
  url: string
  published_at: number
  big: boolean
}

export interface NewsResponse {
  items: NewsItem[]
  source: string
  available: boolean
}

export interface AlertItem {
  id: number
  instrument_id: string
  title: string
  body: string
  price: number
  drop_pct: number
  created_at: number
  deliveries: { channel: string; status: string; error?: string }[]
}

export interface Settings {
  quiet_enabled: boolean
  quiet_start: string
  quiet_end: string
  push_enabled: boolean
  push_devices: number
  vapid_public_key: string
  telegram_enabled: boolean
  telegram_linked: boolean
  telegram_available: boolean
}

export class ApiError extends Error {
  status: number
  constructor(status: number, message: string) {
    super(message)
    this.status = status
  }
}

// Called when any request finds the session has expired.
let onUnauthorized: () => void = () => {}
export function setUnauthorizedHandler(fn: () => void) {
  onUnauthorized = fn
}

export async function api<T = void>(path: string, opts: { method?: string; body?: unknown } = {}): Promise<T> {
  const res = await fetch(path, {
    method: opts.method ?? 'GET',
    headers: opts.body !== undefined ? { 'Content-Type': 'application/json' } : undefined,
    body: opts.body !== undefined ? JSON.stringify(opts.body) : undefined,
    credentials: 'same-origin',
  })
  if (res.status === 401 && path !== '/api/login') onUnauthorized()
  if (!res.ok) {
    let msg = `Request failed (${res.status})`
    try {
      const data = await res.json()
      if (data?.error) msg = data.error
    } catch {
      /* not JSON */
    }
    throw new ApiError(res.status, msg)
  }
  if (res.status === 204) return undefined as T
  return (await res.json()) as T
}

export const baselineLabel: Record<Baseline, string> = {
  prev_close: 'previous close',
  day_high: "today's high",
  fixed: 'a price I set',
}

export function formatPrice(item: { market: Market; kind: string }, v: number): string {
  const s = v.toLocaleString(item.market === 'IN' ? 'en-IN' : 'en-US', {
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
  })
  if (item.kind === 'index') return s
  return (item.market === 'US' ? '$' : '₹') + s
}

// Upstox's names for these differ from what people (and Google) call them.
const usIndexSearch: Record<string, string> = {
  'GLOBAL_INDEX|^GSPC': 'S&P 500 index',
  'GLOBAL_INDEX|^DJI': 'Dow Jones Industrial Average',
  'GLOBAL_INDEX|IXIX': 'Nasdaq 100 index',
}

// A Google search for these phrasings shows Google's price chart at the top.
export function chartSearchUrl(item: { id: string; market: Market; kind: string; symbol: string; name: string }): string {
  let q: string
  if (usIndexSearch[item.id]) q = usIndexSearch[item.id]
  else if (item.kind === 'index') q = `${item.name} index`
  else if (item.market === 'IN') q = `NSE ${item.symbol} share price`
  else q = `${item.symbol} stock`
  return `https://www.google.com/search?q=${encodeURIComponent(q)}`
}

export function changePct(q: Quote | null): number | null {
  if (!q || q.prev_close <= 0) return null
  return ((q.price - q.prev_close) / q.prev_close) * 100
}

export function timeAgo(ms: number, now = Date.now()): string {
  if (!ms) return 'never'
  const s = Math.max(0, Math.round((now - ms) / 1000))
  if (s < 60) return `${s}s ago`
  if (s < 3600) return `${Math.round(s / 60)}m ago`
  if (s < 86400) return `${Math.round(s / 3600)}h ago`
  return new Date(ms).toLocaleDateString('en-IN', { day: 'numeric', month: 'short' })
}

export function formatDateTime(ms: number): string {
  return new Date(ms).toLocaleString('en-IN', {
    day: 'numeric',
    month: 'short',
    hour: '2-digit',
    minute: '2-digit',
  })
}
