package web

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bbck/gw2tools/internal/gw2"
	"github.com/bbck/gw2tools/internal/store"
	"github.com/bbck/gw2tools/internal/wardrobe"
	"github.com/bbck/gw2tools/internal/wvw"
)

// RunScheduler runs Tick now and then every orders interval until ctx is done.
func (s *Server) RunScheduler(ctx context.Context) {
	t := time.NewTicker(s.intervals.Orders)
	defer t.Stop()
	for {
		if err := s.Tick(ctx); err != nil && ctx.Err() == nil {
			s.log.Error("refresh failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick refreshes orders, then prices if the last prices refresh attempt, successful
// or not, is at least the prices interval old, then the Black Lion Chest sets if they
// were last attempted before the latest midnight UTC. Attempts are stored, so restarts
// do not cause extra refreshes. The WvW refreshes don't need the catalogue, so they run
// without one.
func (s *Server) Tick(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	cat, seeded, err := s.loadCatalog(ctx)
	if err != nil {
		return err
	}
	if !seeded {
		s.log.Warn("skipping refresh: catalogue not seeded, run `mise run seed`")
		return s.refreshWvW(ctx)
	}
	return errors.Join(s.refreshOrders(ctx, cat), s.maybeRefreshPrices(ctx, cat), s.maybeRefreshChest(ctx), s.refreshWvW(ctx))
}

// run runs one refresh job. A scheduled job's attempt is recorded before it starts,
// so a failing run waits a full interval. Its stored error is cleared after a good
// run, even if shutdown begins just after it saved, and replaced after a failed one,
// unless the failure is from shutting down.
func (s *Server) run(ctx context.Context, job store.Job, scheduled bool, fn func(start time.Time) error) error {
	start := s.now()
	if scheduled {
		if err := s.store.SetAttempt(ctx, job, start); err != nil {
			return fmt.Errorf("%s: recording attempt: %w", job, err)
		}
	}
	err := fn(start)
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("%s: %w", job, err)
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if serr := s.store.SetError(context.WithoutCancel(ctx), job, msg); serr != nil {
		s.log.Error("recording refresh error", "job", job, "err", serr)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", job, err)
	}
	return nil
}

func (s *Server) refreshOrders(ctx context.Context, cat wardrobe.Catalog) error {
	return s.run(ctx, store.JobOrders, false, func(start time.Time) error {
		u, err := wardrobe.RefreshOrders(ctx, s.api, cat, start)
		if err == nil {
			err = s.store.SaveOrders(ctx, u)
		}
		if err != nil {
			return err
		}
		s.log.Info("refreshed orders", "unlocked", len(u.Owned), "orders", len(u.Orders), "delivery_items", len(u.Delivery), "took", s.now().Sub(start).Round(time.Millisecond))
		return u.TiesErr // the rest of the refresh is saved; the page shows the error
	})
}

// maybeRefreshPrices prices against the stored account state, which the orders
// refresh has just saved (or, if it failed, the last good one).
func (s *Server) maybeRefreshPrices(ctx context.Context, cat wardrobe.Catalog) error {
	tried, err := s.store.AttemptedAt(ctx, store.JobPrices)
	if err != nil || s.now().Sub(tried) < s.intervals.Prices {
		return err
	}
	snap, err := s.store.LoadSnapshot(ctx)
	if err != nil {
		return err
	}
	s.pricing.Store(true)
	defer s.pricing.Store(false)
	return s.run(ctx, store.JobPrices, true, func(start time.Time) error {
		ids, keep := wardrobe.PriceCandidates(cat, snap)
		s.log.Info("refreshing prices", "items", len(ids), "requests", gw2.Requests(len(ids)))
		prices, err := wardrobe.FetchPrices(ctx, s.api, ids)
		if err == nil {
			err = s.store.SavePrices(ctx, keep, prices, start)
		}
		if err != nil {
			return err
		}
		s.log.Info("refreshed prices", "prices", len(prices), "took", s.now().Sub(start).Round(time.Millisecond))
		return nil
	})
}

// maybeRefreshChest asks the wiki which weapon sets are in the Black Lion Chest, once
// a day: on the first tick after midnight UTC, which leaves the wiki time to catch up
// with a game update. A server that was down at midnight checks when it starts.
func (s *Server) maybeRefreshChest(ctx context.Context) error {
	tried, err := s.store.AttemptedAt(ctx, store.JobChest)
	if err != nil || !tried.Before(lastMidnightUTC(s.now())) {
		return err
	}
	return s.run(ctx, store.JobChest, true, func(time.Time) error {
		sets, err := s.chest.ChestSets(ctx)
		if err == nil {
			err = s.store.SaveChestSets(ctx, sets)
		}
		if err != nil {
			return err
		}
		s.log.Info("checked black lion chest", "sets", sets)
		return nil
	})
}

// refreshWvW refreshes the matchups, then the season, which looks up the guild the
// matchups refresh stored.
func (s *Server) refreshWvW(ctx context.Context) error {
	return errors.Join(s.maybeRefreshWeek(ctx), s.maybeRefreshSeason(ctx))
}

func (s *Server) maybeRefreshWeek(ctx context.Context) error {
	tried, err := s.store.AttemptedAt(ctx, store.JobWvW)
	if err != nil || s.now().Sub(tried) < wvwInterval {
		return err
	}
	return s.run(ctx, store.JobWvW, true, func(start time.Time) error {
		prev, err := s.store.WvWWeek(ctx)
		if err != nil {
			return err
		}
		week, accountErr, err := wvw.RefreshWeek(ctx, s.api, s.region, prev, start)
		if err == nil {
			err = s.store.SaveWvWWeek(ctx, week)
		}
		if err != nil {
			return err
		}
		s.log.Info("refreshed wvw matchups", "tiers", len(week.Matches), "team", week.Team)
		return accountErr // the matchups are saved; the page shows the error
	})
}

// maybeRefreshSeason runs hourly, and once as soon as a relink has happened.
func (s *Server) maybeRefreshSeason(ctx context.Context) error {
	tried, err := s.store.AttemptedAt(ctx, store.JobSeason)
	if err != nil {
		return err
	}
	old, err := s.store.WvWSeason(ctx)
	if err != nil {
		return err
	}
	relinked := tried.Before(old.Relink) && !s.now().Before(old.Relink)
	if s.now().Sub(tried) < seasonInterval && !relinked {
		return nil
	}
	return s.run(ctx, store.JobSeason, true, func(start time.Time) error {
		week, err := s.store.WvWWeek(ctx)
		if err != nil {
			return err
		}
		base, err := s.store.WvWBaseline(ctx)
		if err != nil {
			return err
		}
		season, base, err := wvw.RefreshSeason(ctx, s.api, s.region, week.Guild, base, start)
		if err == nil {
			err = s.store.SaveWvWSeason(ctx, season, base)
		}
		if err != nil {
			return err
		}
		s.log.Info("refreshed wvw season", "relink", season.Relink, "listing", season.Listing, "guild_team", season.GuildTeam)
		return nil
	})
}

func lastMidnightUTC(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
