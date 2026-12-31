# Stock Alerts

A private dashboard for Indian and US stocks and indices, with alerts when prices drop.

- **Prices:** Upstox (Indian stocks and indices, plus the S&P 500, Dow Jones and US Tech 100) and Finnhub (US stocks).
- **Alerts:** a percentage drop from the previous close, today's high or a price you set. An alert fires once per level per trading day (−1%, −2%, −3%… for a 1% rule) and only during market hours.
- **Rise and target alerts:** the same stepped alerts for rises (from the previous close or your price), and one-time "goes above / below ₹X" targets that switch themselves off after firing.
- **News:** a News button on each stock shows the latest headlines from the past week (Upstox for Indian stocks, Finnhub for US stocks, filtered to ones that mention the company). The button turns yellow when there's big news in the last 24 hours.
- **Notifications:** web push (works in Chrome on Android, including as an installed app) and optional Telegram, with quiet hours.
- **Earnings:** US stocks show an "Earnings tomorrow" badge the day before they report (Indian calendar), with a reminder notification from 9 AM IST. Dates come from Finnhub's free earnings calendar; Indian stocks aren't covered.
- **Charts:** tapping a symbol opens a Google search showing its price chart.
- **Accounts:** sign-in only. There is no public signup; accounts are created from the command line.

The app never places orders. The Upstox Analytics token it uses is read-only.

## Data licensing

Upstox and Finnhub free plans are for personal use. Showing their prices to other people, even for free, is not allowed. Keep this app to yourself unless you move to a data provider whose licence allows redistribution.

## Run locally

Needs Go and Node (installed with Homebrew in `/opt/homebrew/bin`).

```bash
cp .env.example .env          # then add your keys
cd web && npm ci && npm run build && cd ..
go build -o bin/stock-alerts ./cmd/server
./bin/stock-alerts adduser <username>   # prompts for a password (10+ characters)
./bin/stock-alerts serve
```

Open http://127.0.0.1:8080.

New accounts start with Nifty 50, Nifty Midcap Select, Nifty Smallcap 50 and the Magnificent 7, with 1% alerts on indices and 3% on stocks.

### Test alerts any time

Set `FEED_MODE=fake` to simulate prices. Markets count as always open and each dashboard row gets drop and rise buttons, so you can trigger alerts without waiting for a real move. News still uses the real providers if their keys are set.

### Frontend development

Run the Go server, then `cd web && npm run dev`. Vite serves the UI on http://localhost:5173 and forwards `/api` to the Go server.

### Tests

```bash
go test -race ./...
cd web && npm run build && npm run lint
```

## Keys

| Setting | Where to get it |
|---|---|
| `UPSTOX_ANALYTICS_TOKEN` | Upstox Developer Apps → Analytics tab → Generate Token. Valid for a year, read-only, no static IP needed. |
| `FINNHUB_API_KEY` | Free key from finnhub.io. Limited to 60 calls a minute, so US stocks refresh one at a time. |
| `TELEGRAM_BOT_TOKEN` | Optional. Create a bot with @BotFather, then link it in Settings. |
| `VAPID_CONTACT` | Your email. Push services use it if there is a problem with your notifications. |

Keys live only in `.env` (git-ignored) locally and in `/etc/stock-alerts/env` on the server.

## Hosting on Oracle Cloud (free)

1. **Create the server.** In Oracle Cloud, create a Compute instance with the **Ubuntu 24.04** image and the **VM.Standard.A1.Flex** shape (1 OCPU and 6 GB is plenty). Add your SSH public key (`~/.ssh/id_ed25519.pub`). If Arm capacity is unavailable, the free AMD micro shape also works.
2. **Open ports 80 and 443.** In the instance's subnet, open its security list and add ingress rules for TCP 80 and 443 from `0.0.0.0/0`. The install script opens the same ports in the server's own firewall.
3. **Get a free domain.** Push notifications need HTTPS, which needs a domain. Create a subdomain at duckdns.org and point it to the server's public IP.
4. **Deploy.** From this folder, with your keys in `.env`:

   ```bash
   deploy/deploy.sh ubuntu@<server-ip> <you>.duckdns.org
   deploy/adduser.sh ubuntu@<server-ip> <username>
   ```

   The first deploy installs Caddy (automatic HTTPS), creates a locked-down `stockalerts` system user, installs the systemd service and a daily backup timer, and copies the keys from `.env`. Open `https://<you>.duckdns.org` and sign in.

5. **Later updates:** run `deploy/deploy.sh ubuntu@<server-ip>` again. It runs the tests, builds for the server's CPU, uploads and restarts.

### Android

Open the site in Chrome, then use **Add to Home screen** or **Install app**. In the app, open **Settings → Turn on for this device**, allow notifications, then **Send test notification**.

### Operations

| Task | Command |
|---|---|
| Logs | `ssh ubuntu@<ip> journalctl -u stock-alerts -f` |
| Restart | `ssh ubuntu@<ip> sudo systemctl restart stock-alerts` |
| Change a key | Edit `.env` and redeploy, or `sudo nano /etc/stock-alerts/env` on the server and restart |
| Change a password | `deploy/adduser.sh ubuntu@<ip> <username> passwd` |
| Copy the latest backup to your Mac | `deploy/pull-backup.sh ubuntu@<ip>` |

Backups run daily at 04:00 IST and are kept for 14 days in `/var/lib/stock-alerts/backups`. Pull a copy now and then, because a backup on the same server won't survive losing the server.

## How it works

One Go process runs everything:

- **Pollers** fetch prices only for instruments someone watches or has an alert on. Upstox is polled every 5 seconds during market hours (500 symbols per request) and Finnhub one symbol per 1.1 seconds. Outside market hours they slow to every 5–10 minutes.
- **Alert engine** checks each price against the rules. An alert and its notifications are written in one database transaction, and a unique key on (rule, rule version, trading day, level) makes alerts exactly-once, even across crashes and restarts. Editing a rule starts its levels fresh.
- **Notifier** sends queued notifications with retries and backoff. Delivery is at-least-once, so a crash at the wrong moment can repeat one message.
- **Feed monitor** notifies you if a feed has failed for 3 minutes during market hours, if a key is rejected, and when it recovers.
- **Earnings service** reloads the next two weeks of US earnings from Finnhub every 6 hours and queues one reminder per user and report. A unique key on (user, stock, date) stops repeats across restarts.
- **News scanner** checks every watched stock's news every 30 minutes. A US headline counts as big news when it names a major event (results, guidance, deals, leadership changes, regulators or lawsuits, analyst rating changes, layoffs, breaches, big moves and so on), the company is its subject, and it isn't an opinion piece or a roundup of many stocks. Upstox publishes few articles, so any Upstox article from the last 24 hours counts. The rules live in `internal/news/big.go`, with real headlines as test cases.

### Known limits

- Exchange holidays aren't in a calendar, so the dashboard may show "Market open" on a holiday. Alerts still won't fire, because quotes that haven't changed or are over 15 minutes old are ignored.
- Upstox doesn't always return a last-trade time for indices. In that case the app treats a quote as fresh only after seeing the price change, so the first alert after a restart can take one price tick.
- Quiet hours suppress notifications rather than delaying them. The alert is still in History.
- SQLite and a single server keep this free and simple, but the server is a single point of failure.
