import { useCallback, useEffect, useState } from 'react'
import { api, type Settings } from './api'
import { currentSubscription, disablePush, enablePush, pushSupported } from './push'

export default function SettingsView() {
  const [s, setS] = useState<Settings | null>(null)
  const [deviceOn, setDeviceOn] = useState(false)
  const [msg, setMsg] = useState<{ text: string; error?: boolean } | null>(null)
  const [busy, setBusy] = useState(false)
  const [link, setLink] = useState<{ link: string; code: string; bot: string } | null>(null)

  const load = useCallback(async () => {
    const settings = await api<Settings>('/api/settings')
    setS(settings)
    setDeviceOn(!!(await currentSubscription()))
  }, [])

  useEffect(() => {
    load().catch((err) => setMsg({ text: err.message, error: true }))
  }, [load])

  const run = async (fn: () => Promise<string | void>) => {
    setBusy(true)
    setMsg(null)
    try {
      const text = await fn()
      if (text) setMsg({ text })
    } catch (err) {
      setMsg({ text: (err as Error).message, error: true })
    } finally {
      setBusy(false)
    }
  }

  if (!s) return <p className="muted">{msg?.text ?? 'Loading settings…'}</p>

  const save = (next: Settings) =>
    run(async () => {
      setS(await api<Settings>('/api/settings', { method: 'PUT', body: next }))
      return 'Saved.'
    })

  return (
    <div className="stack">
      {msg && (
        <div className={`banner ${msg.error ? 'warn' : 'ok'}`} role="status">
          {msg.text}
        </div>
      )}

      <section className="card">
        <h2>Push notifications</h2>
        {!pushSupported() ? (
          <p className="muted">
            This browser can't receive push notifications. On Android use Chrome; on iPhone, add this site to the home screen
            first.
          </p>
        ) : !window.isSecureContext ? (
          <p className="muted">Push needs HTTPS. It will work once the site is hosted with a certificate.</p>
        ) : (
          <>
            <p className="muted">
              This device: <strong>{deviceOn ? 'on' : 'off'}</strong>. Devices with push on: {s.push_devices}.
            </p>
            <div className="row">
              {deviceOn ? (
                <button disabled={busy} onClick={() => run(async () => (await disablePush(), await load(), 'Push turned off for this device.'))}>
                  Turn off on this device
                </button>
              ) : (
                <button
                  className="primary"
                  disabled={busy}
                  onClick={() => run(async () => (await enablePush(s.vapid_public_key), await load(), 'Push turned on for this device.'))}
                >
                  Turn on for this device
                </button>
              )}
            </div>
          </>
        )}
        <label className="check">
          <input type="checkbox" checked={s.push_enabled} disabled={busy} onChange={(e) => save({ ...s, push_enabled: e.target.checked })} />
          Send alerts by push
        </label>
      </section>

      <section className="card">
        <h2>Telegram</h2>
        {!s.telegram_available ? (
          <p className="muted">
            To get alerts in Telegram, create a bot with @BotFather and set <code>TELEGRAM_BOT_TOKEN</code> on the server.
          </p>
        ) : s.telegram_linked ? (
          <>
            <label className="check">
              <input
                type="checkbox"
                checked={s.telegram_enabled}
                disabled={busy}
                onChange={(e) => save({ ...s, telegram_enabled: e.target.checked })}
              />
              Send alerts to Telegram
            </label>
            <button disabled={busy} onClick={() => run(async () => (setS(await api<Settings>('/api/telegram/unlink', { method: 'POST' })), 'Telegram unlinked.'))}>
              Unlink Telegram
            </button>
          </>
        ) : link ? (
          <>
            <p>
              Open <a href={link.link} target="_blank" rel="noreferrer">@{link.bot}</a> and press <strong>Start</strong>, or send it
              this code: <code>{link.code}</code>
            </p>
            <button
              className="primary"
              disabled={busy}
              onClick={() =>
                run(async () => {
                  const next = await api<Settings>('/api/telegram/check', { method: 'POST' })
                  setS(next)
                  if (!next.telegram_linked) throw new Error("Haven't received the code yet. Send it to the bot, then try again.")
                  setLink(null)
                  return 'Telegram linked.'
                })
              }
            >
              I've sent it
            </button>
          </>
        ) : (
          <button disabled={busy} onClick={() => run(async () => setLink(await api('/api/telegram/link', { method: 'POST' })))}>
            Link Telegram
          </button>
        )}
      </section>

      <section className="card">
        <h2>Quiet hours</h2>
        <p className="muted">
          During quiet hours alerts are still recorded in history but not sent. US markets are open late at night in India, so
          you may want this on. Times are in IST.
        </p>
        <QuietHours settings={s} busy={busy} onSave={save} />
      </section>

      <section className="card">
        <h2>Test</h2>
        <p className="muted">Sends a test message to every channel that is on, even during quiet hours.</p>
        <button
          disabled={busy}
          onClick={() =>
            run(async () => {
              const r = await api<{ channels: number }>('/api/notify/test', { method: 'POST' })
              return `Test sent to ${r.channels} channel${r.channels === 1 ? '' : 's'}.`
            })
          }
        >
          Send test notification
        </button>
      </section>
    </div>
  )
}

function QuietHours({ settings, busy, onSave }: { settings: Settings; busy: boolean; onSave: (s: Settings) => void }) {
  const [q, setQ] = useState({ on: settings.quiet_enabled, start: settings.quiet_start, end: settings.quiet_end })
  return (
    <form
      className="row"
      onSubmit={(e) => {
        e.preventDefault()
        onSave({ ...settings, quiet_enabled: q.on, quiet_start: q.start, quiet_end: q.end })
      }}
    >
      <label className="check">
        <input type="checkbox" checked={q.on} onChange={(e) => setQ({ ...q, on: e.target.checked })} />
        On
      </label>
      <label>
        From
        <input type="time" value={q.start} onChange={(e) => setQ({ ...q, start: e.target.value })} required />
      </label>
      <label>
        To
        <input type="time" value={q.end} onChange={(e) => setQ({ ...q, end: e.target.value })} required />
      </label>
      <button className="primary" disabled={busy}>
        Save
      </button>
    </form>
  )
}
