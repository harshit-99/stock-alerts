// Package earnings keeps a calendar of upcoming US earnings and reminds users
// the day before a stock on their watchlist reports.
package earnings

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"stock-alerts/internal/feed"
	"stock-alerts/internal/store"
)

const (
	// Days of calendar to keep; the badge and reminder only need tomorrow.
	windowDays   = 14
	refreshEvery = 6 * time.Hour
	retryEvery   = 15 * time.Minute
	checkEvery   = 10 * time.Minute
	// Reminders go out from 9:00 IST on the day before.
	remindFromMinute = 9 * 60
)

type Source interface {
	EarningsCalendar(ctx context.Context, from, to string) ([]feed.Earning, error)
}

type Service struct {
	Store             *store.Store
	Source            Source
	TelegramAvailable bool
	// OnQueued is called after reminders are queued, to wake the notifier.
	OnQueued func()
	Now      func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) Run(ctx context.Context) {
	var nextRefresh time.Time
	for {
		if !s.now().Before(nextRefresh) {
			if n, err := s.Refresh(ctx); err != nil {
				slog.Warn("earnings calendar refresh failed", "err", err)
				nextRefresh = s.now().Add(retryEvery)
			} else {
				slog.Info("earnings calendar loaded", "events", n)
				nextRefresh = s.now().Add(refreshEvery)
			}
		}
		if n, err := s.Remind(ctx); err != nil {
			slog.Error("earnings reminders", "err", err)
		} else if n > 0 && s.OnQueued != nil {
			s.OnQueued()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(checkEvery):
		}
	}
}

// Refresh reloads the calendar from yesterday (US dates trail Indian ones)
// through the next two weeks.
func (s *Service) Refresh(ctx context.Context) (int, error) {
	today := s.now().In(store.IST)
	from := today.AddDate(0, 0, -1).Format("2006-01-02")
	to := today.AddDate(0, 0, windowDays).Format("2006-01-02")
	list, err := s.Source.EarningsCalendar(ctx, from, to)
	if err != nil {
		return 0, err
	}
	out := make([]store.Earning, 0, len(list))
	for _, e := range list {
		// Dotted symbols are other share classes or listings the app doesn't track.
		if e.Symbol == "" || strings.Contains(e.Symbol, ".") {
			continue
		}
		if _, err := time.Parse("2006-01-02", e.Date); err != nil {
			continue
		}
		out = append(out, store.Earning{InstrumentID: feed.USStock(e.Symbol, "").ID, Date: e.Date, Hour: e.Hour})
	}
	return len(out), s.Store.ReplaceEarnings(ctx, from, to, out)
}

// Remind queues one notification per user for each watchlist stock that
// reports tomorrow (Indian calendar). It returns how many were queued.
func (s *Service) Remind(ctx context.Context) (int, error) {
	now := s.now().In(store.IST)
	if now.Hour()*60+now.Minute() < remindFromMinute {
		return 0, nil
	}
	due, err := s.Store.EarningsOn(ctx, store.ISTTomorrow(now))
	if err != nil {
		return 0, err
	}
	queued := 0
	for _, d := range due {
		title := d.Instrument.Symbol + " earnings tomorrow"
		body := fmt.Sprintf("%s reports on %s (US date), %s.", d.Instrument.Name, formatDate(d.Date), HourLabel(d.Hour))
		ok, err := s.Store.RecordEarningsReminder(ctx, d.UserID, d.Instrument.ID, d.Date, title, body,
			store.DeliveryOptions{TelegramAvailable: s.TelegramAvailable, Now: now})
		if err != nil {
			return queued, err
		}
		if ok {
			slog.Info("earnings reminder", "user", d.UserID, "instrument", d.Instrument.ID, "date", d.Date)
			queued++
		}
	}
	return queued, nil
}

func HourLabel(hour string) string {
	switch hour {
	case "bmo":
		return "before the US market opens"
	case "amc":
		return "after the US market closes"
	case "dmh":
		return "during US market hours"
	default:
		return "time not announced yet"
	}
}

func formatDate(d string) string {
	t, err := time.Parse("2006-01-02", d)
	if err != nil {
		return d
	}
	return t.Format("Mon, 2 Jan")
}
