import { useCallback, useEffect, useState } from 'react'
import { api, setUnauthorizedHandler } from './api'
import Login from './Login'
import DashboardView from './DashboardView'
import RulesView from './RulesView'
import HistoryView from './HistoryView'
import SettingsView from './SettingsView'

type Tab = 'dashboard' | 'alerts' | 'history' | 'settings'

const tabs: { id: Tab; label: string }[] = [
  { id: 'dashboard', label: 'Dashboard' },
  { id: 'alerts', label: 'Alerts' },
  { id: 'history', label: 'History' },
  { id: 'settings', label: 'Settings' },
]

function tabFromHash(): Tab {
  const h = window.location.hash.slice(1) as Tab
  return tabs.some((t) => t.id === h) ? h : 'dashboard'
}

export default function App() {
  const [user, setUser] = useState<string | null | undefined>(undefined)
  const [tab, setTab] = useState<Tab>(tabFromHash)

  const loadMe = useCallback(async () => {
    try {
      const me = await api<{ user: { username: string } }>('/api/me')
      setUser(me.user.username)
    } catch {
      setUser(null)
    }
  }, [])

  useEffect(() => {
    setUnauthorizedHandler(() => setUser(null))
    loadMe()
    const onHash = () => setTab(tabFromHash())
    window.addEventListener('hashchange', onHash)
    return () => window.removeEventListener('hashchange', onHash)
  }, [loadMe])

  if (user === undefined) return <div className="center muted">Loading…</div>
  if (user === null) return <Login onLogin={loadMe} />

  const logout = async () => {
    await api('/api/logout', { method: 'POST' }).catch(() => {})
    setUser(null)
  }

  return (
    <div className="app">
      <header className="topbar">
        <div className="brand">
          <img src="/icon-192.png" alt="" width={28} height={28} />
          <span>Stock Alerts</span>
        </div>
        <nav className="tabs" aria-label="Sections">
          {tabs.map((t) => (
            <a key={t.id} href={`#${t.id}`} className={tab === t.id ? 'active' : ''} aria-current={tab === t.id ? 'page' : undefined}>
              {t.label}
            </a>
          ))}
        </nav>
        <button className="link" onClick={logout} title={`Signed in as ${user}`}>
          Sign out
        </button>
      </header>
      <main>
        {tab === 'dashboard' && <DashboardView />}
        {tab === 'alerts' && <RulesView />}
        {tab === 'history' && <HistoryView />}
        {tab === 'settings' && <SettingsView />}
      </main>
    </div>
  )
}
