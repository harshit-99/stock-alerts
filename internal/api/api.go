// Package api exposes the JSON API and serves the built frontend.
package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"stock-alerts/internal/auth"
	"stock-alerts/internal/feed"
	"stock-alerts/internal/notify"
	"stock-alerts/internal/store"
)

type Server struct {
	Store       *store.Store
	Auth        *auth.Auth
	Pollers     map[string]*feed.Poller
	Finnhub     *feed.Finnhub
	Fake        *feed.FakeMarket
	VAPIDPublic string
	Telegram    *notify.Telegram
	Notifier    *notify.Notifier
	WebDir      string
}

type ctxKey struct{}

func userFrom(ctx context.Context) auth.User { return ctx.Value(ctxKey{}).(auth.User) }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })

	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)

	a := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.requireUser(h)) }
	a("GET /api/me", s.me)
	a("GET /api/dashboard", s.dashboard)
	a("GET /api/instruments/search", s.search)
	a("POST /api/watchlist", s.addWatch)
	a("DELETE /api/watchlist", s.removeWatch)
	a("GET /api/rules", s.listRules)
	a("POST /api/rules", s.createRule)
	a("PUT /api/rules/{id}", s.updateRule)
	a("DELETE /api/rules/{id}", s.deleteRule)
	a("GET /api/alerts", s.listAlerts)
	a("GET /api/settings", s.getSettings)
	a("PUT /api/settings", s.putSettings)
	a("POST /api/push/subscribe", s.pushSubscribe)
	a("POST /api/push/unsubscribe", s.pushUnsubscribe)
	a("POST /api/notify/test", s.testNotify)
	a("POST /api/telegram/link", s.telegramLink)
	a("POST /api/telegram/check", s.telegramCheck)
	a("POST /api/telegram/unlink", s.telegramUnlink)
	a("POST /api/dev/price", s.devPrice)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { writeErr(w, http.StatusNotFound, "not found") })

	mux.Handle("/", s.static())
	return securityHeaders(sameOrigin(mux))
}

// --- middleware ---

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; "+
			"connect-src 'self'; worker-src 'self'; manifest-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

// sameOrigin rejects state-changing requests from other sites. Together with
// SameSite cookies this blocks cross-site request forgery.
func sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if origin := r.Header.Get("Origin"); origin != "" {
				u, err := url.Parse(origin)
				if err != nil || u.Host != r.Host {
					writeErr(w, http.StatusForbidden, "cross-site request blocked")
					return
				}
			} else if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
				writeErr(w, http.StatusForbidden, "cross-site request blocked")
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireUser(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, ok := s.Auth.UserFromRequest(r)
		if !ok {
			writeErr(w, http.StatusUnauthorized, "please sign in")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, u)))
	})
}

// --- helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func serverErr(w http.ResponseWriter, err error) {
	slog.Error("request failed", "err", err)
	writeErr(w, http.StatusInternalServerError, "something went wrong")
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

func (s *Server) wakePoller(provider string) {
	if p, ok := s.Pollers[provider]; ok {
		p.Wake()
	}
}

// --- auth ---

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	err := s.Auth.Login(r.Context(), w, r, strings.TrimSpace(body.Username), body.Password)
	switch {
	case errors.Is(err, auth.ErrInvalidLogin):
		writeErr(w, http.StatusUnauthorized, err.Error())
	case errors.Is(err, auth.ErrRateLimited):
		writeErr(w, http.StatusTooManyRequests, err.Error())
	case err != nil:
		serverErr(w, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	s.Auth.Logout(r.Context(), w, r)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"user": userFrom(r.Context()), "fake_mode": s.Fake != nil})
}

// --- dashboard and watchlist ---

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	items, err := s.Store.Watchlist(r.Context(), userFrom(r.Context()).ID, store.ISTTomorrow(time.Now()))
	if err != nil {
		serverErr(w, err)
		return
	}
	feeds := []feed.Status{}
	for _, name := range []string{"upstox", "finnhub"} {
		if p, ok := s.Pollers[name]; ok {
			feeds = append(feeds, p.Status())
		}
	}
	now := time.Now()
	writeJSON(w, http.StatusOK, map[string]any{
		"items":       items,
		"feeds":       feeds,
		"markets":     map[string]bool{"IN": s.Fake != nil || feed.IsOpen("IN", now), "US": s.Fake != nil || feed.IsOpen("US", now)},
		"fake_mode":   s.Fake != nil,
		"server_time": now.UnixMilli(),
	})
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	market := r.URL.Query().Get("market")
	if market != "IN" && market != "US" {
		market = ""
	}
	if len(q) > 40 {
		writeErr(w, http.StatusBadRequest, "search is too long")
		return
	}
	results, err := s.Store.SearchInstruments(r.Context(), q, market, 20)
	if err != nil {
		serverErr(w, err)
		return
	}
	if s.Finnhub != nil && market != "IN" && q != "" {
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		remote, err := s.Finnhub.Search(ctx, q)
		cancel()
		if err != nil {
			slog.Warn("finnhub search", "err", err)
		} else if len(remote) > 0 {
			if err := s.Store.UpsertInstruments(r.Context(), remote); err != nil {
				serverErr(w, err)
				return
			}
			seen := map[string]bool{}
			for _, in := range results {
				seen[in.ID] = true
			}
			for _, in := range remote {
				if !seen[in.ID] {
					results = append(results, in)
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, results)
}

func defaultDrop(kind string) float64 {
	if kind == "index" {
		return 1
	}
	return 3
}

func (s *Server) addWatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		InstrumentID string `json:"instrument_id"`
		DefaultAlert bool   `json:"default_alert"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	u := userFrom(r.Context())
	in, err := s.Store.Instrument(r.Context(), body.InstrumentID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusBadRequest, "unknown instrument")
		return
	} else if err != nil {
		serverErr(w, err)
		return
	}
	added, err := s.Store.AddToWatchlist(r.Context(), u.ID, in.ID)
	if err != nil {
		serverErr(w, err)
		return
	}
	if added && body.DefaultAlert {
		if _, err := s.Store.CreateRule(r.Context(), store.Rule{UserID: u.ID, InstrumentID: in.ID,
			DropPct: defaultDrop(in.Kind), Baseline: "prev_close", Enabled: true}); err != nil {
			serverErr(w, err)
			return
		}
	}
	s.wakePoller(in.Provider)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) removeWatch(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("instrument_id")
	if err := s.Store.RemoveFromWatchlist(r.Context(), userFrom(r.Context()).ID, id); err != nil {
		serverErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- rules ---

type ruleBody struct {
	InstrumentID string   `json:"instrument_id"`
	DropPct      float64  `json:"drop_pct"`
	Baseline     string   `json:"baseline"`
	RefPrice     *float64 `json:"ref_price"`
	Enabled      *bool    `json:"enabled"`
}

func (b *ruleBody) validate() string {
	if math.IsNaN(b.DropPct) || b.DropPct < 0.1 || b.DropPct > 50 {
		return "drop must be between 0.1% and 50%"
	}
	switch b.Baseline {
	case "prev_close", "day_high":
		b.RefPrice = nil
	case "fixed":
		if b.RefPrice == nil || math.IsNaN(*b.RefPrice) || *b.RefPrice <= 0 || *b.RefPrice > 1e9 {
			return "enter the price to measure the drop from"
		}
	default:
		return "unknown baseline"
	}
	return ""
}

func (s *Server) listRules(w http.ResponseWriter, r *http.Request) {
	rules, err := s.Store.Rules(r.Context(), userFrom(r.Context()).ID)
	if err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rules)
}

func (s *Server) createRule(w http.ResponseWriter, r *http.Request) {
	var b ruleBody
	if !readJSON(w, r, &b) {
		return
	}
	if msg := b.validate(); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	u := userFrom(r.Context())
	in, err := s.Store.Instrument(r.Context(), b.InstrumentID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusBadRequest, "unknown instrument")
		return
	} else if err != nil {
		serverErr(w, err)
		return
	}
	// Alerts are easier to follow when the instrument is on the dashboard too.
	if _, err := s.Store.AddToWatchlist(r.Context(), u.ID, in.ID); err != nil {
		serverErr(w, err)
		return
	}
	enabled := b.Enabled == nil || *b.Enabled
	id, err := s.Store.CreateRule(r.Context(), store.Rule{UserID: u.ID, InstrumentID: in.ID, DropPct: b.DropPct,
		Baseline: b.Baseline, RefPrice: b.RefPrice, Enabled: enabled})
	if err != nil {
		serverErr(w, err)
		return
	}
	s.wakePoller(in.Provider)
	writeJSON(w, http.StatusCreated, map[string]int64{"id": id})
}

func (s *Server) updateRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid rule id")
		return
	}
	var b ruleBody
	if !readJSON(w, r, &b) {
		return
	}
	if msg := b.validate(); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	enabled := b.Enabled == nil || *b.Enabled
	err = s.Store.UpdateRule(r.Context(), store.Rule{ID: id, UserID: userFrom(r.Context()).ID, DropPct: b.DropPct,
		Baseline: b.Baseline, RefPrice: b.RefPrice, Enabled: enabled})
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "rule not found")
		return
	} else if err != nil {
		serverErr(w, err)
		return
	}
	for name := range s.Pollers {
		s.wakePoller(name)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid rule id")
		return
	}
	err = s.Store.DeleteRule(r.Context(), userFrom(r.Context()).ID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "rule not found")
		return
	} else if err != nil {
		serverErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listAlerts(w http.ResponseWriter, r *http.Request) {
	alerts, err := s.Store.Alerts(r.Context(), userFrom(r.Context()).ID, 200)
	if err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, alerts)
}

// --- settings and notifications ---

func (s *Server) settingsView(ctx context.Context, userID int64) (map[string]any, error) {
	st, err := s.Store.Settings(ctx, userID)
	if err != nil {
		return nil, err
	}
	subs, err := s.Store.PushSubscriptions(ctx, userID)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"quiet_enabled": st.QuietEnabled, "quiet_start": st.QuietStart, "quiet_end": st.QuietEnd,
		"push_enabled": st.PushEnabled, "push_devices": len(subs), "vapid_public_key": s.VAPIDPublic,
		"telegram_enabled": st.TelegramEnabled, "telegram_linked": st.TelegramChatID != "",
		"telegram_available": s.Telegram != nil,
	}, nil
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	v, err := s.settingsView(r.Context(), userFrom(r.Context()).ID)
	if err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var b struct {
		QuietEnabled    bool   `json:"quiet_enabled"`
		QuietStart      string `json:"quiet_start"`
		QuietEnd        string `json:"quiet_end"`
		PushEnabled     bool   `json:"push_enabled"`
		TelegramEnabled bool   `json:"telegram_enabled"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	if _, ok := store.ParseClock(b.QuietStart); !ok {
		writeErr(w, http.StatusBadRequest, "quiet hours start must be HH:MM")
		return
	}
	if _, ok := store.ParseClock(b.QuietEnd); !ok {
		writeErr(w, http.StatusBadRequest, "quiet hours end must be HH:MM")
		return
	}
	u := userFrom(r.Context())
	if err := s.Store.SaveSettings(r.Context(), u.ID, store.Settings{QuietEnabled: b.QuietEnabled, QuietStart: b.QuietStart,
		QuietEnd: b.QuietEnd, PushEnabled: b.PushEnabled, TelegramEnabled: b.TelegramEnabled}); err != nil {
		serverErr(w, err)
		return
	}
	s.getSettings(w, r)
}

func (s *Server) pushSubscribe(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	u, err := url.Parse(b.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || b.Keys.P256dh == "" || b.Keys.Auth == "" || len(b.Endpoint) > 2000 {
		writeErr(w, http.StatusBadRequest, "invalid push subscription")
		return
	}
	if err := s.Store.SavePushSubscription(r.Context(), store.PushSubscription{UserID: userFrom(r.Context()).ID,
		Endpoint: b.Endpoint, P256dh: b.Keys.P256dh, Auth: b.Keys.Auth}); err != nil {
		serverErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) pushUnsubscribe(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Endpoint string `json:"endpoint"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	if err := s.Store.DeletePushSubscription(r.Context(), userFrom(r.Context()).ID, b.Endpoint); err != nil {
		serverErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) testNotify(w http.ResponseWriter, r *http.Request) {
	n, err := s.Store.Enqueue(r.Context(), userFrom(r.Context()).ID, "Test alert",
		"Notifications are working. Price alerts will look like this.",
		store.DeliveryOptions{TelegramAvailable: s.Telegram != nil, IgnoreQuietHours: true})
	if err != nil {
		serverErr(w, err)
		return
	}
	if n == 0 {
		writeErr(w, http.StatusBadRequest, "turn on push for this device or link Telegram first")
		return
	}
	s.Notifier.Wake()
	writeJSON(w, http.StatusOK, map[string]int{"channels": n})
}

func (s *Server) telegramLink(w http.ResponseWriter, r *http.Request) {
	if s.Telegram == nil {
		writeErr(w, http.StatusBadRequest, "Telegram bot is not configured on the server")
		return
	}
	bot, err := s.Telegram.BotUsername(r.Context())
	if err != nil {
		slog.Warn("telegram getMe", "err", err)
		writeErr(w, http.StatusBadGateway, "could not reach Telegram; check the bot token")
		return
	}
	raw := make([]byte, 5)
	rand.Read(raw)
	code := hex.EncodeToString(raw)
	if err := s.Store.SetTelegramLinkCode(r.Context(), userFrom(r.Context()).ID, code); err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"code": code, "bot": bot, "link": "https://t.me/" + bot + "?start=" + code})
}

func (s *Server) telegramCheck(w http.ResponseWriter, r *http.Request) {
	if s.Telegram == nil {
		writeErr(w, http.StatusBadRequest, "Telegram bot is not configured on the server")
		return
	}
	if err := s.Telegram.LinkPendingChats(r.Context(), s.Store); err != nil {
		slog.Warn("telegram link", "err", err)
		writeErr(w, http.StatusBadGateway, "could not reach Telegram")
		return
	}
	s.getSettings(w, r)
}

func (s *Server) telegramUnlink(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.SetTelegramChat(r.Context(), userFrom(r.Context()).ID, ""); err != nil {
		serverErr(w, err)
		return
	}
	s.getSettings(w, r)
}

// devPrice moves a simulated price. It only exists in fake feed mode.
func (s *Server) devPrice(w http.ResponseWriter, r *http.Request) {
	if s.Fake == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	var b struct {
		InstrumentID string  `json:"instrument_id"`
		ChangePct    float64 `json:"change_pct"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	in, err := s.Store.Instrument(r.Context(), b.InstrumentID)
	if err != nil || b.ChangePct < -90 || b.ChangePct > 90 {
		writeErr(w, http.StatusBadRequest, "invalid instrument or change")
		return
	}
	s.Fake.SetChange(in.ID, b.ChangePct)
	s.wakePoller(in.Provider)
	w.WriteHeader(http.StatusNoContent)
}

// --- static frontend ---

func (s *Server) static() http.Handler {
	// Go doesn't know this extension; browsers expect the manifest MIME type.
	mime.AddExtensionType(".webmanifest", "application/manifest+json")
	root, _ := filepath.Abs(s.WebDir)
	fs := http.FileServer(http.Dir(root))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		clean := path.Clean("/" + r.URL.Path)
		file := filepath.Join(root, filepath.FromSlash(clean))
		if info, err := os.Stat(file); err != nil || info.IsDir() {
			// Unknown paths are client-side routes, so serve the app shell.
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/"
			w.Header().Set("Cache-Control", "no-cache")
			fs.ServeHTTP(w, r2)
			return
		}
		if strings.HasPrefix(clean, "/assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		fs.ServeHTTP(w, r)
	})
}
