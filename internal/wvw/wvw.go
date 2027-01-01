// Package wvw tracks one region's World vs. World matchups: the weekly tiers,
// where each team is heading, and the account's team now and after the next relink.
package wvw

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bbck/gw2tools/internal/gw2"
)

// API is the part of the GW2 API the refreshes use.
type API interface {
	WvWMatches(ctx context.Context, region gw2.Region) ([]gw2.WvWMatch, error)
	AccountWvW(ctx context.Context) (gw2.AccountWvW, error)
	WvWTimer(ctx context.Context, region gw2.Region, name string) (time.Time, error)
	WvWGuilds(ctx context.Context, region gw2.Region) (map[string]string, error)
}

// Color is a team's side in its matchup.
type Color string

const (
	Green Color = "green"
	Blue  Color = "blue"
	Red   Color = "red"
)

// colors are the sides in the order they are shown.
var colors = []Color{Green, Blue, Red}

// teamNames are the teams: NA ids start at 11001, EU ids at 12001. The API has no
// endpoint for them.
var teamNames = map[int]string{
	11001: "Moogooloo",
	11002: "Rall's Rest",
	11003: "Domain of Torment",
	11004: "Yohlon Haven",
	11005: "Tombs of Drascir",
	11006: "Hall of Judgment",
	11007: "Throne of Balthazar",
	11008: "Dwayna's Temple",
	11009: "Abaddon's Prison",
	11010: "Cathedral of Blood",
	11011: "Lutgardis Conservatory",
	11012: "Mosswood",

	12001: "Skrittsburgh",
	12002: "Fortune's Vale",
	12003: "Silent Woods",
	12004: "Ettin's Back",
	12005: "Domain of Anguish",
	12006: "Palawadan",
	12007: "Bloodstone Gulch",
	12008: "Frost Citadel",
	12009: "Dragrimmar",
	12010: "Grenth's Door",
	12011: "Mirror of Lyssa",
	12012: "Melandru's Dome",
	12013: "Kormir's Library",
	12014: "Great House Aviary",
	12015: "Bava Nisos",
	12016: "Temple of Febe",
	12017: "Gyala Hatchery",
	12018: "Grekvelnn Burrows",
	12019: "Stormguard",
	12020: "Sifhalla",
	12021: "Hrothgar's Pass",
}

// TeamName is the name of a team, or its id if it isn't a known one.
func TeamName(id int) string {
	if n, ok := teamNames[id]; ok {
		return n
	}
	return fmt.Sprintf("Team %d", id)
}

// Side is one team's standing in a matchup.
type Side struct {
	Color  Color
	Team   int
	Points int // victory points, which decide the matchup
	Score  int // war score
	Kills  int
	Deaths int
}

// Match is one tier's matchup for the week.
type Match struct {
	Tier  int // 1 is the top
	End   time.Time
	Sides []Side
}

// Week is the current matchups and the account's place in them.
type Week struct {
	At      time.Time
	Matches []Match // by tier
	Team    int     // the account's team, 0 if unknown
	Guild   string  // the account's chosen WvW guild, "" if none or not readable
}

// RefreshWeek fetches the region's matchups and the account's team. If only the account
// request fails, the week is still good, with prev's team and guild, and accountErr
// says what went wrong.
func RefreshWeek(ctx context.Context, api API, region gw2.Region, prev Week, now time.Time) (w Week, accountErr, err error) {
	raw, err := api.WvWMatches(ctx, region)
	if err != nil {
		return w, nil, err
	}
	w = Week{At: now, Team: prev.Team, Guild: prev.Guild}
	for _, m := range raw {
		match, err := parseMatch(m)
		if err != nil {
			return w, nil, err
		}
		w.Matches = append(w.Matches, match)
	}
	if len(w.Matches) == 0 {
		return w, nil, fmt.Errorf("the API lists no %s WvW matches", region.Adjective())
	}
	slices.SortFunc(w.Matches, func(a, b Match) int { return a.Tier - b.Tier })
	acct, err := api.AccountWvW(ctx)
	if err != nil {
		return w, fmt.Errorf("reading the account's team (the matchups were updated): %w", err), nil
	}
	w.Team, w.Guild = acct.Team, acct.Guild
	return w, nil, nil
}

func parseMatch(m gw2.WvWMatch) (Match, error) {
	var region, tier int
	if _, err := fmt.Sscanf(m.ID, "%d-%d", &region, &tier); err != nil {
		return Match{}, fmt.Errorf("match id %q: %w", m.ID, err)
	}
	out := Match{Tier: tier, End: m.EndTime}
	for _, c := range colors {
		// Team ids are mixed in with those of the old worlds, which are below 10000.
		ids := m.AllWorlds[string(c)]
		i := slices.IndexFunc(ids, func(id int) bool { return id >= 10000 })
		if i < 0 {
			return out, fmt.Errorf("match %s has no %s team", m.ID, c)
		}
		side := string(c)
		out.Sides = append(out.Sides, Side{
			Color: c, Team: ids[i], Points: m.VictoryPoints[side], Score: m.Scores[side],
			Kills: m.Kills[side], Deaths: m.Deaths[side],
		})
	}
	return out, nil
}

// Listing says what the API's guild-to-team list shows.
type Listing string

const (
	ListingCurrent Listing = "current" // the teams now playing
	ListingNext    Listing = "next"    // the teams after the relink
	// ListingUnknown: first read after guild choices locked, so it could be either.
	ListingUnknown Listing = "unknown"
)

// Season is the time until the next relink, and what is known of the teams after it.
type Season struct {
	Lockout   time.Time // when guild choices lock
	Relink    time.Time
	Listing   Listing
	Guild     string // the guild GuildTeam is for
	GuildTeam int    // the team Guild is listed on, 0 if it isn't
}

// Baseline is the guild-to-team list as first read in a season. The API replaces the
// list with the next season's some days before the relink without saying so; a
// list that no longer agrees with the baseline is the new one.
type Baseline struct {
	Relink time.Time // the relink that ends the season
	Late   bool      // read after guild choices locked
	Guilds map[string]string
}

// RefreshSeason fetches the region's relink timers and the guild-to-team list. The returned
// baseline is base, or a new one if a new season has started.
func RefreshSeason(ctx context.Context, api API, region gw2.Region, guild string, base Baseline, now time.Time) (Season, Baseline, error) {
	s := Season{Guild: guild}
	var err error
	if s.Lockout, err = api.WvWTimer(ctx, region, "lockout"); err != nil {
		return s, base, err
	}
	if s.Relink, err = api.WvWTimer(ctx, region, "teamAssignment"); err != nil {
		return s, base, err
	}
	guilds, err := api.WvWGuilds(ctx, region)
	if err != nil {
		return s, base, err
	}
	if len(guilds) == 0 {
		return s, base, fmt.Errorf("the API lists no %s WvW guilds", region.Adjective())
	}
	if !base.Relink.Equal(s.Relink) {
		// A lockout after the relink is the next season's: this one's has passed.
		locked := !now.Before(s.Lockout) || s.Lockout.After(s.Relink)
		base = Baseline{Relink: s.Relink, Late: locked, Guilds: guilds}
	}
	switch {
	case redealt(base.Guilds, guilds):
		s.Listing = ListingNext
	case base.Late:
		s.Listing = ListingUnknown
	default:
		s.Listing = ListingCurrent
	}
	if t := guilds[strings.ToUpper(guild)]; t != "" {
		if _, err := fmt.Sscan(t, &s.GuildTeam); err != nil {
			return s, base, fmt.Errorf("team id %q: %w", t, err)
		}
	}
	return s, base, nil
}

// redealt reports whether the guilds in both lists were dealt new teams. A relink
// moves nearly all of them; a quarter is well clear of any single guilds moving.
func redealt(before, after map[string]string) bool {
	both, moved := 0, 0
	for g, t := range before {
		if now, ok := after[g]; ok {
			both++
			if now != t {
				moved++
			}
		}
	}
	return moved*4 > both
}
