package alerts

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stock-alerts/internal/feed"
	"stock-alerts/internal/store"
)

// Tuesday 10:00 IST, inside Indian market hours.
var marketTime = time.Date(2026, 12, 22, 10, 0, 0, 0, store.IST)

var nifty = store.Instrument{ID: "NSE_INDEX|Nifty 50", Market: "IN", Provider: "upstox", ProviderKey: "NSE_INDEX|Nifty 50",
	Symbol: "NIFTY 50", Name: "Nifty 50", Kind: "index"}

func setup(t *testing.T) (*store.Store, int64, int64) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	res, err := st.DB.Exec(`INSERT INTO users(username, password_hash, created_at) VALUES('me', 'x', 0)`)
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := res.LastInsertId()
	if err := st.UpsertInstruments(ctx, []store.Instrument{nifty}); err != nil {
		t.Fatal(err)
	}
	ruleID, err := st.CreateRule(ctx, store.Rule{UserID: uid, InstrumentID: nifty.ID, Pct: 1, Baseline: "prev_close", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	// One push device so notifications get queued.
	if err := st.SavePushSubscription(ctx, store.PushSubscription{UserID: uid, Endpoint: "https://push.example/1", P256dh: "k", Auth: "a"}); err != nil {
		t.Fatal(err)
	}
	return st, uid, ruleID
}

func quote(price float64, at time.Time) store.Quote {
	return store.Quote{InstrumentID: nifty.ID, Price: price, PrevClose: 1000, DayHigh: 1010, DayLow: price,
		QuoteTime: at.UnixMilli(), FetchedAt: at.UnixMilli()}
}

func count(t *testing.T, st *store.Store, q string) int {
	t.Helper()
	var n int
	if err := st.DB.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCheckLevels(t *testing.T) {
	r := store.Rule{ID: 1, UserID: 1, Pct: 1, Baseline: "prev_close", Version: 1}
	cases := []struct {
		price float64
		level int
		ok    bool
	}{
		{1000, 0, false}, {995, 0, false}, {990, 1, true}, {985.5, 1, true}, {980, 2, true}, {1020, 0, false}, {969.99, 3, true},
	}
	for _, c := range cases {
		a, ok := Check(r, nifty, quote(c.price, marketTime))
		if ok != c.ok || (ok && a.Level != c.level) {
			t.Errorf("price %v: got level %d ok %v, want %d %v", c.price, a.Level, ok, c.level, c.ok)
		}
	}
}

func TestCheckBaselines(t *testing.T) {
	ref := 2000.0
	q := quote(990, marketTime)
	if a, ok := Check(store.Rule{Pct: 1.5, Baseline: "day_high"}, nifty, q); !ok || a.Level != 1 || a.BaselinePrice != 1010 {
		t.Errorf("day_high: %+v %v", a, ok)
	}
	if a, ok := Check(store.Rule{Pct: 10, Baseline: "fixed", RefPrice: &ref}, nifty, q); !ok || a.Level != 5 {
		t.Errorf("fixed: %+v %v", a, ok)
	}
	if _, ok := Check(store.Rule{Pct: 1, Baseline: "fixed"}, nifty, q); ok {
		t.Error("fixed rule without a price should never fire")
	}
}

func TestEvaluateFiresOncePerLevel(t *testing.T) {
	st, _, _ := setup(t)
	ctx := context.Background()
	e := &Engine{Store: st, Now: func() time.Time { return marketTime }}

	e.Evaluate(ctx, nifty, quote(989, marketTime))
	e.Evaluate(ctx, nifty, quote(988, marketTime)) // still level 1
	if n := count(t, st, `SELECT COUNT(*) FROM alerts`); n != 1 {
		t.Fatalf("alerts after level 1: %d, want 1", n)
	}
	e.Evaluate(ctx, nifty, quote(979, marketTime)) // level 2
	e.Evaluate(ctx, nifty, quote(995, marketTime)) // recovery: no alert
	e.Evaluate(ctx, nifty, quote(985, marketTime)) // back to level 1: already sent
	if n := count(t, st, `SELECT COUNT(*) FROM alerts`); n != 2 {
		t.Fatalf("alerts after level 2: %d, want 2", n)
	}
	if n := count(t, st, `SELECT COUNT(*) FROM notifications WHERE status = 'pending' AND channel = 'push'`); n != 2 {
		t.Fatalf("queued notifications: %d, want 2", n)
	}
}

func TestNoDuplicateAfterRestart(t *testing.T) {
	st, _, _ := setup(t)
	ctx := context.Background()
	(&Engine{Store: st, Now: func() time.Time { return marketTime }}).Evaluate(ctx, nifty, quote(985, marketTime))
	// A fresh engine has no memory; the database alone must prevent repeats.
	(&Engine{Store: st, Now: func() time.Time { return marketTime }}).Evaluate(ctx, nifty, quote(985, marketTime))
	if n := count(t, st, `SELECT COUNT(*) FROM alerts`); n != 1 {
		t.Fatalf("alerts: %d, want 1", n)
	}
	if n := count(t, st, `SELECT COUNT(*) FROM notifications`); n != 1 {
		t.Fatalf("notifications: %d, want 1", n)
	}
}

func TestResetsNextTradingDay(t *testing.T) {
	st, _, _ := setup(t)
	ctx := context.Background()
	next := marketTime.Add(24 * time.Hour)
	(&Engine{Store: st, Now: func() time.Time { return marketTime }}).Evaluate(ctx, nifty, quote(985, marketTime))
	(&Engine{Store: st, Now: func() time.Time { return next }}).Evaluate(ctx, nifty, quote(985, next))
	if n := count(t, st, `SELECT COUNT(DISTINCT trading_day) FROM alerts`); n != 2 {
		t.Fatalf("trading days with alerts: %d, want 2", n)
	}
}

func TestIgnoresStaleAndClosedMarket(t *testing.T) {
	st, _, _ := setup(t)
	ctx := context.Background()
	e := &Engine{Store: st, Now: func() time.Time { return marketTime }}
	e.Evaluate(ctx, nifty, quote(950, marketTime.Add(-20*time.Minute)))
	e.Evaluate(ctx, nifty, store.Quote{InstrumentID: nifty.ID, Price: 950, PrevClose: 1000}) // unknown trade time
	saturday := time.Date(2026, 12, 26, 10, 0, 0, 0, store.IST)
	(&Engine{Store: st, Now: func() time.Time { return saturday }}).Evaluate(ctx, nifty, quote(950, saturday))
	evening := time.Date(2026, 12, 22, 18, 0, 0, 0, store.IST)
	(&Engine{Store: st, Now: func() time.Time { return evening }}).Evaluate(ctx, nifty, quote(950, evening))
	if n := count(t, st, `SELECT COUNT(*) FROM alerts`); n != 0 {
		t.Fatalf("alerts: %d, want 0", n)
	}
}

func TestQuietHoursSuppressDelivery(t *testing.T) {
	st, uid, _ := setup(t)
	ctx := context.Background()
	if err := st.SaveSettings(ctx, uid, store.Settings{QuietEnabled: true, QuietStart: "09:30", QuietEnd: "11:00", PushEnabled: true}); err != nil {
		t.Fatal(err)
	}
	(&Engine{Store: st, Now: func() time.Time { return marketTime }}).Evaluate(ctx, nifty, quote(985, marketTime))
	if n := count(t, st, `SELECT COUNT(*) FROM notifications WHERE status = 'suppressed'`); n != 1 {
		t.Fatalf("suppressed notifications: %d, want 1", n)
	}
	if n := count(t, st, `SELECT COUNT(*) FROM alerts`); n != 1 {
		t.Fatal("alert should still be in history during quiet hours")
	}
}

func TestEditingRuleResetsState(t *testing.T) {
	st, uid, ruleID := setup(t)
	ctx := context.Background()
	e := &Engine{Store: st, Now: func() time.Time { return marketTime }}
	e.Evaluate(ctx, nifty, quote(985, marketTime))
	if err := st.UpdateRule(ctx, store.Rule{ID: ruleID, UserID: uid, Pct: 0.5, Baseline: "prev_close", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	e.Evaluate(ctx, nifty, quote(985, marketTime)) // 1.5% is level 3 of the new 0.5% rule
	var level int
	if err := st.DB.QueryRow(`SELECT level FROM alerts ORDER BY id DESC LIMIT 1`).Scan(&level); err != nil {
		t.Fatal(err)
	}
	if n := count(t, st, `SELECT COUNT(*) FROM alerts`); n != 2 || level != 3 {
		t.Fatalf("alerts %d, last level %d; want 2 and 3", n, level)
	}
}

func TestRiseLevels(t *testing.T) {
	ref := 900.0
	r := store.Rule{ID: 1, UserID: 1, Direction: "up", Mode: "percent", Pct: 2, Baseline: "prev_close", Version: 1}
	q := quote(1000, marketTime)
	cases := []struct {
		price float64
		level int
		ok    bool
	}{{1000, 0, false}, {1019, 0, false}, {1020, 1, true}, {1041, 2, true}, {980, 0, false}}
	for _, c := range cases {
		q.Price = c.price
		a, ok := Check(r, nifty, q)
		if ok != c.ok || (ok && a.Level != c.level) {
			t.Errorf("price %v: level %d ok %v, want %d %v", c.price, a.Level, ok, c.level, c.ok)
		}
		if ok && !strings.Contains(a.Title, "▲") {
			t.Errorf("rise title %q", a.Title)
		}
	}
	// Up 10% from a buy price of 900.
	q.Price = 990
	if a, ok := Check(store.Rule{Direction: "up", Pct: 10, Baseline: "fixed", RefPrice: &ref}, nifty, q); !ok || a.Level != 1 {
		t.Errorf("rise from fixed: %+v %v", a, ok)
	}
	// A rise from today's high is meaningless and never fires.
	q.Price, q.DayHigh = 2000, 1000
	if _, ok := Check(store.Rule{Direction: "up", Pct: 1, Baseline: "day_high"}, nifty, q); ok {
		t.Error("rise from day high should not fire")
	}
}

func TestTargetChecks(t *testing.T) {
	above, below := 1050.0, 950.0
	q := quote(1049.99, marketTime)
	up := store.Rule{Direction: "up", Mode: "price", RefPrice: &above}
	down := store.Rule{Direction: "down", Mode: "price", RefPrice: &below}
	if _, ok := Check(up, nifty, q); ok {
		t.Error("below the target should not fire an above-target rule")
	}
	q.Price = 1050
	a, ok := Check(up, nifty, q)
	if !ok || !a.DisableRule || a.Title != "NIFTY 50 above 1,050.00" {
		t.Errorf("above target: %+v %v", a, ok)
	}
	if _, ok := Check(down, nifty, q); ok {
		t.Error("above the target should not fire a below-target rule")
	}
	q.Price = 949
	if a, ok := Check(down, nifty, q); !ok || a.Title != "NIFTY 50 below 950.00" {
		t.Errorf("below target: %+v %v", a, ok)
	}
}

func TestTargetFiresOnceThenRearmsWhenTurnedBackOn(t *testing.T) {
	st, uid, _ := setup(t)
	ctx := context.Background()
	target := 1100.0
	id, err := st.CreateRule(ctx, store.Rule{UserID: uid, InstrumentID: nifty.ID, Direction: "up", Mode: "price",
		Baseline: "fixed", RefPrice: &target, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st, Now: func() time.Time { return marketTime }}
	e.Evaluate(ctx, nifty, quote(1101, marketTime))
	e.Evaluate(ctx, nifty, quote(1105, marketTime))
	next := marketTime.Add(24 * time.Hour)
	(&Engine{Store: st, Now: func() time.Time { return next }}).Evaluate(ctx, nifty, quote(1110, next))
	q := fmt.Sprintf(`SELECT COUNT(*) FROM alerts WHERE rule_id = %d`, id)
	if n := count(t, st, q); n != 1 {
		t.Fatalf("target alerts %d, want exactly 1", n)
	}
	var enabled int
	st.DB.QueryRow(`SELECT enabled FROM rules WHERE id = ?`, id).Scan(&enabled)
	if enabled != 0 {
		t.Fatal("target rule should switch off after firing")
	}
	// Turning it back on (an edit) re-arms it.
	if err := st.UpdateRule(ctx, store.Rule{ID: id, UserID: uid, Direction: "up", Mode: "price", Baseline: "fixed",
		RefPrice: &target, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	(&Engine{Store: st, Now: func() time.Time { return next }}).Evaluate(ctx, nifty, quote(1110, next))
	if n := count(t, st, q); n != 2 {
		t.Fatalf("after re-arming: %d alerts, want 2", n)
	}
}

func TestFormatPrice(t *testing.T) {
	us := store.Instrument{Market: "US", Kind: "stock"}
	inStock := store.Instrument{Market: "IN", Kind: "stock"}
	cases := map[string]string{
		FormatPrice(nifty, 23450.1):     "23,450.10",
		FormatPrice(inStock, 1234567.5): "₹12,34,567.50",
		FormatPrice(us, 1234567.5):      "$1,234,567.50",
		FormatPrice(us, 99):             "$99.00",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
}

func TestTradingDayUsesExchangeTime(t *testing.T) {
	// 2026-12-23 01:00 IST is still 2026-12-22 in New York.
	at := time.Date(2026, 12, 23, 1, 0, 0, 0, store.IST)
	if d := feed.TradingDay("US", at); d != "2026-12-22" {
		t.Errorf("US trading day %s", d)
	}
	if d := feed.TradingDay("IN", at); d != "2026-12-23" {
		t.Errorf("IN trading day %s", d)
	}
}
