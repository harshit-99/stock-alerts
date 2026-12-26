package feed

import (
	"context"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"sync"
	"time"

	"stock-alerts/internal/store"
)

// FakeMarket simulates prices so alerts can be tested when markets are
// closed. Several Fake providers can share one market.
type FakeMarket struct {
	mu     sync.Mutex
	prices map[string]*fakePrice
}

type fakePrice struct {
	prev, price, high, low float64
}

func NewFakeMarket() *FakeMarket { return &FakeMarket{prices: map[string]*fakePrice{}} }

func (m *FakeMarket) get(id string) *fakePrice {
	p, ok := m.prices[id]
	if !ok {
		h := fnv.New32a()
		h.Write([]byte(id))
		base := 100 + float64(h.Sum32()%2400000)/100
		p = &fakePrice{prev: base, price: base, high: base, low: base}
		m.prices[id] = p
	}
	return p
}

// SetChange moves an instrument to changePct away from its previous close.
func (m *FakeMarket) SetChange(id string, changePct float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.get(id)
	p.price = round2(p.prev * (1 + changePct/100))
	p.high = math.Max(p.high, p.price)
	p.low = math.Min(p.low, p.price)
}

type Fake struct {
	ProviderName string
	Market       *FakeMarket
	// Jitter is the random move per fetch as a fraction; 0 keeps prices still.
	Jitter float64
}

func (f *Fake) Name() string  { return f.ProviderName }
func (f *Fake) MaxBatch() int { return 500 }

func (f *Fake) Fetch(_ context.Context, ins []store.Instrument) ([]store.Quote, error) {
	f.Market.mu.Lock()
	defer f.Market.mu.Unlock()
	now := time.Now().UnixMilli()
	out := make([]store.Quote, 0, len(ins))
	for _, in := range ins {
		p := f.Market.get(in.ID)
		if f.Jitter > 0 {
			p.price = round2(p.price * (1 + (rand.Float64()*2-1)*f.Jitter))
			p.high = math.Max(p.high, p.price)
			p.low = math.Min(p.low, p.price)
		}
		out = append(out, store.Quote{InstrumentID: in.ID, Price: p.price, PrevClose: p.prev, DayHigh: p.high,
			DayLow: p.low, QuoteTime: now, FetchedAt: now})
	}
	return out, nil
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
