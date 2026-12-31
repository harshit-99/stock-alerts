package feed

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"stock-alerts/internal/store"
)

// Finnhub serves US stock quotes. The free plan allows 60 calls a minute, so
// every call (quotes and search) goes through one shared limiter.
type Finnhub struct {
	Key     string
	BaseURL string
	Client  *http.Client
	Gap     time.Duration

	mu   sync.Mutex
	next time.Time
}

func NewFinnhub(key string) *Finnhub {
	return &Finnhub{Key: key, BaseURL: "https://finnhub.io/api/v1", Client: &http.Client{Timeout: 10 * time.Second},
		Gap: 1100 * time.Millisecond}
}

func (f *Finnhub) Name() string  { return "finnhub" }
func (f *Finnhub) MaxBatch() int { return 1 }

func (f *Finnhub) wait(ctx context.Context) error {
	f.mu.Lock()
	now := time.Now()
	at := f.next
	if at.Before(now) {
		at = now
	}
	f.next = at.Add(f.Gap)
	f.mu.Unlock()
	if d := time.Until(at); d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	return nil
}

func (f *Finnhub) get(ctx context.Context, path string, q url.Values, out any) error {
	if err := f.wait(ctx); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.BaseURL+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Finnhub-Token", f.Key)
	resp, err := f.Client.Do(req)
	if err != nil {
		return fmt.Errorf("finnhub request: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("%w (finnhub HTTP %d)", ErrAuth, resp.StatusCode)
	case resp.StatusCode == http.StatusTooManyRequests:
		f.mu.Lock()
		f.next = time.Now().Add(30 * time.Second)
		f.mu.Unlock()
		return fmt.Errorf("finnhub rate limit hit")
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("finnhub HTTP %d", resp.StatusCode)
	}
	return json.Unmarshal(body, out)
}

type finnhubQuote struct {
	C  float64 `json:"c"`
	H  float64 `json:"h"`
	L  float64 `json:"l"`
	PC float64 `json:"pc"`
	T  int64   `json:"t"`
}

func (f *Finnhub) Fetch(ctx context.Context, ins []store.Instrument) ([]store.Quote, error) {
	out := make([]store.Quote, 0, len(ins))
	for _, in := range ins {
		var q finnhubQuote
		if err := f.get(ctx, "/quote", url.Values{"symbol": {in.ProviderKey}}, &q); err != nil {
			return out, err
		}
		// Unknown symbols come back as all zeros rather than an error.
		if q.C <= 0 {
			continue
		}
		high := q.H
		if high < q.C {
			high = q.C
		}
		out = append(out, store.Quote{
			InstrumentID: in.ID, Price: q.C, PrevClose: q.PC, DayHigh: high, DayLow: q.L,
			QuoteTime: q.T * 1000, FetchedAt: time.Now().UnixMilli(),
		})
	}
	return out, nil
}

type finnhubSearch struct {
	Result []struct {
		Description   string `json:"description"`
		DisplaySymbol string `json:"displaySymbol"`
		Symbol        string `json:"symbol"`
		Type          string `json:"type"`
	} `json:"result"`
}

// Search finds US-listed stocks and ETFs. Symbols with a dot are foreign
// listings or share classes on other exchanges, so they are skipped.
func (f *Finnhub) Search(ctx context.Context, query string) ([]store.Instrument, error) {
	var res finnhubSearch
	if err := f.get(ctx, "/search", url.Values{"q": {query}, "exchange": {"US"}}, &res); err != nil {
		return nil, err
	}
	var out []store.Instrument
	for _, r := range res.Result {
		switch r.Type {
		case "Common Stock", "ETP", "ADR":
		default:
			continue
		}
		if r.Symbol == "" || strings.Contains(r.Symbol, ".") {
			continue
		}
		out = append(out, USStock(r.Symbol, r.Description))
		if len(out) == 15 {
			break
		}
	}
	return out, nil
}

func USStock(symbol, name string) store.Instrument {
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	return store.Instrument{ID: "US:" + symbol, Market: "US", Provider: "finnhub", ProviderKey: symbol,
		Symbol: symbol, Name: name, Kind: "stock"}
}

// Earning is one entry in Finnhub's earnings calendar. Hour is "bmo" (before
// market open), "amc" (after market close), "dmh" (during market hours) or "".
type Earning struct {
	Symbol string `json:"symbol"`
	Date   string `json:"date"`
	Hour   string `json:"hour"`
}

// EarningsCalendar returns US earnings dates in [from, to] (YYYY-MM-DD). The
// free plan covers about a month ahead.
func (f *Finnhub) EarningsCalendar(ctx context.Context, from, to string) ([]Earning, error) {
	var res struct {
		EarningsCalendar []Earning `json:"earningsCalendar"`
	}
	if err := f.get(ctx, "/calendar/earnings", url.Values{"from": {from}, "to": {to}}, &res); err != nil {
		return nil, err
	}
	return res.EarningsCalendar, nil
}
