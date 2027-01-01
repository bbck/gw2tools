package wvw

import (
	"cmp"
	"fmt"
	"slices"
	"time"
)

// Move is where a team is heading at the next reset.
type Move string

const (
	Up   Move = "up"
	Stay Move = "stay"
	Down Move = "down"
)

// Row is one team in the rankings.
type Row struct {
	Side
	Name  string
	Rank  int // across all tiers, from 1
	Place int // in the matchup, from 1
	Tied  bool
	Mine  bool

	// If the week ended now. Meaningless when View.LastWeek.
	Move     Move
	NextTier int
}

// KD is the team's kills per death, such as "1.56", or "" before its first death.
func (r Row) KD() string {
	if r.Deaths == 0 {
		return ""
	}
	return fmt.Sprintf("%.2f", float64(r.Kills)/float64(r.Deaths))
}

// Tier is one matchup, its teams in the order green, blue, red.
type Tier struct {
	Tier int
	Rows []Row
}

// Upcoming is what is known of the account's team after the relink.
type Upcoming string

const (
	UpcomingNoGuild   Upcoming = "no-guild"  // no WvW guild to look up
	UpcomingUnchecked Upcoming = "unchecked" // the guild hasn't been looked up yet
	UpcomingPending   Upcoming = "pending"   // the new teams aren't out
	UpcomingUnclear   Upcoming = "unclear"   // can't tell whether the list is the new one
	UpcomingUnlisted  Upcoming = "unlisted"  // the new teams are out, without the guild
	UpcomingSame      Upcoming = "same"
	UpcomingChange    Upcoming = "change"
)

// View is the matchups page.
type View struct {
	Tiers    []Tier
	Team     string // the account's team, "" if unknown
	Mine     *Row   // its row, nil if it isn't in a matchup
	MineTier int
	Reset    time.Time // when the week ends
	Ended    bool      // the week is over and the API has no new matchups yet

	Relink    time.Time // zero if not known
	Lockout   time.Time // zero if passed or not known
	LastWeek  bool      // the next reset is the relink
	Upcoming  Upcoming
	GuildTeam string // the team the account's guild is listed on, if any
}

// BuildView ranks the teams and projects the next reset from the current standings.
func BuildView(w Week, s Season, now time.Time) View {
	var v View
	if w.Team != 0 {
		v.Team = TeamName(w.Team)
	}
	if len(w.Matches) > 0 {
		v.Reset = w.Matches[0].End
		v.Ended = !now.Before(v.Reset)
	}
	// Matches end a couple of minutes before the reset itself.
	v.LastWeek = !v.Reset.IsZero() && s.Relink.Sub(v.Reset).Abs() < 24*time.Hour
	if s.Relink.After(now) {
		v.Relink = s.Relink
		if s.Lockout.After(now) && s.Lockout.Before(s.Relink) {
			v.Lockout = s.Lockout
		}
	}
	v.Upcoming = upcoming(w, s, now)
	if s.Guild == w.Guild && s.GuildTeam != 0 {
		v.GuildTeam = TeamName(s.GuildTeam)
	}

	rank := 0
	for _, m := range w.Matches {
		sides := slices.Clone(m.Sides)
		slices.SortStableFunc(sides, func(a, b Side) int {
			return cmp.Or(cmp.Compare(b.Points, a.Points), cmp.Compare(b.Score, a.Score))
		})
		t := Tier{Tier: m.Tier}
		for i, side := range sides {
			rank++
			r := Row{Side: side, Name: TeamName(side.Team), Rank: rank, Place: i + 1, Mine: side.Team == w.Team}
			r.Tied = (i > 0 && sides[i-1].Points == side.Points) || (i+1 < len(sides) && sides[i+1].Points == side.Points)
			r.Move, r.NextTier = project(m.Tier, i+1, len(sides), len(w.Matches))
			t.Rows = append(t.Rows, r)
			if r.Mine {
				v.Mine, v.MineTier = &r, m.Tier
			}
		}
		slices.SortFunc(t.Rows, func(a, b Row) int {
			return cmp.Compare(slices.Index(colors, a.Color), slices.Index(colors, b.Color))
		})
		v.Tiers = append(v.Tiers, t)
	}
	return v
}

// project is where a team placed place-th of n goes at a reset with no relink: the
// winner moves up a tier, the last moves down, and the rest stay.
func project(tier, place, n, tiers int) (Move, int) {
	switch {
	case place == 1 && tier > 1:
		return Up, tier - 1
	case place == n && tier < tiers:
		return Down, tier + 1
	}
	return Stay, tier
}

func upcoming(w Week, s Season, now time.Time) Upcoming {
	switch {
	case w.Guild == "":
		return UpcomingNoGuild
	case s.Guild != w.Guild || !s.Relink.After(now):
		return UpcomingUnchecked
	case s.Listing == ListingCurrent:
		return UpcomingPending
	case s.Listing == ListingUnknown:
		return UpcomingUnclear
	case s.GuildTeam == 0:
		return UpcomingUnlisted
	case s.GuildTeam == w.Team:
		return UpcomingSame
	}
	return UpcomingChange
}
