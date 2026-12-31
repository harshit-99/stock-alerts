package news

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	got := clean(items)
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
	if len(clean(many)) != maxItems {
		t.Error("should keep at most maxItems")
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
