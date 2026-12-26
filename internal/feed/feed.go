// Package feed fetches prices from market data providers and tracks whether
// each provider is healthy.
package feed

import (
	"context"
	"errors"
	"time"

	"stock-alerts/internal/store"
)

// ErrAuth means the provider rejected our credentials, for example an
// expired or revoked token. Retrying will not help until the key is fixed.
var ErrAuth = errors.New("provider rejected the API key")

type Provider interface {
	Name() string
	// MaxBatch is how many instruments one Fetch call may receive.
	MaxBatch() int
	Fetch(ctx context.Context, ins []store.Instrument) ([]store.Quote, error)
}

var (
	IST = store.IST
	NY  = mustLoad("America/New_York")
)

func mustLoad(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

func Location(market string) *time.Location {
	if market == "US" {
		return NY
	}
	return IST
}

// IsOpen reports regular trading hours on weekdays. Exchange holidays are not
// modelled; on those days quotes simply stop changing and are ignored as stale.
func IsOpen(market string, t time.Time) bool {
	lt := t.In(Location(market))
	if wd := lt.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return false
	}
	m := lt.Hour()*60 + lt.Minute()
	if market == "US" {
		return m >= 9*60+30 && m < 16*60
	}
	return m >= 9*60+15 && m < 15*60+30
}

// TradingDay is the exchange-local date of a quote, used to reset alerts daily.
func TradingDay(market string, t time.Time) string {
	return t.In(Location(market)).Format("2006-01-02")
}
