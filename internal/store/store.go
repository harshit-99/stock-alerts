// Package store owns the SQLite database. Every piece of user data carries a
// user_id so the app can serve several accounts later without a migration.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
	_ "time/tzdata" // servers may lack zoneinfo; market hours depend on it

	_ "modernc.org/sqlite"
)

type Store struct {
	DB *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS users (
	id            INTEGER PRIMARY KEY,
	username      TEXT NOT NULL UNIQUE,
	password_hash TEXT NOT NULL,
	created_at    INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	expires_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS instruments (
	id           TEXT PRIMARY KEY,
	market       TEXT NOT NULL CHECK (market IN ('IN','US')),
	provider     TEXT NOT NULL CHECK (provider IN ('upstox','finnhub')),
	provider_key TEXT NOT NULL,
	symbol       TEXT NOT NULL,
	name         TEXT NOT NULL,
	kind         TEXT NOT NULL CHECK (kind IN ('index','stock')),
	updated_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS instruments_symbol ON instruments(symbol);

CREATE TABLE IF NOT EXISTS watchlist (
	user_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	instrument_id TEXT NOT NULL REFERENCES instruments(id),
	created_at    INTEGER NOT NULL,
	PRIMARY KEY (user_id, instrument_id)
);

CREATE TABLE IF NOT EXISTS rules (
	id            INTEGER PRIMARY KEY,
	user_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	instrument_id TEXT NOT NULL REFERENCES instruments(id),
	-- Step size for percent rules. Named before rise alerts existed.
	drop_pct      REAL NOT NULL,
	baseline      TEXT NOT NULL CHECK (baseline IN ('prev_close','day_high','fixed')),
	ref_price     REAL,
	direction     TEXT NOT NULL DEFAULT 'down' CHECK (direction IN ('down','up')),
	mode          TEXT NOT NULL DEFAULT 'percent' CHECK (mode IN ('percent','price')),
	enabled       INTEGER NOT NULL DEFAULT 1,
	version       INTEGER NOT NULL DEFAULT 1,
	created_at    INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS rules_instrument ON rules(instrument_id);

CREATE TABLE IF NOT EXISTS quotes (
	instrument_id TEXT PRIMARY KEY REFERENCES instruments(id),
	price         REAL NOT NULL,
	prev_close    REAL NOT NULL,
	day_high      REAL NOT NULL,
	day_low       REAL NOT NULL,
	quote_time    INTEGER NOT NULL,
	fetched_at    INTEGER NOT NULL
);

-- One row per rule, rule version, trading day and drop level. The UNIQUE
-- constraint is what makes alerts exactly-once across crashes and restarts.
CREATE TABLE IF NOT EXISTS alerts (
	id             INTEGER PRIMARY KEY,
	user_id        INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	rule_id        INTEGER REFERENCES rules(id) ON DELETE SET NULL,
	rule_version   INTEGER NOT NULL,
	instrument_id  TEXT NOT NULL,
	trading_day    TEXT NOT NULL,
	level          INTEGER NOT NULL,
	price          REAL NOT NULL,
	baseline_price REAL NOT NULL,
	drop_pct       REAL NOT NULL,
	title          TEXT NOT NULL,
	body           TEXT NOT NULL,
	created_at     INTEGER NOT NULL,
	UNIQUE (rule_id, rule_version, trading_day, level)
);
CREATE INDEX IF NOT EXISTS alerts_user ON alerts(user_id, created_at);

-- Outbox: written in the same transaction as the alert, delivered by a worker.
CREATE TABLE IF NOT EXISTS notifications (
	id              INTEGER PRIMARY KEY,
	user_id         INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	alert_id        INTEGER REFERENCES alerts(id) ON DELETE SET NULL,
	channel         TEXT NOT NULL CHECK (channel IN ('push','telegram')),
	title           TEXT NOT NULL,
	body            TEXT NOT NULL,
	status          TEXT NOT NULL CHECK (status IN ('pending','sent','failed','suppressed')),
	attempts        INTEGER NOT NULL DEFAULT 0,
	next_attempt_at INTEGER NOT NULL,
	last_error      TEXT,
	created_at      INTEGER NOT NULL,
	sent_at         INTEGER
);
CREATE INDEX IF NOT EXISTS notifications_pending ON notifications(status, next_attempt_at);

CREATE TABLE IF NOT EXISTS push_subscriptions (
	id         INTEGER PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	endpoint   TEXT NOT NULL UNIQUE,
	p256dh     TEXT NOT NULL,
	auth       TEXT NOT NULL,
	created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS user_settings (
	user_id            INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
	quiet_enabled      INTEGER NOT NULL DEFAULT 0,
	quiet_start        TEXT NOT NULL DEFAULT '23:00',
	quiet_end          TEXT NOT NULL DEFAULT '07:00',
	push_enabled       INTEGER NOT NULL DEFAULT 1,
	telegram_enabled   INTEGER NOT NULL DEFAULT 0,
	telegram_chat_id   TEXT,
	telegram_link_code TEXT
);

-- Upcoming earnings dates (US date, as published), refreshed from Finnhub.
CREATE TABLE IF NOT EXISTS earnings (
	instrument_id TEXT NOT NULL,
	date          TEXT NOT NULL,
	hour          TEXT NOT NULL,
	updated_at    INTEGER NOT NULL,
	PRIMARY KEY (instrument_id, date)
);

-- One row per reminder sent, so each user hears about each report once.
CREATE TABLE IF NOT EXISTS earnings_reminders (
	user_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	instrument_id TEXT NOT NULL,
	date          TEXT NOT NULL,
	created_at    INTEGER NOT NULL,
	PRIMARY KEY (user_id, instrument_id, date)
);

CREATE TABLE IF NOT EXISTS kv (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

func Open(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// SQLite allows one writer at a time; a single connection keeps writes
	// serialised and avoids SQLITE_BUSY under load.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	// The database holds password hashes and the push signing key.
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{DB: db}, nil
}

// Columns added after the first release. CREATE TABLE above already has them
// for new databases; older ones get them here.
var addedColumns = []struct{ table, column, def string }{
	{"rules", "direction", "TEXT NOT NULL DEFAULT 'down' CHECK (direction IN ('down','up'))"},
	{"rules", "mode", "TEXT NOT NULL DEFAULT 'percent' CHECK (mode IN ('percent','price'))"},
}

func migrate(db *sql.DB) error {
	for _, c := range addedColumns {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, c.table, c.column).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		if _, err := db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", c.table, c.column, c.def)); err != nil {
			return fmt.Errorf("add %s.%s: %w", c.table, c.column, err)
		}
	}
	return nil
}

func (s *Store) Close() error { return s.DB.Close() }

// Backup writes a consistent snapshot of the database to path.
func (s *Store) Backup(ctx context.Context, path string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s already exists", path)
	}
	_, err := s.DB.ExecContext(ctx, `VACUUM INTO ?`, path)
	return err
}

func (s *Store) GetKV(ctx context.Context, key string) (string, bool, error) {
	var v string
	err := s.DB.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

func (s *Store) SetKV(ctx context.Context, key, value string) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO kv(key, value) VALUES(?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

func Now() int64 { return time.Now().UnixMilli() }
