package feed

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

// NewsItem is one headline from either provider.
type NewsItem struct {
	Headline    string `json:"headline"`
	Summary     string `json:"summary"`
	Source      string `json:"source"`
	URL         string `json:"url"`
	PublishedAt int64  `json:"published_at"` // Unix milliseconds
	// Big marks a major event in the last 24 hours (set by the news service).
	Big bool `json:"big"`
}

// News returns Upstox articles about one NSE instrument from the past week.
func (u *Upstox) News(ctx context.Context, instrumentKey string, limit int) ([]NewsItem, error) {
	q := url.Values{"category": {"instrument_keys"}, "instrument_keys": {instrumentKey}, "page_size": {strconv.Itoa(limit)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.BaseURL+"/v2/news?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+u.Token)
	resp, err := u.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("upstox news request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("%w (upstox news HTTP %d)", ErrAuth, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstox news HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Data map[string][]struct {
			Heading       string `json:"heading"`
			Summary       string `json:"summary"`
			ArticleLink   string `json:"article_link"`
			PublishedTime int64  `json:"published_time"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("upstox news: unreadable response")
	}
	var out []NewsItem
	for _, items := range parsed.Data {
		for _, it := range items {
			out = append(out, NewsItem{Headline: it.Heading, Summary: it.Summary, Source: "Upstox",
				URL: it.ArticleLink, PublishedAt: it.PublishedTime})
		}
	}
	return out, nil
}

// CompanyNews returns Finnhub news tagged with a US symbol between from and
// to (YYYY-MM-DD). Many items are general market stories that merely
// mention the company, so callers should filter for relevance.
func (f *Finnhub) CompanyNews(ctx context.Context, symbol, from, to string) ([]NewsItem, error) {
	var res []struct {
		Datetime int64  `json:"datetime"`
		Headline string `json:"headline"`
		Summary  string `json:"summary"`
		Source   string `json:"source"`
		URL      string `json:"url"`
	}
	if err := f.get(ctx, "/company-news", url.Values{"symbol": {symbol}, "from": {from}, "to": {to}}, &res); err != nil {
		return nil, err
	}
	out := make([]NewsItem, 0, len(res))
	for _, it := range res {
		out = append(out, NewsItem{Headline: it.Headline, Summary: it.Summary, Source: it.Source, URL: it.URL,
			PublishedAt: it.Datetime * 1000})
	}
	return out, nil
}
