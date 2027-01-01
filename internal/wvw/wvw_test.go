package wvw

import (
	"context"
	"testing"
	"time"

	"github.com/bbck/gw2tools/internal/gw2"
)

var relink = time.Date(2027, 1, 9, 2, 0, 0, 0, time.UTC)

type fakeAPI struct {
	API
	matches         []gw2.WvWMatch
	lockout, relink time.Time
	guilds          map[string]string
}

func (f fakeAPI) WvWMatches(context.Context, gw2.Region) ([]gw2.WvWMatch, error) {
	return f.matches, nil
}
func (f fakeAPI) WvWGuilds(context.Context, gw2.Region) (map[string]string, error) {
	return f.guilds, nil
}
func (f fakeAPI) WvWTimer(_ context.Context, _ gw2.Region, name string) (time.Time, error) {
	if name == "lockout" {
		return f.lockout, nil
	}
	return f.relink, nil
}

func week(end time.Time, tiers int) Week {
	w := Week{Team: 11002, Guild: "a"}
	for i := range tiers {
		w.Matches = append(w.Matches, Match{Tier: i + 1, End: end, Sides: []Side{
			{Color: Green, Team: 11001 + 3*i, Points: 10},
			{Color: Blue, Team: 11002 + 3*i, Points: 30},
			{Color: Red, Team: 11003 + 3*i, Points: 20},
		}})
	}
	return w
}

func TestProjection(t *testing.T) {
	v := BuildView(week(relink.Add(-7*24*time.Hour), 3), Season{Relink: relink}, relink.Add(-8*24*time.Hour))
	type dest struct {
		move Move
		tier int
	}
	want := [][]dest{ // by place
		{{Stay, 1}, {Stay, 1}, {Down, 2}},
		{{Up, 1}, {Stay, 2}, {Down, 3}},
		{{Up, 2}, {Stay, 3}, {Stay, 3}},
	}
	for i, tier := range v.Tiers {
		// Blue is first, red second and green last, but they're shown by color.
		if tier.Rows[0].Color != Green || tier.Rows[1].Color != Blue || tier.Rows[2].Color != Red {
			t.Errorf("tier %d is not in the order green, blue, red: %+v", i+1, tier.Rows)
		}
		for j, r := range []Row{tier.Rows[1], tier.Rows[2], tier.Rows[0]} {
			if got := (dest{r.Move, r.NextTier}); got != want[i][j] {
				t.Errorf("tier %d place %d goes %v, want %v", i+1, j+1, got, want[i][j])
			}
			if r.Rank != i*3+j+1 || r.Place != j+1 {
				t.Errorf("tier %d row %d: rank %d place %d", i+1, j, r.Rank, r.Place)
			}
		}
	}
	if v.Mine == nil || v.Mine.Rank != 1 || v.MineTier != 1 || v.LastWeek {
		t.Errorf("mine = %+v in tier %d, last week %v", v.Mine, v.MineTier, v.LastWeek)
	}
}

func TestTiesUseWarScore(t *testing.T) {
	w := Week{Matches: []Match{{Tier: 1, Sides: []Side{{Team: 1, Points: 5, Score: 1}, {Team: 2, Points: 5, Score: 9}, {Team: 3, Points: 4}}}}}
	rows := BuildView(w, Season{}, time.Now()).Tiers[0].Rows
	if rows[0].Team != 2 || !rows[0].Tied || !rows[1].Tied || rows[2].Tied {
		t.Errorf("rows = %+v", rows)
	}
}

func TestLastWeek(t *testing.T) {
	w := week(relink.Add(-2*time.Minute), 1)
	for _, now := range []time.Time{relink.Add(-time.Hour), relink.Add(time.Minute)} {
		if !BuildView(w, Season{Relink: relink}, now).LastWeek {
			t.Errorf("at %v: the week ending at the relink should be the last", now)
		}
	}
}

func TestUpcoming(t *testing.T) {
	now := relink.Add(-time.Hour)
	for _, tc := range []struct {
		name string
		s    Season
		want Upcoming
	}{
		{"never checked", Season{}, UpcomingUnchecked},
		{"old list", Season{Listing: ListingCurrent, GuildTeam: 11005}, UpcomingPending},
		{"could be either", Season{Listing: ListingUnknown, GuildTeam: 11005}, UpcomingUnclear},
		{"new team", Season{Listing: ListingNext, GuildTeam: 11005}, UpcomingChange},
		{"same team", Season{Listing: ListingNext, GuildTeam: 11002}, UpcomingSame},
		{"not placed", Season{Listing: ListingNext}, UpcomingUnlisted},
	} {
		if tc.s.Listing != "" {
			tc.s.Guild, tc.s.Relink = "a", relink
		}
		if got := upcoming(week(relink, 1), tc.s, now); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
	s := Season{Guild: "a", Relink: relink, Listing: ListingNext, GuildTeam: 11005}
	if got := upcoming(Week{Guild: "b"}, s, now); got != UpcomingUnchecked {
		t.Errorf("after changing guild: %s", got)
	}
	if got := upcoming(Week{}, s, now); got != UpcomingNoGuild {
		t.Errorf("without a guild: %s", got)
	}
	if got := upcoming(week(relink, 1), s, relink); got != UpcomingUnchecked {
		t.Errorf("once relinked: %s", got)
	}
}

// A season from its first read, through the new teams coming out, to the next season.
func TestSeasonListing(t *testing.T) {
	ctx := context.Background()
	lockout := relink.Add(-4 * 24 * time.Hour)
	old := map[string]string{"A": "11001", "B": "11002", "C": "11003", "D": "11004", "E": "11005"}
	next := map[string]string{"A": "11002", "B": "11003", "C": "11003", "D": "11001", "F": "11005"}
	api := fakeAPI{lockout: lockout, relink: relink, guilds: old}
	var base Baseline
	step := func(name string, now time.Time, listing Listing, team int) {
		t.Helper()
		var s Season
		var err error
		s, base, err = RefreshSeason(ctx, api, gw2.NA, "a", base, now)
		if err != nil || s.Listing != listing || s.GuildTeam != team {
			t.Errorf("%s: %+v, %v; want %s and team %d", name, s, err, listing, team)
		}
	}
	step("first read", lockout.Add(-time.Hour), ListingCurrent, 11001)
	api.guilds = map[string]string{"A": "11009", "B": "11002", "C": "11003", "D": "11004", "E": "11005"}
	step("one guild moved", lockout.Add(-time.Minute), ListingCurrent, 11009)
	api.lockout = lockout.Add(28 * 24 * time.Hour) // rolls over to the next season's
	api.guilds = old
	step("locked", lockout.Add(time.Hour), ListingCurrent, 11001)
	api.guilds = next
	step("new teams out", lockout.Add(24*time.Hour), ListingNext, 11002)
	api.relink = relink.Add(28 * 24 * time.Hour)
	step("next season", relink.Add(time.Minute), ListingCurrent, 11002)

	for _, l := range []time.Time{lockout, lockout.Add(28 * 24 * time.Hour)} {
		api.lockout, api.relink, base = l, relink, Baseline{}
		step("first read after the lockout", lockout.Add(time.Hour), ListingUnknown, 11002)
	}
}

func TestRefreshWeekRejectsBadMatches(t *testing.T) {
	for name, m := range map[string][]gw2.WvWMatch{
		"none":    nil,
		"bad id":  {{ID: "x"}},
		"no team": {{ID: "1-1", AllWorlds: map[string][]int{"green": {1001}}}},
	} {
		if _, _, err := RefreshWeek(context.Background(), fakeAPI{matches: m}, gw2.NA, Week{}, time.Now()); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
