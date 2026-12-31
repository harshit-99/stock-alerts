// Command stock-alerts runs the dashboard, price pollers, alert engine and
// notifier in one process.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"stock-alerts/internal/alerts"
	"stock-alerts/internal/api"
	"stock-alerts/internal/auth"
	"stock-alerts/internal/earnings"
	"stock-alerts/internal/feed"
	"stock-alerts/internal/news"
	"stock-alerts/internal/notify"
	"stock-alerts/internal/store"
)

type config struct {
	ListenAddr    string
	DBPath        string
	WebDir        string
	FeedMode      string
	UpstoxToken   string
	FinnhubKey    string
	TelegramToken string
	VAPIDContact  string
	CookieSecure  bool
	TrustProxy    bool
}

func loadConfig() config {
	loadEnvFile(envOr("ENV_FILE", ".env"))
	return config{
		ListenAddr:    envOr("LISTEN_ADDR", "127.0.0.1:8080"),
		DBPath:        envOr("DB_PATH", "data/stock-alerts.db"),
		WebDir:        envOr("WEB_DIR", "web/dist"),
		FeedMode:      envOr("FEED_MODE", "live"),
		UpstoxToken:   os.Getenv("UPSTOX_ANALYTICS_TOKEN"),
		FinnhubKey:    os.Getenv("FINNHUB_API_KEY"),
		TelegramToken: os.Getenv("TELEGRAM_BOT_TOKEN"),
		VAPIDContact:  envOr("VAPID_CONTACT", "stock-alerts@example.com"),
		CookieSecure:  os.Getenv("COOKIE_SECURE") == "true",
		TrustProxy:    os.Getenv("TRUST_PROXY") == "true",
	}
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// loadEnvFile reads KEY=VALUE lines. Real environment variables win, so the
// server's systemd environment always takes priority over a stray file.
func loadEnvFile(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if _, exists := os.LookupEnv(k); !exists {
			os.Setenv(k, v)
		}
	}
}

func main() {
	// Keep the database, backups and logs private to the service user.
	syscall.Umask(0o077)
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	cfg := loadConfig()
	var err error
	switch cmd {
	case "serve":
		err = serve(cfg)
	case "adduser", "passwd":
		if len(os.Args) != 3 {
			err = fmt.Errorf("usage: stock-alerts %s <username>", cmd)
			break
		}
		err = userCommand(cfg, cmd, os.Args[2])
	case "backup":
		if len(os.Args) != 3 {
			err = errors.New("usage: stock-alerts backup <file>")
			break
		}
		err = backup(cfg, os.Args[2])
	default:
		err = fmt.Errorf("unknown command %q (use serve, adduser, passwd or backup)", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func readPassword() (string, error) {
	if pw := os.Getenv("STOCK_ALERTS_PASSWORD"); pw != "" {
		return pw, nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		return strings.TrimRight(line, "\r\n"), err
	}
	fmt.Fprint(os.Stderr, "Password (min 10 characters): ")
	a, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	fmt.Fprint(os.Stderr, "Repeat password: ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	if string(a) != string(b) {
		return "", errors.New("passwords do not match")
	}
	return string(a), nil
}

func userCommand(cfg config, cmd, username string) error {
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()
	ctx := context.Background()
	pw, err := readPassword()
	if err != nil {
		return err
	}
	a := auth.New(st, cfg.CookieSecure, cfg.TrustProxy)
	if cmd == "passwd" {
		if err := a.SetPassword(ctx, username, pw); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "Password changed; existing sessions were signed out.")
		return nil
	}
	id, err := a.CreateUser(ctx, username, pw)
	if err != nil {
		return err
	}
	if err := seedUser(ctx, st, id); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Created user %q with the default watchlist and alerts.\n", username)
	return nil
}

// seedUser gives a new account the default watchlist: 1% alerts on
// indices and 3% on stocks, both measured from the previous close.
func seedUser(ctx context.Context, st *store.Store, userID int64) error {
	if err := st.UpsertInstruments(ctx, feed.Defaults()); err != nil {
		return err
	}
	for _, id := range feed.DefaultWatchlist {
		in, err := st.Instrument(ctx, id)
		if err != nil {
			return err
		}
		if _, err := st.AddToWatchlist(ctx, userID, id); err != nil {
			return err
		}
		drop := 3.0
		if in.Kind == "index" {
			drop = 1
		}
		if _, err := st.CreateRule(ctx, store.Rule{UserID: userID, InstrumentID: id, Pct: drop,
			Baseline: "prev_close", Enabled: true}); err != nil {
			return err
		}
	}
	return nil
}

func backup(cfg config, path string) error {
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.Backup(context.Background(), path)
}

func serve(cfg config) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

	if err := st.UpsertInstruments(ctx, feed.Defaults()); err != nil {
		return err
	}
	go refreshInstruments(ctx, st)

	vapidPub, vapidPriv, err := notify.EnsureVAPIDKeys(ctx, st)
	if err != nil {
		return fmt.Errorf("web push keys: %w", err)
	}
	var tg *notify.Telegram
	if cfg.TelegramToken != "" {
		tg = notify.NewTelegram(cfg.TelegramToken)
	}
	notifier := &notify.Notifier{Store: st, VAPIDPublic: vapidPub, VAPIDPrivate: vapidPriv, VAPIDContact: cfg.VAPIDContact, Telegram: tg}

	fake := cfg.FeedMode == "fake"
	engine := &alerts.Engine{Store: st, TelegramAvailable: tg != nil, AlwaysOpen: fake, OnAlert: notifier.Wake}

	var upstox, finnhub feed.Provider
	var finnhubClient *feed.Finnhub
	var market *feed.FakeMarket
	if fake {
		market = feed.NewFakeMarket()
		upstox = &feed.Fake{ProviderName: "upstox", Market: market, Jitter: 0.0005}
		finnhub = &feed.Fake{ProviderName: "finnhub", Market: market, Jitter: 0.0005}
		slog.Warn("FEED_MODE=fake: prices are simulated")
	} else {
		upstox = feed.NewUpstox(cfg.UpstoxToken)
		finnhubClient = feed.NewFinnhub(cfg.FinnhubKey)
		finnhub = finnhubClient
		if cfg.FinnhubKey == "" {
			finnhubClient = nil
		}
	}

	monitor := &feedMonitor{st: st, notifier: notifier, telegram: tg != nil}
	pollers := map[string]*feed.Poller{
		"upstox": {Provider: upstox, Store: st, Configured: fake || cfg.UpstoxToken != "", FastEvery: 5 * time.Second,
			SlowEvery: 5 * time.Minute, AlwaysOpen: fake, OnQuote: engine.Evaluate, OnState: monitor.onState},
		"finnhub": {Provider: finnhub, Store: st, Configured: fake || cfg.FinnhubKey != "", FastEvery: time.Second,
			SlowEvery: 10 * time.Minute, AlwaysOpen: fake, OnQuote: engine.Evaluate, OnState: monitor.onState},
	}
	if fake {
		pollers["finnhub"].FastEvery = 5 * time.Second
	}
	for _, p := range pollers {
		go p.Run(ctx)
	}
	go notifier.Run(ctx)
	if finnhubClient != nil {
		es := &earnings.Service{Store: st, Source: finnhubClient, TelegramAvailable: tg != nil, OnQueued: notifier.Wake}
		go es.Run(ctx)
	}

	// News uses the real providers whenever keys are set, even with simulated
	// prices. In live mode it shares the price feed's Finnhub rate limiter.
	newsSvc := &news.Service{Finnhub: finnhubClient}
	if newsSvc.Finnhub == nil && cfg.FinnhubKey != "" {
		newsSvc.Finnhub = feed.NewFinnhub(cfg.FinnhubKey)
	}
	if cfg.UpstoxToken != "" {
		newsSvc.Upstox = feed.NewUpstox(cfg.UpstoxToken)
	}
	if newsSvc.Finnhub != nil || newsSvc.Upstox != nil {
		go newsSvc.Run(ctx, st)
	}

	srv := &api.Server{Store: st, Auth: auth.New(st, cfg.CookieSecure, cfg.TrustProxy), News: newsSvc, Pollers: pollers,
		Finnhub: finnhubClient, Fake: market, VAPIDPublic: vapidPub, Telegram: tg, Notifier: notifier, WebDir: cfg.WebDir}
	httpSrv := &http.Server{Addr: cfg.ListenAddr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}

	errCh := make(chan error, 1)
	go func() { errCh <- httpSrv.ListenAndServe() }()
	slog.Info("listening", "addr", "http://"+cfg.ListenAddr, "feed_mode", cfg.FeedMode,
		"upstox", cfg.UpstoxToken != "", "finnhub", cfg.FinnhubKey != "", "telegram", tg != nil)

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return httpSrv.Shutdown(shutdownCtx)
}

// refreshInstruments loads the full Upstox list at startup and then daily,
// so new listings become searchable.
func refreshInstruments(ctx context.Context, st *store.Store) {
	for {
		n, err := feed.LoadUpstoxInstruments(ctx, st)
		next := 24 * time.Hour
		if err != nil {
			slog.Warn("instrument list download failed; search covers defaults only", "err", err)
			next = 30 * time.Minute
		} else {
			slog.Info("instrument list loaded", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(next):
		}
	}
}

// feedMonitor tells every user when a price feed breaks or recovers.
type feedMonitor struct {
	st       *store.Store
	notifier *notify.Notifier
	telegram bool
}

func (m *feedMonitor) onState(prev, cur feed.Status) {
	var title, body string
	name := map[string]string{"upstox": "Upstox (India and US indices)", "finnhub": "Finnhub (US stocks)"}[cur.Provider]
	switch {
	case cur.State == feed.StateAuthError:
		title, body = "Price feed key rejected", name+" rejected the API key. Alerts are paused until the key is replaced."
	case cur.State == feed.StateDown && cur.MarketOpen:
		title, body = "Price feed down", name+" has been failing for 3 minutes. Alerts are paused: "+cur.Message
	case cur.State == feed.StateOK && ((prev.State == feed.StateDown && prev.MarketOpen) || prev.State == feed.StateAuthError):
		title, body = "Price feed recovered", name+" is working again."
	default:
		return
	}
	slog.Warn("feed state change", "provider", cur.Provider, "from", prev.State, "to", cur.State)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ids, err := m.st.UserIDs(ctx)
	if err != nil {
		slog.Error("load users", "err", err)
		return
	}
	for _, id := range ids {
		if _, err := m.st.Enqueue(ctx, id, title, body, store.DeliveryOptions{TelegramAvailable: m.telegram}); err != nil {
			slog.Error("queue feed notification", "err", err)
		}
	}
	m.notifier.Wake()
}
