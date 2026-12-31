package feed

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stock-alerts/internal/store"
)

func TestUpstoxParsesQuotes(t *testing.T) {
	var gotAuth, gotKeys string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotKeys = r.URL.Query().Get("instrument_key")
		if r.URL.Path != "/v3/market-quote/quotes" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.Write([]byte(`{"status":"success","data":{
			"NSE_INDEX:Nifty 50":{"instrument_token":"NSE_INDEX|Nifty 50","last_price":23450.5,"prev_close_price":23700,
				"net_change":-249.5,"last_trade_time":"1766379600000","ohlc":{"open":23690,"high":23720,"low":23400,"close":23450.5}},
			"NSE_EQ:NHPC":{"instrument_token":"NSE_EQ|INE848E01016","last_price":76.59,"prev_close_price":0,"net_change":0.79,
				"ohlc":{"high":77.25,"low":75.95}}}}`))
	}))
	defer srv.Close()
	u := NewUpstox("tok")
	u.BaseURL = srv.URL
	ins := []store.Instrument{
		{ID: "NSE_INDEX|Nifty 50", ProviderKey: "NSE_INDEX|Nifty 50"},
		{ID: "NSE_EQ|INE848E01016", ProviderKey: "NSE_EQ|INE848E01016"},
	}
	quotes, err := u.Fetch(context.Background(), ins)
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer tok" || gotKeys != "NSE_INDEX|Nifty 50,NSE_EQ|INE848E01016" {
		t.Errorf("auth %q keys %q", gotAuth, gotKeys)
	}
	byID := map[string]store.Quote{}
	for _, q := range quotes {
		byID[q.InstrumentID] = q
	}
	n := byID["NSE_INDEX|Nifty 50"]
	if n.Price != 23450.5 || n.PrevClose != 23700 || n.DayHigh != 23720 || n.QuoteTime != 1766379600000 {
		t.Errorf("nifty %+v", n)
	}
	h := byID["NSE_EQ|INE848E01016"]
	// Missing previous close is derived from the net change; missing trade
	// time is left at 0 for the poller to fill in.
	if h.PrevClose < 75.79 || h.PrevClose > 75.81 || h.QuoteTime != 0 {
		t.Errorf("nhpc %+v", h)
	}
}

func TestUpstoxAuthError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"status":"error","errors":[{"errorCode":"UDAPI100050","message":"Invalid token"}]}`))
	}))
	defer srv.Close()
	u := NewUpstox("bad")
	u.BaseURL = srv.URL
	_, err := u.Fetch(context.Background(), []store.Instrument{{ID: "x", ProviderKey: "x"}})
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("got %v, want ErrAuth", err)
	}
}

func TestUpstoxSplitsGlobalIndices(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path+"?"+r.URL.RawQuery)
		if r.URL.Path == "/v3/market-quote/quotes" {
			// NSE fails; the global group must still come through.
			w.WriteHeader(http.StatusInternalServerError)
			w.Write([]byte(`{"status":"error","errors":[{"errorCode":"X","message":"boom"}]}`))
			return
		}
		w.Write([]byte(`{"status":"success","data":{"GLOBAL_INDEX:^GSPC":{"last_price":6100.5,"instrument_token":"GLOBAL_INDEX|^GSPC","ltq":0,"volume":0,"cp":6150}}}`))
	}))
	defer srv.Close()
	u := NewUpstox("tok")
	u.BaseURL = srv.URL
	quotes, err := u.Fetch(context.Background(), []store.Instrument{
		{ID: "NSE_INDEX|Nifty 50", ProviderKey: "NSE_INDEX|Nifty 50"},
		{ID: "GLOBAL_INDEX|^GSPC", ProviderKey: "GLOBAL_INDEX|^GSPC"},
	})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("want NSE error reported, got %v", err)
	}
	if len(quotes) != 1 || quotes[0].Price != 6100.5 || quotes[0].PrevClose != 6150 || quotes[0].DayHigh != 0 {
		t.Fatalf("global quote %+v", quotes)
	}
	want := []string{
		"/v3/market-quote/quotes?instrument_key=NSE_INDEX%7CNifty%2050",
		"/v3/market-quote/ltp?instrument_key=GLOBAL_INDEX%7C%5EGSPC",
	}
	if strings.Join(paths, " ") != strings.Join(want, " ") {
		t.Errorf("requests %v, want %v", paths, want)
	}
}

func TestPollerTracksHighWhenMissing(t *testing.T) {
	_, stub, p, now := pollerSetup(t)
	var got []store.Quote
	p.OnQuote = func(_ context.Context, _ store.Instrument, q store.Quote) { got = append(got, q) }
	ctx := context.Background()
	for _, price := range []float64{100, 104, 101} {
		stub.quotes = []store.Quote{{InstrumentID: "NSE_INDEX|Nifty 50", Price: price, PrevClose: 99, FetchedAt: now.UnixMilli()}}
		p.Tick(ctx)
	}
	next := now.Add(24 * time.Hour)
	stub.quotes = []store.Quote{{InstrumentID: "NSE_INDEX|Nifty 50", Price: 98, PrevClose: 101, FetchedAt: next.UnixMilli()}}
	p.Tick(ctx)
	highs := []float64{got[0].DayHigh, got[1].DayHigh, got[2].DayHigh, got[3].DayHigh}
	if highs[0] != 100 || highs[1] != 104 || highs[2] != 104 || highs[3] != 98 {
		t.Fatalf("tracked highs %v, want [100 104 104 98]", highs)
	}
}

func TestFinnhubEarningsCalendar(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Path + "?" + r.URL.RawQuery
		w.Write([]byte(`{"earningsCalendar":[{"date":"2027-01-27","epsActual":null,"epsEstimate":2.6,"hour":"amc","quarter":1,"symbol":"AAPL","year":2027}]}`))
	}))
	defer srv.Close()
	f := NewFinnhub("key")
	f.BaseURL, f.Gap = srv.URL, 0
	list, err := f.EarningsCalendar(context.Background(), "2027-01-20", "2027-01-30")
	if err != nil {
		t.Fatal(err)
	}
	if gotQuery != "/calendar/earnings?from=2027-01-20&to=2027-01-30" {
		t.Errorf("request %s", gotQuery)
	}
	if len(list) != 1 || list[0] != (Earning{Symbol: "AAPL", Date: "2027-01-27", Hour: "amc"}) {
		t.Fatalf("parsed %+v", list)
	}
}

func TestFinnhubQuoteAndSearch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Finnhub-Token") != "key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/quote":
			if r.URL.Query().Get("symbol") == "NOPE" {
				w.Write([]byte(`{"c":0,"d":null,"dp":null,"h":0,"l":0,"o":0,"pc":0,"t":0}`))
				return
			}
			w.Write([]byte(`{"c":250.5,"d":-5,"dp":-1.96,"h":256,"l":249,"o":255,"pc":255.5,"t":1766437200}`))
		case "/search":
			w.Write([]byte(`{"count":3,"result":[
				{"description":"APPLE INC","displaySymbol":"AAPL","symbol":"AAPL","type":"Common Stock"},
				{"description":"APPLE INC","displaySymbol":"AAPL.MX","symbol":"AAPL.MX","type":"Common Stock"},
				{"description":"APPLE WARRANT","displaySymbol":"APLW","symbol":"APLW","type":"Warrant"}]}`))
		}
	}))
	defer srv.Close()
	f := NewFinnhub("key")
	f.BaseURL, f.Gap = srv.URL, 0
	quotes, err := f.Fetch(context.Background(), []store.Instrument{USStock("AAPL", "Apple"), USStock("NOPE", "")})
	if err != nil {
		t.Fatal(err)
	}
	if len(quotes) != 1 || quotes[0].Price != 250.5 || quotes[0].PrevClose != 255.5 || quotes[0].QuoteTime != 1766437200000 {
		t.Fatalf("quotes %+v", quotes)
	}
	res, err := f.Search(context.Background(), "apple")
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].ID != "US:AAPL" {
		t.Fatalf("search %+v", res)
	}
	bad := NewFinnhub("wrong")
	bad.BaseURL, bad.Gap = srv.URL, 0
	if _, err := bad.Fetch(context.Background(), []store.Instrument{USStock("AAPL", "")}); !errors.Is(err, ErrAuth) {
		t.Fatalf("got %v, want ErrAuth", err)
	}
}

func TestFinnhubRateLimiterSpacesCalls(t *testing.T) {
	f := NewFinnhub("k")
	f.Gap = 50 * time.Millisecond
	start := time.Now()
	for range 3 {
		if err := f.wait(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if el := time.Since(start); el < 100*time.Millisecond {
		t.Fatalf("3 calls took %v, want >= 100ms", el)
	}
}

type stubProvider struct {
	quotes []store.Quote
	err    error
}

func (s *stubProvider) Name() string  { return "upstox" }
func (s *stubProvider) MaxBatch() int { return 500 }
func (s *stubProvider) Fetch(context.Context, []store.Instrument) ([]store.Quote, error) {
	return s.quotes, s.err
}

func pollerSetup(t *testing.T) (*store.Store, *stubProvider, *Poller, *time.Time) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	st.DB.Exec(`INSERT INTO users(id, username, password_hash, created_at) VALUES(1, 'me', 'x', 0)`)
	in := store.Instrument{ID: "NSE_INDEX|Nifty 50", Market: "IN", Provider: "upstox", ProviderKey: "NSE_INDEX|Nifty 50",
		Symbol: "NIFTY", Name: "Nifty 50", Kind: "index"}
	if err := st.UpsertInstruments(ctx, []store.Instrument{in}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddToWatchlist(ctx, 1, in.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, IST)
	stub := &stubProvider{}
	p := &Poller{Provider: stub, Store: st, Configured: true, FastEvery: time.Second, SlowEvery: time.Minute,
		Now: func() time.Time { return now }}
	return st, stub, p, &now
}

func TestPollerFillsTradeTimeFromPriceChanges(t *testing.T) {
	_, stub, p, now := pollerSetup(t)
	var got []store.Quote
	p.OnQuote = func(_ context.Context, _ store.Instrument, q store.Quote) { got = append(got, q) }
	ctx := context.Background()

	stub.quotes = []store.Quote{{InstrumentID: "NSE_INDEX|Nifty 50", Price: 100, PrevClose: 101, FetchedAt: now.UnixMilli()}}
	p.Tick(ctx)
	stub.quotes[0].FetchedAt = now.Add(5 * time.Second).UnixMilli()
	p.Tick(ctx)
	stub.quotes = []store.Quote{{InstrumentID: "NSE_INDEX|Nifty 50", Price: 99, PrevClose: 101, FetchedAt: now.Add(10 * time.Second).UnixMilli()}}
	p.Tick(ctx)

	if len(got) != 3 {
		t.Fatalf("got %d quotes", len(got))
	}
	// Unchanged prices stay "unknown age" so holiday prices never alert.
	if got[0].QuoteTime != 0 || got[1].QuoteTime != 0 {
		t.Errorf("unchanged quotes should have no trade time: %d %d", got[0].QuoteTime, got[1].QuoteTime)
	}
	if got[2].QuoteTime != now.Add(10*time.Second).UnixMilli() {
		t.Errorf("changed quote time %d", got[2].QuoteTime)
	}
}

func TestPollerStates(t *testing.T) {
	_, stub, p, now := pollerSetup(t)
	var changes []string
	p.OnState = func(prev, cur Status) { changes = append(changes, prev.State+">"+cur.State) }
	ctx := context.Background()

	stub.quotes = nil
	p.Tick(ctx)
	stub.err = errors.New("timeout")
	p.Tick(ctx)
	if s := p.Status(); s.State != StateOK || !strings.Contains(s.Message, "retrying") {
		t.Fatalf("brief failure should stay ok with a message: %+v", s)
	}
	*now = now.Add(4 * time.Minute)
	p.Tick(ctx)
	if s := p.Status(); s.State != StateDown || !s.MarketOpen {
		t.Fatalf("want down during market hours: %+v", s)
	}
	stub.err = nil
	p.Tick(ctx)
	stub.err = ErrAuth
	p.Tick(ctx)
	want := []string{"starting>ok", "ok>down", "down>ok", "ok>auth_error"}
	if strings.Join(changes, ",") != strings.Join(want, ",") {
		t.Fatalf("state changes %v, want %v", changes, want)
	}
}

func TestPollerIntervalsAndConfig(t *testing.T) {
	_, _, p, now := pollerSetup(t)
	ctx := context.Background()
	if d := p.Tick(ctx); d != time.Second {
		t.Errorf("open market interval %v", d)
	}
	*now = time.Date(2026, 12, 25, 12, 0, 0, 0, IST).AddDate(0, 0, 1) // Saturday
	if d := p.Tick(ctx); d != time.Minute {
		t.Errorf("closed market interval %v", d)
	}
	p.Configured = false
	p.Tick(ctx)
	if s := p.Status(); s.State != StateNotConfigured {
		t.Errorf("state %s", s.State)
	}
}

func TestMarketHours(t *testing.T) {
	cases := []struct {
		market string
		at     time.Time
		open   bool
	}{
		{"IN", time.Date(2026, 12, 22, 9, 14, 0, 0, IST), false},
		{"IN", time.Date(2026, 12, 22, 9, 15, 0, 0, IST), true},
		{"IN", time.Date(2026, 12, 22, 15, 29, 0, 0, IST), true},
		{"IN", time.Date(2026, 12, 22, 15, 30, 0, 0, IST), false},
		{"IN", time.Date(2026, 12, 26, 11, 0, 0, 0, IST), false}, // Saturday
		{"US", time.Date(2026, 12, 22, 20, 0, 0, 0, IST), true},  // 9:30 New York
		{"US", time.Date(2026, 12, 23, 2, 29, 0, 0, IST), true},  // 15:59 New York
		{"US", time.Date(2026, 12, 23, 2, 30, 0, 0, IST), false}, // 16:00 New York
		{"US", time.Date(2026, 7, 14, 19, 0, 0, 0, IST), true},   // summer time: 9:30 New York
	}
	for _, c := range cases {
		if got := IsOpen(c.market, c.at); got != c.open {
			t.Errorf("%s at %v: open=%v want %v", c.market, c.at, got, c.open)
		}
	}
}
