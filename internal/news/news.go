// Package news fetches recent headlines for a stock, filters them for
// relevance, flags big news, and caches the results so repeated views don't
// use up API limits.
package news

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"stock-alerts/internal/feed"
	"stock-alerts/internal/store"
)

const (
	cacheFor    = 15 * time.Minute
	maxItems    = 6
	maxSummary  = 280
	maxCacheLen = 500
	scanEvery   = 30 * time.Minute
	// A highlight is trusted this long if scans start failing.
	highlightFor = 2 * time.Hour
)

// ErrUnsupported means there is no news source for the instrument, such as
// an index or a market whose provider isn't configured.
var ErrUnsupported = errors.New("no news source for this instrument")

// Highlight summarises a stock's big news for the dashboard.
type Highlight struct {
	Count       int    `json:"count"`
	Headline    string `json:"headline"`
	PublishedAt int64  `json:"published_at"`
}

type Service struct {
	Upstox  *feed.Upstox  // Indian stocks
	Finnhub *feed.Finnhub // US stocks
	Now     func() time.Time

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	items     []feed.NewsItem
	highlight *Highlight
	at        time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Source names the provider used for an instrument, or "" if none.
func (s *Service) Source(in store.Instrument) string {
	switch {
	case in.Kind != "stock":
		return ""
	case in.Market == "IN" && s.Upstox != nil:
		return "Upstox"
	case in.Market == "US" && s.Finnhub != nil:
		return "Finnhub"
	}
	return ""
}

// For returns up to maxItems headlines: big news first, then the newest.
func (s *Service) For(ctx context.Context, in store.Instrument) ([]feed.NewsItem, error) {
	c, err := s.load(ctx, in)
	return c.items, err
}

// Highlight returns the stock's big news from the last scan or view, or nil.
func (s *Service) Highlight(instrumentID string) *Highlight {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.cache[instrumentID]
	now := s.now()
	if !ok || c.highlight == nil || now.Sub(c.at) > highlightFor || now.UnixMilli()-c.highlight.PublishedAt > BigWindow {
		return nil
	}
	h := *c.highlight
	return &h
}

func (s *Service) load(ctx context.Context, in store.Instrument) (cached, error) {
	src := s.Source(in)
	if src == "" {
		return cached{}, ErrUnsupported
	}
	now := s.now()
	s.mu.Lock()
	if c, ok := s.cache[in.ID]; ok && now.Sub(c.at) < cacheFor {
		s.mu.Unlock()
		return c, nil
	}
	s.mu.Unlock()

	var items []feed.NewsItem
	var err error
	if src == "Upstox" {
		items, err = s.Upstox.News(ctx, in.ProviderKey, 20)
	} else {
		from := now.AddDate(0, 0, -7).UTC().Format("2006-01-02")
		to := now.UTC().Format("2006-01-02")
		items, err = s.Finnhub.CompanyNews(ctx, in.ProviderKey, from, to)
		items = Relevant(items, in)
	}
	if err != nil {
		return cached{}, err
	}
	items = usable(items)
	markBig(items, in, src, now)
	c := cached{items: top(items), highlight: highlightOf(items), at: now}

	s.mu.Lock()
	if s.cache == nil || len(s.cache) >= maxCacheLen {
		s.cache = map[string]cached{}
	}
	s.cache[in.ID] = c
	s.mu.Unlock()
	return c, nil
}

// Run checks every watched stock's news on a schedule, so the dashboard can
// flag big news before anyone opens the panel.
func (s *Service) Run(ctx context.Context, st *store.Store) {
	for {
		s.Scan(ctx, st)
		select {
		case <-ctx.Done():
			return
		case <-time.After(scanEvery):
		}
	}
}

// Scan refreshes news for every stock on any watchlist and returns how many
// have big news.
func (s *Service) Scan(ctx context.Context, st *store.Store) int {
	stocks, err := st.WatchedStocks(ctx)
	if err != nil {
		slog.Error("news scan: load watchlist", "err", err)
		return 0
	}
	big := 0
	for _, in := range stocks {
		if ctx.Err() != nil {
			return big
		}
		if s.Source(in) == "" {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := s.load(cctx, in)
		cancel()
		if err != nil {
			slog.Warn("news scan failed", "instrument", in.ID, "err", err)
			continue
		}
		if s.Highlight(in.ID) != nil {
			big++
		}
	}
	slog.Info("news scan done", "stocks", len(stocks), "big_news", big)
	return big
}

// markBig flags headlines from the last 24 hours that describe a major
// event. Upstox publishes only a few articles per stock, so any recent one
// counts.
func markBig(items []feed.NewsItem, in store.Instrument, src string, now time.Time) {
	cutoff := now.UnixMilli() - BigWindow
	for i := range items {
		if items[i].PublishedAt < cutoff {
			continue
		}
		items[i].Big = src == "Upstox" || IsBig(items[i].Headline, in)
	}
}

func highlightOf(items []feed.NewsItem) *Highlight {
	var h *Highlight
	for _, it := range items {
		if !it.Big {
			continue
		}
		if h == nil {
			h = &Highlight{Headline: it.Headline, PublishedAt: it.PublishedAt}
		} else if it.PublishedAt > h.PublishedAt {
			h.Headline, h.PublishedAt = it.Headline, it.PublishedAt
		}
		h.Count++
	}
	return h
}

// Relevant keeps items whose headline or summary mentions the ticker or the
// company name. If nothing matches it returns everything rather than nothing.
func Relevant(items []feed.NewsItem, in store.Instrument) []feed.NewsItem {
	patterns := mentionPatterns(in)
	var out []feed.NewsItem
	for _, it := range items {
		text := it.Headline + " " + it.Summary
		for _, p := range patterns {
			if p.MatchString(text) {
				out = append(out, it)
				break
			}
		}
	}
	if len(out) == 0 {
		return items
	}
	return out
}

// nameKeyword is the distinctive first word of a company name, such as
// "Apple" from "APPLE INC".
func nameKeyword(name string) string {
	for _, w := range strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if strings.EqualFold(w, "the") {
			continue
		}
		if len(w) >= 3 {
			return w
		}
		return ""
	}
	return ""
}

// usable drops items without a headline or a safe link, removes duplicate
// headlines, and shortens long summaries.
func usable(items []feed.NewsItem) []feed.NewsItem {
	sort.SliceStable(items, func(i, j int) bool { return items[i].PublishedAt > items[j].PublishedAt })
	seen := map[string]bool{}
	out := []feed.NewsItem{}
	for _, it := range items {
		it.Headline = strings.TrimSpace(it.Headline)
		key := strings.ToLower(it.Headline)
		if it.Headline == "" || seen[key] || !safeURL(it.URL) {
			continue
		}
		seen[key] = true
		if r := []rune(strings.TrimSpace(it.Summary)); len(r) > maxSummary {
			it.Summary = strings.TrimSpace(string(r[:maxSummary])) + "…"
		}
		out = append(out, it)
	}
	return out
}

// top keeps the headlines to show: big news first, then the newest.
func top(items []feed.NewsItem) []feed.NewsItem {
	out := append([]feed.NewsItem(nil), items...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Big && !out[j].Big })
	if len(out) > maxItems {
		out = out[:maxItems]
	}
	return out
}

// safeURL allows only web links, so a bad feed can't inject javascript: URLs.
func safeURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}
