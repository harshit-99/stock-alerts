package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

var ErrNotFound = errors.New("not found")

type Instrument struct {
	ID          string `json:"id"`
	Market      string `json:"market"`
	Provider    string `json:"provider"`
	ProviderKey string `json:"-"`
	Symbol      string `json:"symbol"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
}

type Quote struct {
	InstrumentID string  `json:"instrument_id"`
	Price        float64 `json:"price"`
	PrevClose    float64 `json:"prev_close"`
	DayHigh      float64 `json:"day_high"`
	DayLow       float64 `json:"day_low"`
	QuoteTime    int64   `json:"quote_time"`
	FetchedAt    int64   `json:"fetched_at"`
}

// Rule describes when to alert. In "percent" mode it alerts at every Pct step
// of movement in Direction from Baseline; in "price" mode it alerts once when
// the price crosses RefPrice in Direction, then switches itself off.
type Rule struct {
	ID           int64    `json:"id"`
	UserID       int64    `json:"-"`
	InstrumentID string   `json:"instrument_id"`
	Direction    string   `json:"direction"`
	Mode         string   `json:"mode"`
	Pct          float64  `json:"pct"`
	Baseline     string   `json:"baseline"`
	RefPrice     *float64 `json:"ref_price"`
	Enabled      bool     `json:"enabled"`
	Version      int64    `json:"-"`
}

type Settings struct {
	QuietEnabled     bool   `json:"quiet_enabled"`
	QuietStart       string `json:"quiet_start"`
	QuietEnd         string `json:"quiet_end"`
	PushEnabled      bool   `json:"push_enabled"`
	TelegramEnabled  bool   `json:"telegram_enabled"`
	TelegramChatID   string `json:"-"`
	TelegramLinkCode string `json:"-"`
}

type PushSubscription struct {
	ID       int64
	UserID   int64
	Endpoint string
	P256dh   string
	Auth     string
}

// --- instruments ---

func (s *Store) UpsertInstruments(ctx context.Context, list []Instrument) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO instruments(id, market, provider, provider_key, symbol, name, kind, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET market=excluded.market, provider=excluded.provider,
			provider_key=excluded.provider_key, symbol=excluded.symbol, name=excluded.name,
			kind=excluded.kind, updated_at=excluded.updated_at`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	now := Now()
	for _, in := range list {
		if _, err := stmt.ExecContext(ctx, in.ID, in.Market, in.Provider, in.ProviderKey, in.Symbol, in.Name, in.Kind, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Instrument(ctx context.Context, id string) (Instrument, error) {
	var in Instrument
	err := s.DB.QueryRowContext(ctx, `SELECT id, market, provider, provider_key, symbol, name, kind FROM instruments WHERE id = ?`, id).
		Scan(&in.ID, &in.Market, &in.Provider, &in.ProviderKey, &in.Symbol, &in.Name, &in.Kind)
	if errors.Is(err, sql.ErrNoRows) {
		return in, ErrNotFound
	}
	return in, err
}

func (s *Store) CountInstruments(ctx context.Context, provider string) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM instruments WHERE provider = ?`, provider).Scan(&n)
	return n, err
}

// SearchInstruments ranks exact symbol matches first, then prefixes, then
// substring matches in the symbol or name.
func (s *Store) SearchInstruments(ctx context.Context, q, market string, limit int) ([]Instrument, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return []Instrument{}, nil
	}
	like := "%" + escapeLike(q) + "%"
	prefix := escapeLike(q) + "%"
	rows, err := s.DB.QueryContext(ctx, `SELECT id, market, provider, provider_key, symbol, name, kind FROM instruments
		WHERE (? = '' OR market = ?) AND (symbol LIKE ? ESCAPE '\' OR name LIKE ? ESCAPE '\')
		ORDER BY CASE
			WHEN symbol = ? COLLATE NOCASE THEN 0
			WHEN symbol LIKE ? ESCAPE '\' THEN 1
			WHEN name LIKE ? ESCAPE '\' THEN 2
			ELSE 3 END,
			kind = 'stock', length(symbol), symbol
		LIMIT ?`, market, market, like, like, q, prefix, prefix, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Instrument{}
	for rows.Next() {
		var in Instrument
		if err := rows.Scan(&in.ID, &in.Market, &in.Provider, &in.ProviderKey, &in.Symbol, &in.Name, &in.Kind); err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// TrackedInstruments returns instruments for a provider that at least one
// user watches or has an enabled rule on. Only these are polled.
func (s *Store) TrackedInstruments(ctx context.Context, provider string) ([]Instrument, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, market, provider, provider_key, symbol, name, kind FROM instruments
		WHERE provider = ? AND id IN (
			SELECT instrument_id FROM watchlist
			UNION SELECT instrument_id FROM rules WHERE enabled = 1)
		ORDER BY id`, provider)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Instrument
	for rows.Next() {
		var in Instrument
		if err := rows.Scan(&in.ID, &in.Market, &in.Provider, &in.ProviderKey, &in.Symbol, &in.Name, &in.Kind); err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

// --- quotes ---

func (s *Store) SaveQuote(ctx context.Context, q Quote) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO quotes(instrument_id, price, prev_close, day_high, day_low, quote_time, fetched_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(instrument_id) DO UPDATE SET price=excluded.price, prev_close=excluded.prev_close,
			day_high=excluded.day_high, day_low=excluded.day_low, quote_time=excluded.quote_time, fetched_at=excluded.fetched_at`,
		q.InstrumentID, q.Price, q.PrevClose, q.DayHigh, q.DayLow, q.QuoteTime, q.FetchedAt)
	return err
}

type WatchItem struct {
	Instrument
	Quote            *Quote        `json:"quote"`
	EarningsTomorrow *EarningsInfo `json:"earnings_tomorrow,omitempty"`
}

// Watchlist returns the user's stocks with their latest quote, flagging any
// that report earnings on the date tomorrow.
func (s *Store) Watchlist(ctx context.Context, userID int64, tomorrow string) ([]WatchItem, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT i.id, i.market, i.provider, i.provider_key, i.symbol, i.name, i.kind,
			q.price, q.prev_close, q.day_high, q.day_low, q.quote_time, q.fetched_at, e.date, e.hour
		FROM watchlist w JOIN instruments i ON i.id = w.instrument_id
		LEFT JOIN quotes q ON q.instrument_id = i.id
		LEFT JOIN earnings e ON e.instrument_id = i.id AND e.date = ?
		WHERE w.user_id = ?
		ORDER BY i.market, i.kind = 'stock', w.created_at`, tomorrow, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WatchItem{}
	for rows.Next() {
		var it WatchItem
		var price, pc, hi, lo sql.NullFloat64
		var qt, fa sql.NullInt64
		var eDate, eHour sql.NullString
		if err := rows.Scan(&it.ID, &it.Market, &it.Provider, &it.ProviderKey, &it.Symbol, &it.Name, &it.Kind,
			&price, &pc, &hi, &lo, &qt, &fa, &eDate, &eHour); err != nil {
			return nil, err
		}
		if price.Valid {
			it.Quote = &Quote{InstrumentID: it.ID, Price: price.Float64, PrevClose: pc.Float64, DayHigh: hi.Float64,
				DayLow: lo.Float64, QuoteTime: qt.Int64, FetchedAt: fa.Int64}
		}
		if eDate.Valid {
			it.EarningsTomorrow = &EarningsInfo{Date: eDate.String, Hour: eHour.String}
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// WatchedStocks lists every stock (not index) on anyone's watchlist.
func (s *Store) WatchedStocks(ctx context.Context) ([]Instrument, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT i.id, i.market, i.provider, i.provider_key, i.symbol, i.name, i.kind
		FROM watchlist w JOIN instruments i ON i.id = w.instrument_id
		WHERE i.kind = 'stock' ORDER BY i.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Instrument
	for rows.Next() {
		var in Instrument
		if err := rows.Scan(&in.ID, &in.Market, &in.Provider, &in.ProviderKey, &in.Symbol, &in.Name, &in.Kind); err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

func (s *Store) AddToWatchlist(ctx context.Context, userID int64, instrumentID string) (bool, error) {
	res, err := s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO watchlist(user_id, instrument_id, created_at) VALUES(?, ?, ?)`,
		userID, instrumentID, Now())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// RemoveFromWatchlist also deletes the user's rules for that instrument.
func (s *Store) RemoveFromWatchlist(ctx context.Context, userID int64, instrumentID string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM watchlist WHERE user_id = ? AND instrument_id = ?`, userID, instrumentID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM rules WHERE user_id = ? AND instrument_id = ?`, userID, instrumentID); err != nil {
		return err
	}
	return tx.Commit()
}

// --- rules ---

type RuleView struct {
	Rule
	Symbol string `json:"symbol"`
	Name   string `json:"name"`
	Market string `json:"market"`
	Kind   string `json:"kind"`
}

const ruleColumns = `r.id, r.user_id, r.instrument_id, r.direction, r.mode, r.drop_pct, r.baseline, r.ref_price, r.enabled, r.version`

func (s *Store) Rules(ctx context.Context, userID int64) ([]RuleView, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+ruleColumns+`, i.symbol, i.name, i.market, i.kind
		FROM rules r JOIN instruments i ON i.id = r.instrument_id
		WHERE r.user_id = ? ORDER BY i.market, i.kind = 'stock', i.symbol, r.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RuleView{}
	for rows.Next() {
		var v RuleView
		if err := scanRule(rows, &v.Rule, &v.Symbol, &v.Name, &v.Market, &v.Kind); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) EnabledRulesFor(ctx context.Context, instrumentID string) ([]Rule, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+ruleColumns+` FROM rules r WHERE r.instrument_id = ? AND r.enabled = 1`, instrumentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Rule
	for rows.Next() {
		var r Rule
		if err := scanRule(rows, &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanRule(rows *sql.Rows, r *Rule, extra ...any) error {
	var ref sql.NullFloat64
	var enabled int
	dest := append([]any{&r.ID, &r.UserID, &r.InstrumentID, &r.Direction, &r.Mode, &r.Pct, &r.Baseline, &ref, &enabled, &r.Version}, extra...)
	if err := rows.Scan(dest...); err != nil {
		return err
	}
	if ref.Valid {
		v := ref.Float64
		r.RefPrice = &v
	}
	r.Enabled = enabled == 1
	return nil
}

func withRuleDefaults(r Rule) Rule {
	if r.Direction == "" {
		r.Direction = "down"
	}
	if r.Mode == "" {
		r.Mode = "percent"
	}
	return r
}

func (s *Store) CreateRule(ctx context.Context, r Rule) (int64, error) {
	r = withRuleDefaults(r)
	res, err := s.DB.ExecContext(ctx, `INSERT INTO rules(user_id, instrument_id, direction, mode, drop_pct, baseline, ref_price, enabled, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`, r.UserID, r.InstrumentID, r.Direction, r.Mode, r.Pct, r.Baseline, r.RefPrice, boolInt(r.Enabled), Now())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UpdateRule bumps the version so alert state starts fresh for the new
// settings, and so turning a fired price target back on re-arms it.
func (s *Store) UpdateRule(ctx context.Context, r Rule) error {
	r = withRuleDefaults(r)
	res, err := s.DB.ExecContext(ctx, `UPDATE rules SET direction = ?, mode = ?, drop_pct = ?, baseline = ?, ref_price = ?, enabled = ?, version = version + 1
		WHERE id = ? AND user_id = ?`, r.Direction, r.Mode, r.Pct, r.Baseline, r.RefPrice, boolInt(r.Enabled), r.ID, r.UserID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteRule(ctx context.Context, userID, id int64) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM rules WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- settings ---

func (s *Store) Settings(ctx context.Context, userID int64) (Settings, error) {
	if _, err := s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO user_settings(user_id) VALUES(?)`, userID); err != nil {
		return Settings{}, err
	}
	var st Settings
	var qe, pe, te int
	var chat, code sql.NullString
	err := s.DB.QueryRowContext(ctx, `SELECT quiet_enabled, quiet_start, quiet_end, push_enabled, telegram_enabled, telegram_chat_id, telegram_link_code
		FROM user_settings WHERE user_id = ?`, userID).Scan(&qe, &st.QuietStart, &st.QuietEnd, &pe, &te, &chat, &code)
	st.QuietEnabled, st.PushEnabled, st.TelegramEnabled = qe == 1, pe == 1, te == 1
	st.TelegramChatID, st.TelegramLinkCode = chat.String, code.String
	return st, err
}

func (s *Store) SaveSettings(ctx context.Context, userID int64, st Settings) error {
	if _, err := s.Settings(ctx, userID); err != nil {
		return err
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE user_settings SET quiet_enabled = ?, quiet_start = ?, quiet_end = ?, push_enabled = ?, telegram_enabled = ?
		WHERE user_id = ?`, boolInt(st.QuietEnabled), st.QuietStart, st.QuietEnd, boolInt(st.PushEnabled), boolInt(st.TelegramEnabled), userID)
	return err
}

func (s *Store) SetTelegramLinkCode(ctx context.Context, userID int64, code string) error {
	if _, err := s.Settings(ctx, userID); err != nil {
		return err
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE user_settings SET telegram_link_code = ? WHERE user_id = ?`, code, userID)
	return err
}

func (s *Store) SetTelegramChat(ctx context.Context, userID int64, chatID string) error {
	if _, err := s.Settings(ctx, userID); err != nil {
		return err
	}
	var chat any
	if chatID != "" {
		chat = chatID
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE user_settings SET telegram_chat_id = ?, telegram_link_code = NULL, telegram_enabled = ?
		WHERE user_id = ?`, chat, boolInt(chatID != ""), userID)
	return err
}

// PendingTelegramCodes maps each outstanding Telegram link code to its user.
func (s *Store) PendingTelegramCodes(ctx context.Context) (map[string]int64, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT telegram_link_code, user_id FROM user_settings WHERE telegram_link_code IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var code string
		var id int64
		if err := rows.Scan(&code, &id); err != nil {
			return nil, err
		}
		out[code] = id
	}
	return out, rows.Err()
}

// --- push subscriptions ---

func (s *Store) SavePushSubscription(ctx context.Context, p PushSubscription) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO push_subscriptions(user_id, endpoint, p256dh, auth, created_at) VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(endpoint) DO UPDATE SET user_id = excluded.user_id, p256dh = excluded.p256dh, auth = excluded.auth`,
		p.UserID, p.Endpoint, p.P256dh, p.Auth, Now())
	return err
}

func (s *Store) DeletePushSubscription(ctx context.Context, userID int64, endpoint string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE user_id = ? AND endpoint = ?`, userID, endpoint)
	return err
}

func (s *Store) DeletePushSubscriptionByID(ctx context.Context, id int64) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE id = ?`, id)
	return err
}

func (s *Store) PushSubscriptions(ctx context.Context, userID int64) ([]PushSubscription, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, user_id, endpoint, p256dh, auth FROM push_subscriptions WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PushSubscription
	for rows.Next() {
		var p PushSubscription
		if err := rows.Scan(&p.ID, &p.UserID, &p.Endpoint, &p.P256dh, &p.Auth); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) UserIDs(ctx context.Context) ([]int64, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM users`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
