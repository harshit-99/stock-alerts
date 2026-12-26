package feed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"stock-alerts/internal/store"
)

// Upstox uses the read-only Analytics token, which lasts a year and cannot
// place orders.
type Upstox struct {
	Token   string
	BaseURL string
	Client  *http.Client
}

func NewUpstox(token string) *Upstox {
	return &Upstox{Token: token, BaseURL: "https://api.upstox.com", Client: &http.Client{Timeout: 10 * time.Second}}
}

func (u *Upstox) Name() string  { return "upstox" }
func (u *Upstox) MaxBatch() int { return 500 }

type upstoxQuote struct {
	InstrumentToken string  `json:"instrument_token"`
	LastPrice       float64 `json:"last_price"`
	PrevClosePrice  float64 `json:"prev_close_price"`
	NetChange       float64 `json:"net_change"`
	LastTradeTime   string  `json:"last_trade_time"`
	OHLC            struct {
		Open  float64 `json:"open"`
		High  float64 `json:"high"`
		Low   float64 `json:"low"`
		Close float64 `json:"close"`
	} `json:"ohlc"`
}

type upstoxResponse struct {
	Status string                     `json:"status"`
	Data   map[string]json.RawMessage `json:"data"`
	Errors []struct {
		ErrorCode string `json:"errorCode"`
		Message   string `json:"message"`
	} `json:"errors"`
}

// upstoxLTP is the lighter LTP response. Upstox documents global indices
// (S&P 500, Dow) on this endpoint, but it has no day high or trade time.
type upstoxLTP struct {
	InstrumentToken string  `json:"instrument_token"`
	LastPrice       float64 `json:"last_price"`
	PrevClose       float64 `json:"cp"`
}

// Fetch uses full quotes for NSE instruments and LTP for global indices.
// The groups are requested separately so one can't break the other.
func (u *Upstox) Fetch(ctx context.Context, ins []store.Instrument) ([]store.Quote, error) {
	var nse, global []store.Instrument
	for _, in := range ins {
		if strings.HasPrefix(in.ProviderKey, "GLOBAL_") {
			global = append(global, in)
		} else {
			nse = append(nse, in)
		}
	}
	var out []store.Quote
	var firstErr error
	for _, group := range []struct {
		path string
		ins  []store.Instrument
	}{{"/v3/market-quote/quotes", nse}, {"/v3/market-quote/ltp", global}} {
		if len(group.ins) == 0 {
			continue
		}
		quotes, err := u.fetch(ctx, group.path, group.ins)
		out = append(out, quotes...)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		if errors.Is(err, ErrAuth) {
			break
		}
	}
	return out, firstErr
}

func (u *Upstox) fetch(ctx context.Context, path string, ins []store.Instrument) ([]store.Quote, error) {
	byKey := make(map[string]string, len(ins))
	keys := make([]string, 0, len(ins))
	for _, in := range ins {
		byKey[in.ProviderKey] = in.ID
		keys = append(keys, strings.ReplaceAll(url.QueryEscape(in.ProviderKey), "+", "%20"))
	}
	endpoint := u.BaseURL + path + "?instrument_key=" + strings.Join(keys, ",")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+u.Token)
	resp, err := u.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("upstox request failed")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("%w (upstox HTTP %d)", ErrAuth, resp.StatusCode)
	}
	var parsed upstoxResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("upstox HTTP %d: unreadable response", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK || parsed.Status != "success" {
		msg := fmt.Sprintf("upstox HTTP %d", resp.StatusCode)
		if len(parsed.Errors) > 0 {
			msg += ": " + parsed.Errors[0].ErrorCode + " " + parsed.Errors[0].Message
		}
		return nil, errors.New(msg)
	}

	now := time.Now()
	out := make([]store.Quote, 0, len(parsed.Data))
	for _, raw := range parsed.Data {
		var q upstoxQuote
		if err := json.Unmarshal(raw, &q); err != nil {
			continue
		}
		id, ok := byKey[q.InstrumentToken]
		if !ok || q.LastPrice <= 0 {
			continue
		}
		prev := q.PrevClosePrice
		if prev <= 0 {
			var l upstoxLTP
			if json.Unmarshal(raw, &l) == nil && l.PrevClose > 0 {
				prev = l.PrevClose
			} else if q.NetChange != 0 {
				prev = q.LastPrice - q.NetChange
			}
		}
		high := q.OHLC.High
		if high > 0 && high < q.LastPrice {
			high = q.LastPrice
		}
		out = append(out, store.Quote{
			InstrumentID: id,
			Price:        q.LastPrice,
			PrevClose:    prev,
			DayHigh:      high,
			DayLow:       q.OHLC.Low,
			QuoteTime:    upstoxTradeTime(q),
			FetchedAt:    now.UnixMilli(),
		})
	}
	return out, nil
}

// upstoxTradeTime returns the last trade time, which stops moving when the
// market is closed, or 0 if unknown. The response "timestamp" is not used
// because it may be the request time, which would make holiday prices look
// fresh. The poller fills in 0 from when it last saw the price change.
func upstoxTradeTime(q upstoxQuote) int64 {
	if ms, err := strconv.ParseInt(q.LastTradeTime, 10, 64); err == nil && ms > 0 {
		return ms
	}
	return 0
}
