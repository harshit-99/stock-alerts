package feed

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"stock-alerts/internal/store"
)

// Upstox publishes its instrument lists publicly; no token is needed.
const (
	upstoxNSEList    = "https://assets.upstox.com/market-quote/instruments/exchange/NSE.json.gz"
	upstoxGlobalList = "https://assets.upstox.com/market-quote/instruments/exchange/global.json.gz"
)

// US indices are served by Upstox's global list rather than Finnhub.
var usIndices = map[string]string{
	"GLOBAL_INDEX|^GSPC": "S&P 500",
	"GLOBAL_INDEX|^DJI":  "Dow Jones",
	"GLOBAL_INDEX|IXIX":  "US Tech 100",
}

var mag7 = [][2]string{
	{"AAPL", "Apple Inc"}, {"MSFT", "Microsoft Corp"}, {"GOOGL", "Alphabet Inc"}, {"AMZN", "Amazon.com Inc"},
	{"NVDA", "NVIDIA Corp"}, {"META", "Meta Platforms Inc"}, {"TSLA", "Tesla Inc"},
}

// DefaultWatchlist is what a new account starts with.
var DefaultWatchlist = []string{
	"NSE_INDEX|Nifty 50", "NSE_INDEX|NIFTY MID SELECT", "NSE_INDEX|NIFTY SMLCAP 50",
	"US:AAPL", "US:MSFT", "US:GOOGL", "US:AMZN", "US:NVDA", "US:META", "US:TSLA",
}

func upstoxInstrument(key, symbol, name, market, kind string) store.Instrument {
	return store.Instrument{ID: key, Market: market, Provider: "upstox", ProviderKey: key, Symbol: symbol, Name: name, Kind: kind}
}

// Defaults guarantees the starting watchlist exists even when the full
// instrument lists can't be downloaded.
func Defaults() []store.Instrument {
	out := []store.Instrument{
		upstoxInstrument("NSE_INDEX|Nifty 50", "NIFTY 50", "Nifty 50", "IN", "index"),
		upstoxInstrument("NSE_INDEX|NIFTY MID SELECT", "MIDCPNIFTY", "Nifty Midcap Select", "IN", "index"),
		upstoxInstrument("NSE_INDEX|NIFTY SMLCAP 50", "NIFTY SMLCAP 50", "Nifty Smallcap 50", "IN", "index"),
	}
	for key, name := range usIndices {
		out = append(out, upstoxInstrument(key, strings.TrimPrefix(strings.TrimPrefix(key, "GLOBAL_INDEX|"), "^"), name, "US", "index"))
	}
	for _, s := range mag7 {
		out = append(out, USStock(s[0], s[1]))
	}
	return out
}

type upstoxListItem struct {
	Segment        string `json:"segment"`
	Name           string `json:"name"`
	InstrumentType string `json:"instrument_type"`
	InstrumentKey  string `json:"instrument_key"`
	TradingSymbol  string `json:"trading_symbol"`
}

// LoadUpstoxInstruments downloads NSE stocks and indices plus the supported
// US indices and stores them for search.
func LoadUpstoxInstruments(ctx context.Context, st *store.Store) (int, error) {
	client := &http.Client{Timeout: 2 * time.Minute}
	nse, err := downloadList(ctx, client, upstoxNSEList)
	if err != nil {
		return 0, fmt.Errorf("NSE list: %w", err)
	}
	var list []store.Instrument
	for _, it := range nse {
		switch {
		case it.Segment == "NSE_INDEX":
			list = append(list, upstoxInstrument(it.InstrumentKey, it.TradingSymbol, it.Name, "IN", "index"))
		case it.Segment == "NSE_EQ" && it.InstrumentType == "EQ":
			list = append(list, upstoxInstrument(it.InstrumentKey, it.TradingSymbol, it.Name, "IN", "stock"))
		}
	}
	// Keep our friendlier names for the default indices.
	list = append(list, Defaults()[:3]...)
	if global, err := downloadList(ctx, client, upstoxGlobalList); err == nil {
		for _, it := range global {
			if name, ok := usIndices[it.InstrumentKey]; ok {
				list = append(list, upstoxInstrument(it.InstrumentKey, strings.TrimPrefix(it.TradingSymbol, "^"), name, "US", "index"))
			}
		}
	}
	if err := st.UpsertInstruments(ctx, list); err != nil {
		return 0, err
	}
	return len(list), nil
}

func downloadList(ctx context.Context, client *http.Client, url string) ([]upstoxListItem, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	var items []upstoxListItem
	if err := json.NewDecoder(gz).Decode(&items); err != nil {
		return nil, err
	}
	return items, nil
}
