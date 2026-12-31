package news

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"stock-alerts/internal/feed"
	"stock-alerts/internal/store"
)

func item(headline, summary, link string, at int64) feed.NewsItem {
	return feed.NewsItem{Headline: headline, Summary: summary, URL: link, PublishedAt: at, Source: "Test"}
}

func TestRelevantMatchesTickerCaseSensitivelyAndName(t *testing.T) {
	now := store.Instrument{Symbol: "NOW", Name: "SERVICENOW INC", Kind: "stock", Market: "US"}
	items := []feed.NewsItem{
		item("Buy these 3 stocks now", "", "https://x/1", 1),
		item("ServiceNow beats estimates", "", "https://x/2", 2),
		item("Tech rally", "Shares of NOW rose 3%", "https://x/3", 3),
	}
	got := Relevant(items, now)
	if len(got) != 2 || got[0].URL != "https://x/2" || got[1].URL != "https://x/3" {
		t.Fatalf("relevant %+v", got)
	}
	// A name that matches the ticker still matches in any case.
	meta := store.Instrument{Symbol: "META", Name: "Meta Platforms Inc"}
	if got := Relevant([]feed.NewsItem{item("Meta cuts jobs", "", "https://x/4", 4), item("Markets fall", "", "https://x/5", 5)}, meta); len(got) != 1 {
		t.Fatalf("Meta relevance %+v", got)
	}
	// With no mention at all, show everything rather than nothing.
	apple := store.Instrument{Symbol: "AAPL", Name: "Apple Inc"}
	if got := Relevant(items, apple); len(got) != 3 {
		t.Fatalf("fallback returned %d items", len(got))
	}
}

func TestNameKeyword(t *testing.T) {
	cases := map[string]string{"APPLE INC": "APPLE", "The Walt Disney Co": "Walt", "NVIDIA Corp": "NVIDIA", "3M Co": "", "": ""}
	for in, want := range cases {
		if got := nameKeyword(in); got != want {
			t.Errorf("nameKeyword(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanSortsDedupesAndDropsUnsafeLinks(t *testing.T) {
	long := strings.Repeat("a", 400)
	items := []feed.NewsItem{
		item("Old", "", "https://x/old", 1),
		item("New", long, "https://x/new", 9),
		item("new", "", "https://x/dupe", 5),
		item("Evil", "", "javascript:alert(1)", 8),
		item("  ", "", "https://x/blank", 7),
	}
	got := top(usable(items))
	if len(got) != 2 || got[0].Headline != "New" || got[1].Headline != "Old" {
		t.Fatalf("clean %+v", got)
	}
	if n := len([]rune(got[0].Summary)); n != maxSummary+1 || !strings.HasSuffix(got[0].Summary, "…") {
		t.Errorf("summary length %d", n)
	}
	var many []feed.NewsItem
	for i := range 20 {
		many = append(many, item(fmt.Sprint("h", i), "", "https://x/", int64(i)))
	}
	if len(top(usable(many))) != maxItems {
		t.Error("should keep at most maxItems")
	}
}

// Real headlines from 31 Dec 2026 that tuned the rules.
func TestIsBig(t *testing.T) {
	meta := feed.USStock("META", "Meta Platforms Inc")
	goog := feed.USStock("GOOGL", "Alphabet Inc")
	nvda := feed.USStock("NVDA", "NVIDIA Corp")
	msft := feed.USStock("MSFT", "Microsoft Corp")
	ant := feed.USStock("ANT", "Anthropic")
	uber := feed.USStock("UBER", "Uber Technologies Inc")
	mu := feed.USStock("MU", "Micron Technology Inc")
	amzn := feed.USStock("AMZN", "Amazon.com Inc")
	aapl := feed.USStock("AAPL", "Apple Inc")
	tsla := feed.USStock("TSLA", "Tesla Inc")
	cases := []struct {
		in       store.Instrument
		headline string
		big      bool
	}{
		{meta, "Meta Canceled 6,000 Open Roles on Top of 8,000 Layoffs as AI Replaces Hiring", true},
		{meta, "Snap joins Meta in striking historic social media settlement over child safety", true},
		{tsla, "Bad Timing for Tesla: Its Door Handle Probe Now Covers 3.7 Million Vehicles Across 5 Models", true},
		{goog, "Cybersecurity Stocks Rise After Alphabet Discloses Google Gemini Breach", true},
		{nvda, "Morgan Stanley upgrades Nvidia to Overweight", true},
		{nvda, "Nvidia upgraded to Buy at BofA on data center demand", true},
		{nvda, "Nvidia downgraded by Jefferies on valuation", true},
		{nvda, "Analysts downgrade Nvidia after export curbs", true},
		{nvda, "Nvidia beats estimates as data center revenue jumps", true},
		{ant, "Anthropic’s IPO Raised Nearly 6x Every European IPO of 2026 Combined", true},
		// A product upgrade isn't an analyst upgrade.
		{aapl, "Your Apple iPhone upgrade may soon get more expensive", false},
		{aapl, "Apple upgrades Siri with a new AI model", false},
		// The company isn't the subject of the event.
		{nvda, "Google's Quiet AI Chip Surge Puts Nvidia Stock on Alert", false},
		{msft, "IREN Co-CEO Touts Microsoft, Nvidia Wins As Bitcoin Mining Era Winds Down", false},
		{uber, "Bitcoin Was The ‘Biggest Loser’ Of 2026, Says Early Uber Investor Jason Calacanis", false},
		// No event, opinion pieces, comparisons and roundups.
		{mu, "Micron Technology (NASDAQ:MU) Delivers High Growth and Improving Fundamentals Across Earnings", false},
		{meta, "Meta’s S&P Warning vs. Oracle’s Downgrade Risk: Which AI Spender Hits the Ceiling?", false},
		{msft, "CoreWeave Could Become a Microsoft Takeover Target Near Build Cost", false},
		{amzn, "Amazon: What I Got Wrong About AI Capex (Rating Upgrade)", false},
		{ant, "Wall Street Wrap: Analysts Back SPCX, SHOP and ANT– GEV, PANW, PEP Draw Downgrades", false},
		{goog, "Should You Sell Alphabet Stock After an Attacker Copied Code From 2 Gemini Models?", false},
		{nvda, "3 Stocks Like Nvidia That Could Surge in 2027", false},
	}
	for _, c := range cases {
		if got := IsBig(c.headline, c.in); got != c.big {
			t.Errorf("IsBig(%q) = %v, want %v", c.headline, got, c.big)
		}
	}
}

func TestMarkBigAndHighlight(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	ms := func(h time.Duration) int64 { return now.Add(-h).UnixMilli() }
	meta := feed.USStock("META", "Meta Platforms Inc")
	items := []feed.NewsItem{
		item("Meta announces layoffs", "", "https://x/1", ms(2*time.Hour)),
		item("Meta faces FTC probe", "", "https://x/2", ms(30*time.Hour)), // older than 24h
		item("Meta shares edge higher", "", "https://x/3", ms(time.Hour)),
		item("Meta settlement approved", "", "https://x/4", ms(5*time.Hour)),
	}
	markBig(items, meta, "Finnhub", now)
	if !items[0].Big || items[1].Big || items[2].Big || !items[3].Big {
		t.Fatalf("big flags %v %v %v %v", items[0].Big, items[1].Big, items[2].Big, items[3].Big)
	}
	h := highlightOf(items)
	if h == nil || h.Count != 2 || h.Headline != "Meta announces layoffs" {
		t.Fatalf("highlight %+v", h)
	}
	got := top(items)
	if !got[0].Big || !got[1].Big || got[2].Big {
		t.Fatalf("big news should come first: %+v", got)
	}

	// Any recent Upstox article counts, since Upstox publishes few.
	ind := []feed.NewsItem{item("Reliance board meets on Friday", "", "https://u/1", ms(3*time.Hour)), item("Old", "", "https://u/2", ms(48*time.Hour))}
	markBig(ind, store.Instrument{Symbol: "RELIANCE"}, "Upstox", now)
	if !ind[0].Big || ind[1].Big {
		t.Fatalf("upstox flags %v %v", ind[0].Big, ind[1].Big)
	}
}

func TestScanFlagsWatchedStocks(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-3 * time.Hour).Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("symbol") {
		case "META":
			fmt.Fprintf(w, `[{"datetime":%d,"headline":"Meta announces 8,000 layoffs","source":"Reuters","url":"https://r/1"}]`, recent)
		default:
			fmt.Fprintf(w, `[{"datetime":%d,"headline":"Apple shares edge higher","source":"Reuters","url":"https://r/2"}]`, recent)
		}
	}))
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	st.DB.Exec(`INSERT INTO users(id, username, password_hash, created_at) VALUES(1, 'me', 'x', 0)`)
	st.UpsertInstruments(ctx, []store.Instrument{feed.USStock("META", "Meta Platforms Inc"), feed.USStock("AAPL", "Apple Inc"),
		{ID: "NSE_INDEX|Nifty 50", Market: "IN", Provider: "upstox", ProviderKey: "NSE_INDEX|Nifty 50", Symbol: "NIFTY", Name: "Nifty 50", Kind: "index"}})
	for _, id := range []string{"US:META", "US:AAPL", "NSE_INDEX|Nifty 50"} {
		st.AddToWatchlist(ctx, 1, id)
	}
	fh := feed.NewFinnhub("key")
	fh.BaseURL, fh.Gap = srv.URL, 0
	clock := now
	s := &Service{Finnhub: fh, Now: func() time.Time { return clock }}

	if n := s.Scan(ctx, st); n != 1 {
		t.Fatalf("scan found %d stocks with big news, want 1", n)
	}
	if h := s.Highlight("US:META"); h == nil || h.Headline != "Meta announces 8,000 layoffs" {
		t.Fatalf("META highlight %+v", h)
	}
	if s.Highlight("US:AAPL") != nil {
		t.Fatal("AAPL has no big news")
	}
	// Once the headline is over 24 hours old the highlight goes away.
	clock = now.Add(22 * time.Hour)
	if s.Highlight("US:META") != nil {
		t.Fatal("highlight should expire with the headline")
	}
}

func TestServiceCachesAndRoutesByMarket(t *testing.T) {
	var finnhubCalls, upstoxCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/company-news":
			finnhubCalls.Add(1)
			if r.URL.Query().Get("symbol") != "AAPL" || r.URL.Query().Get("from") != "2026-12-24" || r.URL.Query().Get("to") != "2026-12-31" {
				t.Errorf("finnhub query %s", r.URL.RawQuery)
			}
			w.Write([]byte(`[{"datetime":1798700000,"headline":"Apple ships new Mac","summary":"","source":"Reuters","url":"https://r/1"},
				{"datetime":1798700100,"headline":"Markets close mixed","summary":"","source":"Yahoo","url":"https://y/2"}]`))
		case "/v2/news":
			upstoxCalls.Add(1)
			if r.URL.Query().Get("instrument_keys") != "NSE_EQ|INE002A01018" || r.Header.Get("Authorization") != "Bearer tok" {
				t.Errorf("upstox query %s", r.URL.RawQuery)
			}
			w.Write([]byte(`{"status":"success","data":{"NSE_EQ|INE002A01018":[{"heading":"Reliance results","summary":"s",
				"thumbnail":"","article_link":"https://upstox.com/news/1","published_time":1798700000000}]}}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	fh := feed.NewFinnhub("key")
	fh.BaseURL, fh.Gap = srv.URL, 0
	up := feed.NewUpstox("tok")
	up.BaseURL = srv.URL
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	s := &Service{Finnhub: fh, Upstox: up, Now: func() time.Time { return now }}
	ctx := context.Background()

	aapl := feed.USStock("AAPL", "Apple Inc")
	got, err := s.For(ctx, aapl)
	if err != nil {
		t.Fatal(err)
	}
	// "Markets close mixed" doesn't mention Apple and is filtered out.
	if len(got) != 1 || got[0].Source != "Reuters" || got[0].PublishedAt != 1798700000000 {
		t.Fatalf("US news %+v", got)
	}
	s.For(ctx, aapl)
	if finnhubCalls.Load() != 1 {
		t.Fatalf("cached request hit the provider: %d calls", finnhubCalls.Load())
	}
	now = now.Add(16 * time.Minute)
	s.For(ctx, aapl)
	if finnhubCalls.Load() != 2 {
		t.Fatal("expired cache should refetch")
	}

	rel := store.Instrument{ID: "NSE_EQ|INE002A01018", Market: "IN", ProviderKey: "NSE_EQ|INE002A01018", Symbol: "RELIANCE", Kind: "stock"}
	got, err = s.For(ctx, rel)
	if err != nil || len(got) != 1 || got[0].Source != "Upstox" || upstoxCalls.Load() != 1 {
		t.Fatalf("India news %+v err %v calls %d", got, err, upstoxCalls.Load())
	}

	index := store.Instrument{ID: "NSE_INDEX|Nifty 50", Market: "IN", Kind: "index"}
	if _, err := s.For(ctx, index); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("index news err %v", err)
	}
	if _, err := (&Service{}).For(ctx, aapl); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("no provider err %v", err)
	}
}
