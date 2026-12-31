package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

var IST = mustLoad("Asia/Kolkata")

func mustLoad(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

type NewAlert struct {
	UserID        int64
	RuleID        int64
	RuleVersion   int64
	InstrumentID  string
	TradingDay    string
	Level         int
	Price         float64
	BaselinePrice float64
	// MovePct is the size of the move (stored in the drop_pct column).
	MovePct float64
	Title   string
	Body    string
	// DisableRule switches the rule off in the same transaction, for
	// one-time price targets.
	DisableRule bool
}

type DeliveryOptions struct {
	TelegramAvailable bool
	IgnoreQuietHours  bool
	Now               time.Time
}

// RecordAlert stores the alert and queues its notifications atomically. It
// returns false when this level (or a higher one) already fired today.
func (s *Store) RecordAlert(ctx context.Context, a NewAlert, opts DeliveryOptions) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var maxLevel int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(level), 0) FROM alerts
		WHERE rule_id = ? AND rule_version = ? AND trading_day = ?`, a.RuleID, a.RuleVersion, a.TradingDay).Scan(&maxLevel); err != nil {
		return false, err
	}
	if a.Level <= maxLevel {
		return false, nil
	}
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO alerts(user_id, rule_id, rule_version, instrument_id, trading_day, level,
			price, baseline_price, drop_pct, title, body, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.UserID, a.RuleID, a.RuleVersion, a.InstrumentID, a.TradingDay, a.Level, a.Price, a.BaselinePrice, a.MovePct, a.Title, a.Body, Now())
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	alertID, err := res.LastInsertId()
	if err != nil {
		return false, err
	}
	if a.DisableRule {
		// Matching the version leaves the rule alone if it was edited meanwhile.
		if _, err := tx.ExecContext(ctx, `UPDATE rules SET enabled = 0 WHERE id = ? AND version = ?`, a.RuleID, a.RuleVersion); err != nil {
			return false, err
		}
	}
	if _, err := enqueueTx(ctx, tx, a.UserID, &alertID, a.Title, a.Body, opts); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// Enqueue queues a notification that is not tied to a price alert, such as a
// feed outage or a test message. It returns the number of channels queued.
func (s *Store) Enqueue(ctx context.Context, userID int64, title, body string, opts DeliveryOptions) (int, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n, err := enqueueTx(ctx, tx, userID, nil, title, body, opts)
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

func enqueueTx(ctx context.Context, tx *sql.Tx, userID int64, alertID *int64, title, body string, opts DeliveryOptions) (int, error) {
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO user_settings(user_id) VALUES(?)`, userID); err != nil {
		return 0, err
	}
	var st Settings
	var qe, pe, te int
	var chat sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT quiet_enabled, quiet_start, quiet_end, push_enabled, telegram_enabled, telegram_chat_id
		FROM user_settings WHERE user_id = ?`, userID).Scan(&qe, &st.QuietStart, &st.QuietEnd, &pe, &te, &chat); err != nil {
		return 0, err
	}
	st.QuietEnabled, st.PushEnabled, st.TelegramEnabled, st.TelegramChatID = qe == 1, pe == 1, te == 1, chat.String

	var subs int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM push_subscriptions WHERE user_id = ?`, userID).Scan(&subs); err != nil {
		return 0, err
	}
	var channels []string
	if st.PushEnabled && subs > 0 {
		channels = append(channels, "push")
	}
	if st.TelegramEnabled && st.TelegramChatID != "" && opts.TelegramAvailable {
		channels = append(channels, "telegram")
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	status := "pending"
	if !opts.IgnoreQuietHours && InQuietHours(st, now) {
		status = "suppressed"
	}
	for _, ch := range channels {
		if _, err := tx.ExecContext(ctx, `INSERT INTO notifications(user_id, alert_id, channel, title, body, status, next_attempt_at, created_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?)`, userID, alertID, ch, title, body, status, now.UnixMilli(), now.UnixMilli()); err != nil {
			return 0, err
		}
	}
	return len(channels), nil
}

// InQuietHours reports whether now (in IST) falls inside the user's quiet
// window. Windows that cross midnight, such as 23:00-07:00, are supported.
func InQuietHours(st Settings, now time.Time) bool {
	if !st.QuietEnabled {
		return false
	}
	start, ok1 := ParseClock(st.QuietStart)
	end, ok2 := ParseClock(st.QuietEnd)
	if !ok1 || !ok2 || start == end {
		return false
	}
	t := now.In(IST)
	m := t.Hour()*60 + t.Minute()
	if start < end {
		return m >= start && m < end
	}
	return m >= start || m < end
}

// ParseClock converts "HH:MM" to minutes since midnight.
func ParseClock(s string) (int, bool) {
	h, m, ok := strings.Cut(s, ":")
	if !ok || len(h) != 2 || len(m) != 2 {
		return 0, false
	}
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, false
	}
	return hh*60 + mm, true
}

// --- outbox worker queries ---

type Notification struct {
	ID       int64
	UserID   int64
	Channel  string
	Title    string
	Body     string
	Attempts int
}

func (s *Store) DueNotifications(ctx context.Context, now time.Time, limit int) ([]Notification, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, user_id, channel, title, body, attempts FROM notifications
		WHERE status = 'pending' AND next_attempt_at <= ? ORDER BY id LIMIT ?`, now.UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		var n Notification
		if err := rows.Scan(&n.ID, &n.UserID, &n.Channel, &n.Title, &n.Body, &n.Attempts); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) MarkSent(ctx context.Context, id int64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE notifications SET status = 'sent', sent_at = ?, attempts = attempts + 1, last_error = NULL
		WHERE id = ?`, Now(), id)
	return err
}

func (s *Store) MarkRetry(ctx context.Context, id int64, next time.Time, errMsg string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE notifications SET attempts = attempts + 1, next_attempt_at = ?, last_error = ?
		WHERE id = ?`, next.UnixMilli(), truncate(errMsg, 500), id)
	return err
}

func (s *Store) MarkFailed(ctx context.Context, id int64, errMsg string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE notifications SET status = 'failed', attempts = attempts + 1, last_error = ?
		WHERE id = ?`, truncate(errMsg, 500), id)
	return err
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// --- history ---

type Delivery struct {
	Channel string `json:"channel"`
	Status  string `json:"status"`
	Error   string `json:"error,omitempty"`
}

type AlertView struct {
	ID           int64      `json:"id"`
	InstrumentID string     `json:"instrument_id"`
	Title        string     `json:"title"`
	Body         string     `json:"body"`
	Price        float64    `json:"price"`
	DropPct      float64    `json:"drop_pct"`
	CreatedAt    int64      `json:"created_at"`
	Deliveries   []Delivery `json:"deliveries"`
}

func (s *Store) Alerts(ctx context.Context, userID int64, limit int) ([]AlertView, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, instrument_id, title, body, price, drop_pct, created_at FROM alerts
		WHERE user_id = ? ORDER BY created_at DESC, id DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	out := []AlertView{}
	byID := map[int64]int{}
	for rows.Next() {
		var a AlertView
		if err := rows.Scan(&a.ID, &a.InstrumentID, &a.Title, &a.Body, &a.Price, &a.DropPct, &a.CreatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		a.Deliveries = []Delivery{}
		byID[a.ID] = len(out)
		out = append(out, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}
	ids := make([]string, 0, len(out))
	for _, a := range out {
		ids = append(ids, strconv.FormatInt(a.ID, 10))
	}
	drows, err := s.DB.QueryContext(ctx, fmt.Sprintf(`SELECT alert_id, channel, status, COALESCE(last_error, '') FROM notifications
		WHERE alert_id IN (%s) ORDER BY id`, strings.Join(ids, ",")))
	if err != nil {
		return nil, err
	}
	defer drows.Close()
	for drows.Next() {
		var id int64
		var d Delivery
		if err := drows.Scan(&id, &d.Channel, &d.Status, &d.Error); err != nil {
			return nil, err
		}
		if i, ok := byID[id]; ok {
			out[i].Deliveries = append(out[i].Deliveries, d)
		}
	}
	return out, drows.Err()
}
