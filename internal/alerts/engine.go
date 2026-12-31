// Package alerts turns price updates into alerts using each user's rules.
package alerts

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"stock-alerts/internal/feed"
	"stock-alerts/internal/store"
)

// Quotes older than this are ignored, which also covers exchange holidays.
const MaxQuoteAge = 15 * time.Minute

type Engine struct {
	Store             *store.Store
	TelegramAvailable bool
	AlwaysOpen        bool
	Now               func() time.Time
	// OnAlert is called after an alert is stored, to wake the notifier.
	OnAlert func()
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *Engine) Evaluate(ctx context.Context, in store.Instrument, q store.Quote) {
	now := e.now()
	if !e.AlwaysOpen && !feed.IsOpen(in.Market, now) {
		return
	}
	if q.QuoteTime <= 0 || q.Price <= 0 {
		return
	}
	quoteTime := time.UnixMilli(q.QuoteTime)
	if now.Sub(quoteTime) > MaxQuoteAge {
		return
	}
	rules, err := e.Store.EnabledRulesFor(ctx, in.ID)
	if err != nil {
		slog.Error("load rules", "instrument", in.ID, "err", err)
		return
	}
	day := feed.TradingDay(in.Market, quoteTime)
	fired := false
	for _, r := range rules {
		a, ok := Check(r, in, q)
		if !ok {
			continue
		}
		a.TradingDay = day
		inserted, err := e.Store.RecordAlert(ctx, a, store.DeliveryOptions{TelegramAvailable: e.TelegramAvailable, Now: now})
		if err != nil {
			slog.Error("record alert", "rule", r.ID, "err", err)
			continue
		}
		if inserted {
			slog.Info("alert", "user", r.UserID, "instrument", in.ID, "direction", r.Direction, "mode", r.Mode, "level", a.Level, "move_pct", a.MovePct)
			fired = true
		}
	}
	if fired && e.OnAlert != nil {
		e.OnAlert()
	}
}

// Check decides whether a rule should fire for this quote.
func Check(r store.Rule, in store.Instrument, q store.Quote) (store.NewAlert, bool) {
	if q.Price <= 0 {
		return store.NewAlert{}, false
	}
	if r.Mode == "price" {
		return checkTarget(r, in, q)
	}
	return checkMove(r, in, q)
}

// checkMove handles percent rules. Level 1 is one step from the baseline in
// the rule's direction, level 2 two steps, and so on.
func checkMove(r store.Rule, in store.Instrument, q store.Quote) (store.NewAlert, bool) {
	up := r.Direction == "up"
	var base float64
	var baseName string
	switch r.Baseline {
	case "prev_close":
		base, baseName = q.PrevClose, "previous close"
	case "day_high":
		// A rise can never be measured from the day's high.
		if !up {
			base, baseName = q.DayHigh, "today's high"
		}
	case "fixed":
		if r.RefPrice != nil {
			base = *r.RefPrice
		}
		baseName = "your price"
	}
	if base <= 0 || r.Pct <= 0 {
		return store.NewAlert{}, false
	}
	move := (base - q.Price) / base * 100
	arrow, word, step := "▼", "down", "drop"
	if up {
		move, arrow, word, step = -move, "▲", "up", "rise"
	}
	// The epsilon stops float rounding from hiding an exact threshold hit.
	level := int(math.Floor(move/r.Pct + 1e-9))
	if level < 1 {
		return store.NewAlert{}, false
	}
	title := fmt.Sprintf("%s %s %.2f%%", in.Symbol, arrow, move)
	body := fmt.Sprintf("%s · %s %.2f%% from %s (%s). Alerting every %s%% %s.",
		FormatPrice(in, q.Price), word, move, baseName, FormatPrice(in, base), trimFloat(r.Pct), step)
	return store.NewAlert{
		UserID: r.UserID, RuleID: r.ID, RuleVersion: r.Version, InstrumentID: in.ID, Level: level,
		Price: q.Price, BaselinePrice: base, MovePct: math.Round(move*100) / 100, Title: title, Body: body,
	}, true
}

// checkTarget handles one-time price targets: it fires when the price is at
// or beyond the target, and the rule then switches itself off.
func checkTarget(r store.Rule, in store.Instrument, q store.Quote) (store.NewAlert, bool) {
	if r.RefPrice == nil || *r.RefPrice <= 0 {
		return store.NewAlert{}, false
	}
	target := *r.RefPrice
	up := r.Direction == "up"
	if (up && q.Price < target) || (!up && q.Price > target) {
		return store.NewAlert{}, false
	}
	word := "below"
	if up {
		word = "above"
	}
	title := fmt.Sprintf("%s %s %s", in.Symbol, word, FormatPrice(in, target))
	body := fmt.Sprintf("Now %s, %s your target of %s. This alert is now off; turn it back on in Alerts to watch again.",
		FormatPrice(in, q.Price), word, FormatPrice(in, target))
	return store.NewAlert{
		UserID: r.UserID, RuleID: r.ID, RuleVersion: r.Version, InstrumentID: in.ID, Level: 1,
		Price: q.Price, BaselinePrice: target, MovePct: math.Round((q.Price-target)/target*10000) / 100,
		Title: title, Body: body, DisableRule: true,
	}, true
}

func trimFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// FormatPrice uses Indian digit grouping for Indian instruments and a dollar
// sign for US stocks. Index levels have no currency.
func FormatPrice(in store.Instrument, v float64) string {
	s := strconv.FormatFloat(math.Abs(v), 'f', 2, 64)
	intPart, frac, _ := strings.Cut(s, ".")
	intPart = group(intPart, in.Market == "IN")
	out := intPart + "." + frac
	switch {
	case in.Kind == "index":
	case in.Market == "US":
		out = "$" + out
	default:
		out = "₹" + out
	}
	if v < 0 {
		out = "-" + out
	}
	return out
}

func group(digits string, indian bool) string {
	if len(digits) <= 3 {
		return digits
	}
	head, tail := digits[:len(digits)-3], digits[len(digits)-3:]
	size := 3
	if indian {
		size = 2
	}
	var parts []string
	for len(head) > size {
		parts = append([]string{head[len(head)-size:]}, parts...)
		head = head[:len(head)-size]
	}
	parts = append([]string{head}, parts...)
	return strings.Join(parts, ",") + "," + tail
}
