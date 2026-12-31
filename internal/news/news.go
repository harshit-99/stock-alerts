// Package news fetches recent headlines for a stock, filters them for
// relevance, and caches them so repeated views don't use up API limits.
package news

import (
	"context"
	"errors"
	"net/url"
	"regexp"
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
)

// ErrUnsupported means there is no news source for the instrument, such as
// an index or a market whose provider isn't configured.
var ErrUnsupported = errors.New("no news source for this instrument")

type Service struct {
	Upstox  *feed.Upstox  // Indian stocks
	Finnhub *feed.Finnhub // US stocks
	Now     func() time.Time

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	items []feed.NewsItem
	at    time.Time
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

// For returns up to maxItems recent headlines, newest first.
func (s *Service) For(ctx context.Context, in store.Instrument) ([]feed.NewsItem, error) {
	src := s.Source(in)
	if src == "" {
		return nil, ErrUnsupported
	}
	now := s.now()
	s.mu.Lock()
	if c, ok := s.cache[in.ID]; ok && now.Sub(c.at) < cacheFor {
		s.mu.Unlock()
		return c.items, nil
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
		return nil, err
	}
	items = clean(items)

	s.mu.Lock()
	if s.cache == nil || len(s.cache) >= maxCacheLen {
		s.cache = map[string]cached{}
	}
	s.cache[in.ID] = cached{items: items, at: now}
	s.mu.Unlock()
	return items, nil
}

// Relevant keeps items whose headline or summary mentions the ticker (exact
// case, so "NOW" doesn't match "now") or the first word of the company name.
// If nothing matches it returns everything rather than nothing.
func Relevant(items []feed.NewsItem, in store.Instrument) []feed.NewsItem {
	patterns := []*regexp.Regexp{regexp.MustCompile(`\b` + regexp.QuoteMeta(in.Symbol) + `\b`)}
	if kw := nameKeyword(in.Name); kw != "" && !strings.EqualFold(kw, in.Symbol) {
		patterns = append(patterns, regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(kw)+`\b`))
	}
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

// clean drops items without a headline or a safe link, removes duplicate
// headlines, shortens summaries, and keeps the newest few.
func clean(items []feed.NewsItem) []feed.NewsItem {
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
		if len(out) == maxItems {
			break
		}
	}
	return out
}

// safeURL allows only web links, so a bad feed can't inject javascript: URLs.
func safeURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}
