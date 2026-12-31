package earnings

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stock-alerts/internal/feed"
	"stock-alerts/internal/store"
)

type fakeSource struct {
	events   []feed.Earning
	from, to string
}

func (f *fakeSource) EarningsCalendar(_ context.Context, from, to string) ([]feed.Earning, error) {
	f.from, f.to = from, to
	return f.events, nil
}

func setup(t *testing.T, now time.Time, events ...feed.Earning) (*Service, *store.Store, *fakeSource, int64) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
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
	if err := st.UpsertInstruments(ctx, []store.Instrument{feed.USStock("AAPL", "Apple Inc"), feed.USStock("MSFT", "Microsoft Corp")}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddToWatchlist(ctx, uid, "US:AAPL"); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePushSubscription(ctx, store.PushSubscription{UserID: uid, Endpoint: "https://push.example/1", P256dh: "k", Auth: "a"}); err != nil {
		t.Fatal(err)
	}
	src := &fakeSource{events: events}
	clock := now
	return &Service{Store: st, Source: src, Now: func() time.Time { return clock }}, st, src, uid
}

func count(t *testing.T, st *store.Store, q string) int {
	t.Helper()
	var n int
	if err := st.DB.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Wednesday 30 Dec 2026, 10:00 IST.
var wed10am = time.Date(2026, 12, 30, 10, 0, 0, 0, store.IST)

func TestRefreshStoresWindowAndSkipsDottedSymbols(t *testing.T) {
	s, st, src, _ := setup(t, wed10am,
		feed.Earning{Symbol: "AAPL", Date: "2026-12-31", Hour: "amc"},
		feed.Earning{Symbol: "BRK.B", Date: "2026-12-31", Hour: "bmo"},
		feed.Earning{Symbol: "BAD", Date: "not-a-date"},
	)
	n, err := s.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || count(t, st, `SELECT COUNT(*) FROM earnings`) != 1 {
		t.Fatalf("stored %d events, want 1", n)
	}
	if src.from != "2026-12-29" || src.to != "2027-01-13" {
		t.Errorf("window %s..%s", src.from, src.to)
	}
}

func TestRefreshDropsMovedDates(t *testing.T) {
	s, st, src, _ := setup(t, wed10am, feed.Earning{Symbol: "AAPL", Date: "2026-12-31", Hour: "amc"})
	ctx := context.Background()
	s.Refresh(ctx)
	src.events = []feed.Earning{{Symbol: "AAPL", Date: "2027-01-05", Hour: "amc"}}
	s.Refresh(ctx)
	var date string
	if err := st.DB.QueryRow(`SELECT group_concat(date) FROM earnings`).Scan(&date); err != nil || date != "2027-01-05" {
		t.Fatalf("dates %q err %v, want only the new date", date, err)
	}
}

func TestDashboardFlagsOnlyTomorrow(t *testing.T) {
	s, st, _, uid := setup(t, wed10am, feed.Earning{Symbol: "AAPL", Date: "2026-12-31", Hour: "amc"})
	ctx := context.Background()
	s.Refresh(ctx)
	st.AddToWatchlist(ctx, uid, "US:MSFT")
	items, err := st.Watchlist(ctx, uid, store.ISTTomorrow(wed10am))
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		switch it.ID {
		case "US:AAPL":
			if it.EarningsTomorrow == nil || it.EarningsTomorrow.Hour != "amc" {
				t.Errorf("AAPL should be flagged: %+v", it.EarningsTomorrow)
			}
		case "US:MSFT":
			if it.EarningsTomorrow != nil {
				t.Error("MSFT has no earnings and should not be flagged")
			}
		}
	}
	// On the earnings day itself the badge is gone.
	items, _ = st.Watchlist(ctx, uid, store.ISTTomorrow(wed10am.AddDate(0, 0, 1)))
	for _, it := range items {
		if it.EarningsTomorrow != nil {
			t.Errorf("%s flagged on the wrong day", it.ID)
		}
	}
}

func TestRemindOncePerUserAndReport(t *testing.T) {
	s, st, _, _ := setup(t, wed10am,
		feed.Earning{Symbol: "AAPL", Date: "2026-12-31", Hour: "amc"},
		feed.Earning{Symbol: "MSFT", Date: "2026-12-31", Hour: "amc"}, // not on the watchlist
		feed.Earning{Symbol: "AAPL", Date: "2027-01-01"},              // not tomorrow
	)
	ctx := context.Background()
	s.Refresh(ctx)
	n, err := s.Remind(ctx)
	if err != nil || n != 1 {
		t.Fatalf("queued %d err %v, want 1", n, err)
	}
	// A later check, or a restarted server, must not repeat it.
	again := &Service{Store: st, Source: s.Source, Now: s.Now}
	if n, _ := again.Remind(ctx); n != 0 {
		t.Fatalf("repeat queued %d", n)
	}
	var title, body string
	if err := st.DB.QueryRow(`SELECT title, body FROM notifications`).Scan(&title, &body); err != nil {
		t.Fatal(err)
	}
	if title != "AAPL earnings tomorrow" || !strings.Contains(body, "Thu, 31 Dec") || !strings.Contains(body, "after the US market closes") {
		t.Errorf("notification %q / %q", title, body)
	}
}

func TestRemindWaitsUntilNineIST(t *testing.T) {
	early := time.Date(2026, 12, 30, 8, 59, 0, 0, store.IST)
	s, st, _, _ := setup(t, early, feed.Earning{Symbol: "AAPL", Date: "2026-12-31", Hour: "bmo"})
	ctx := context.Background()
	s.Refresh(ctx)
	if n, _ := s.Remind(ctx); n != 0 {
		t.Fatalf("queued %d before 9 AM", n)
	}
	if count(t, st, `SELECT COUNT(*) FROM notifications`) != 0 {
		t.Fatal("nothing should be queued before 9 AM")
	}
}

func TestHourLabel(t *testing.T) {
	if HourLabel("bmo") != "before the US market opens" || HourLabel("") != "time not announced yet" {
		t.Fatal("unexpected labels")
	}
}
