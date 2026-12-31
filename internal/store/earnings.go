package store

import (
	"context"
	"time"
)

const dateLayout = "2006-01-02"

// ISTDate formats t as a calendar date in India, the user's timezone.
func ISTDate(t time.Time) string { return t.In(IST).Format(dateLayout) }

// ISTTomorrow is the day after t on the Indian calendar.
func ISTTomorrow(t time.Time) string { return t.In(IST).AddDate(0, 0, 1).Format(dateLayout) }

type Earning struct {
	InstrumentID string
	Date         string
	Hour         string
}

// EarningsInfo is shown on the dashboard for a stock that reports tomorrow.
type EarningsInfo struct {
	Date string `json:"date"`
	Hour string `json:"hour"`
}

// ReplaceEarnings swaps in the calendar for [from, to], so dates that moved or
// were cancelled disappear, and drops events before from.
func (s *Store) ReplaceEarnings(ctx context.Context, from, to string, list []Earning) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM earnings WHERE date < ? OR (date >= ? AND date <= ?)`, from, from, to); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM earnings_reminders WHERE date < ?`, from); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO earnings(instrument_id, date, hour, updated_at) VALUES(?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	now := Now()
	for _, e := range list {
		if _, err := stmt.ExecContext(ctx, e.InstrumentID, e.Date, e.Hour, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type EarningsDue struct {
	UserID     int64
	Instrument Instrument
	Date       string
	Hour       string
}

// EarningsOn lists each user's watchlist stocks that report on date.
func (s *Store) EarningsOn(ctx context.Context, date string) ([]EarningsDue, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT w.user_id, i.id, i.market, i.provider, i.provider_key, i.symbol, i.name, i.kind, e.date, e.hour
		FROM earnings e
		JOIN watchlist w ON w.instrument_id = e.instrument_id
		JOIN instruments i ON i.id = e.instrument_id
		WHERE e.date = ?
		ORDER BY w.user_id, i.symbol`, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EarningsDue
	for rows.Next() {
		var d EarningsDue
		in := &d.Instrument
		if err := rows.Scan(&d.UserID, &in.ID, &in.Market, &in.Provider, &in.ProviderKey, &in.Symbol, &in.Name, &in.Kind, &d.Date, &d.Hour); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// RecordEarningsReminder queues a reminder unless this user already got one
// for this report. The marker and the notification commit together.
func (s *Store) RecordEarningsReminder(ctx context.Context, userID int64, instrumentID, date, title, body string, opts DeliveryOptions) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO earnings_reminders(user_id, instrument_id, date, created_at) VALUES(?, ?, ?, ?)`,
		userID, instrumentID, date, Now())
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	if _, err := enqueueTx(ctx, tx, userID, nil, title, body, opts); err != nil {
		return false, err
	}
	return true, tx.Commit()
}
