package feed

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"stock-alerts/internal/store"
)

const (
	StateStarting      = "starting"
	StateOK            = "ok"
	StateIdle          = "idle"
	StateDown          = "down"
	StateAuthError     = "auth_error"
	StateNotConfigured = "not_configured"

	// A feed counts as down after failing continuously for this long.
	downAfter = 3 * time.Minute
)

type Status struct {
	Provider    string `json:"provider"`
	State       string `json:"state"`
	Message     string `json:"message"`
	LastSuccess int64  `json:"last_success"`
	MarketOpen  bool   `json:"market_open"`
}

type QuoteHandler func(ctx context.Context, in store.Instrument, q store.Quote)
type StateHandler func(prev, cur Status)

type Poller struct {
	Provider   Provider
	Store      *store.Store
	Configured bool
	FastEvery  time.Duration
	SlowEvery  time.Duration
	AlwaysOpen bool
	OnQuote    QuoteHandler
	OnState    StateHandler
	Now        func() time.Time

	wake chan struct{}

	mu           sync.Mutex
	status       Status
	firstFailure time.Time
	seen         map[string]seenPrice
}

type seenPrice struct {
	price     float64
	changedAt int64
	// Tracked high for providers that don't report one, reset each day.
	high    float64
	highDay string
}

func (p *Poller) init() {
	if p.wake == nil {
		p.wake = make(chan struct{}, 1)
	}
	if p.seen == nil {
		p.seen = map[string]seenPrice{}
	}
	if p.Now == nil {
		p.Now = time.Now
	}
	if p.status.Provider == "" {
		p.status = Status{Provider: p.Provider.Name(), State: StateStarting}
	}
}

// Wake triggers an immediate fetch, for example after a watchlist change.
func (p *Poller) Wake() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *Poller) Status() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status
}

func (p *Poller) Run(ctx context.Context) {
	p.mu.Lock()
	p.init()
	p.mu.Unlock()
	for {
		interval := p.Tick(ctx)
		t := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-p.wake:
			t.Stop()
		case <-t.C:
		}
	}
}

// Tick runs one polling round and returns how long to wait before the next.
func (p *Poller) Tick(ctx context.Context) time.Duration {
	p.mu.Lock()
	p.init()
	p.mu.Unlock()

	if !p.Configured {
		p.setState(StateNotConfigured, "API key not set", false)
		return p.SlowEvery
	}
	ins, err := p.Store.TrackedInstruments(ctx, p.Provider.Name())
	if err != nil {
		slog.Error("load tracked instruments", "provider", p.Provider.Name(), "err", err)
		return p.FastEvery
	}
	if len(ins) == 0 {
		p.setState(StateIdle, "nothing to track", false)
		return p.SlowEvery
	}
	now := p.Now()
	open := p.AlwaysOpen
	for _, in := range ins {
		if IsOpen(in.Market, now) {
			open = true
		}
	}

	byID := make(map[string]store.Instrument, len(ins))
	for _, in := range ins {
		byID[in.ID] = in
	}
	var fetchErr error
	for start := 0; start < len(ins) && ctx.Err() == nil; start += p.Provider.MaxBatch() {
		end := min(start+p.Provider.MaxBatch(), len(ins))
		quotes, err := p.Provider.Fetch(ctx, ins[start:end])
		for _, q := range quotes {
			p.handle(ctx, byID[q.InstrumentID], q)
		}
		if err != nil {
			fetchErr = err
			if errors.Is(err, ErrAuth) {
				break
			}
		}
	}
	if ctx.Err() != nil {
		return p.FastEvery
	}
	p.recordResult(fetchErr, open)
	if open {
		return p.FastEvery
	}
	return p.SlowEvery
}

func (p *Poller) handle(ctx context.Context, in store.Instrument, q store.Quote) {
	if in.ID == "" {
		return
	}
	p.mu.Lock()
	prev, ok := p.seen[q.InstrumentID]
	if !ok || prev.price != q.Price {
		changed := int64(0)
		if ok {
			changed = q.FetchedAt
		}
		prev.price, prev.changedAt = q.Price, changed
	}
	if q.DayHigh <= 0 {
		day := TradingDay(in.Market, time.UnixMilli(q.FetchedAt))
		if prev.highDay != day || q.Price > prev.high {
			prev.high, prev.highDay = q.Price, day
		}
		q.DayHigh = prev.high
	}
	p.seen[q.InstrumentID] = prev
	p.mu.Unlock()
	// Without a trade time from the provider, the quote only counts as fresh
	// once we've seen the price move, so holiday prices never trigger alerts.
	if q.QuoteTime == 0 {
		q.QuoteTime = prev.changedAt
	}
	if err := p.Store.SaveQuote(ctx, q); err != nil {
		slog.Error("save quote", "instrument", q.InstrumentID, "err", err)
	}
	if p.OnQuote != nil {
		p.OnQuote(ctx, in, q)
	}
}

func (p *Poller) recordResult(err error, open bool) {
	now := p.Now()
	p.mu.Lock()
	if err == nil {
		p.firstFailure = time.Time{}
		p.status.LastSuccess = now.UnixMilli()
		p.mu.Unlock()
		p.setState(StateOK, "", open)
		return
	}
	if p.firstFailure.IsZero() {
		p.firstFailure = now
	}
	failingFor := now.Sub(p.firstFailure)
	cur := p.status.State
	p.mu.Unlock()

	slog.Warn("price fetch failed", "provider", p.Provider.Name(), "err", err)
	switch {
	case errors.Is(err, ErrAuth):
		p.setState(StateAuthError, err.Error(), open)
	case failingFor >= downAfter:
		p.setState(StateDown, err.Error(), open)
	case cur == StateOK || cur == StateStarting:
		// Brief blips keep the current state but surface the error.
		p.setState(cur, "retrying: "+err.Error(), open)
	default:
		p.setState(cur, err.Error(), open)
	}
}

func (p *Poller) setState(state, msg string, open bool) {
	p.mu.Lock()
	prev := p.status
	p.status.State, p.status.Message, p.status.MarketOpen = state, msg, open
	cur := p.status
	p.mu.Unlock()
	if prev.State != cur.State && p.OnState != nil {
		p.OnState(prev, cur)
	}
}
