package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// A database created before rise and target alerts existed must gain the new
// columns on open, with existing rules staying drop alerts.
func TestMigrateAddsRuleColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`
		CREATE TABLE users (id INTEGER PRIMARY KEY, username TEXT NOT NULL UNIQUE, password_hash TEXT NOT NULL, created_at INTEGER NOT NULL);
		CREATE TABLE instruments (id TEXT PRIMARY KEY, market TEXT NOT NULL, provider TEXT NOT NULL, provider_key TEXT NOT NULL,
			symbol TEXT NOT NULL, name TEXT NOT NULL, kind TEXT NOT NULL, updated_at INTEGER NOT NULL);
		CREATE TABLE rules (id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			instrument_id TEXT NOT NULL REFERENCES instruments(id), drop_pct REAL NOT NULL,
			baseline TEXT NOT NULL CHECK (baseline IN ('prev_close','day_high','fixed')), ref_price REAL,
			enabled INTEGER NOT NULL DEFAULT 1, version INTEGER NOT NULL DEFAULT 1, created_at INTEGER NOT NULL);
		INSERT INTO users VALUES (1, 'me', 'x', 0);
		INSERT INTO instruments VALUES ('US:AAPL', 'US', 'finnhub', 'AAPL', 'AAPL', 'Apple', 'stock', 0);
		INSERT INTO rules(user_id, instrument_id, drop_pct, baseline, created_at) VALUES (1, 'US:AAPL', 3, 'prev_close', 0);
	`); err != nil {
		t.Fatal(err)
	}
	old.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rules, err := st.Rules(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 1 || rules[0].Direction != "down" || rules[0].Mode != "percent" || rules[0].Pct != 3 {
		t.Fatalf("migrated rule %+v", rules)
	}
	// Opening again must not try to add the columns twice.
	st.Close()
	st2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	st2.Close()
}
