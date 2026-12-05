package wardrobe

import (
	"slices"
	"testing"
)

// ticketsCatalog has five claim ticket minis: four tradeable (items 1x) and one that
// can't be sold.
func ticketsCatalog() Catalog {
	c := Catalog{Skins: map[Key]Skin{}, Items: map[int]Item{}}
	for _, m := range []struct {
		id, item, cost int
		name           string
	}{
		{1, 11, 1, "Mini Cheap"},
		{2, 12, 5, "Mini Pricey"},
		{3, 13, 2, "Mini Mid"},
		{4, 0, 2, "Mini Account Bound"},
		{5, 15, 10, "Mini Unpriced"},
	} {
		c.Skins[MiniKey(m.id)] = Skin{ID: MiniKey(m.id), Name: m.name, Section: "mini"}
		if m.item != 0 {
			c.Items[m.item] = Item{ID: m.item, Name: m.name, Skins: []Key{MiniKey(m.id)}}
		}
		c.Tickets = append(c.Tickets, TicketMini{Mini: m.id, Item: m.item, Cost: m.cost})
	}
	return c
}

func miniNames(rows []TicketRow) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.Mini.Name)
	}
	return out
}

func TestAfterFees(t *testing.T) {
	for price, want := range map[int]int{0: 0, 1: 0, 2: 0, 3: 1, 10: 8, 100: 85, 12345: 10493, 10_000: 8_500} {
		if got := afterFees(price); got != want {
			t.Errorf("afterFees(%d) = %d, want %d", price, got, want)
		}
	}
}

func TestTicketsRankedByListingValuePerTicket(t *testing.T) {
	snap := Snapshot{
		Owned: map[Key]bool{MiniKey(1): true},
		Prices: map[int]Price{
			11: price(11, 900, 1000),   // 850 per ticket listed
			12: price(12, 4000, 10000), // 5 tickets: 1700 per ticket listed, 680 instant
			13: price(13, 3000, 2000),  // 2 tickets: 850 per ticket listed, ties with the cheap mini
			15: price(15, 500, 0),      // no sell listings
		},
	}
	v := BuildTickets(ticketsCatalog(), snap, 10)
	if want := []string{"Mini Pricey", "Mini Mid", "Mini Cheap"}; !slices.Equal(miniNames(v.Sell), want) {
		t.Errorf("sell = %q, want %q (ties broken by the instant price)", miniNames(v.Sell), want)
	}
	top := v.Sell[0]
	if top.Listing != 8500 || top.PerTicket() != 1700 || top.Instant != 3400 || top.InstantPerTicket() != 680 {
		t.Errorf("top row = %+v, per ticket %d, instant per ticket %d", top, top.PerTicket(), top.InstantPerTicket())
	}
	if v.BestPerTicket() != 1700 || v.Unpriced != 1 {
		t.Errorf("best per ticket = %d, unpriced = %d; want 1700 and 1", v.BestPerTicket(), v.Unpriced)
	}
	if !v.Sell[2].Owned || v.Sell[0].Owned {
		t.Error("owned minis are still worth selling, and marked owned")
	}

	// A mini listed so low that nothing is left after fees is priced, just worth 0.
	snap.Prices[15] = price(15, 0, 2)
	if v := BuildTickets(ticketsCatalog(), snap, 10); v.Unpriced != 0 || len(v.Sell) != 4 || v.Sell[3].Mini.Name != "Mini Unpriced" || v.Sell[3].PerTicket() != 0 {
		t.Errorf("2c listing: unpriced = %d, sell = %q", v.Unpriced, miniNames(v.Sell))
	}

	if v := BuildTickets(ticketsCatalog(), snap, 1); len(v.Sell) != 1 || v.BestPerTicket() != 1700 {
		t.Errorf("limit 1: sell = %q, best = %d", miniNames(v.Sell), v.BestPerTicket())
	}
}

func TestTicketsMissingSortedByTickets(t *testing.T) {
	snap := Snapshot{
		Owned:    map[Key]bool{MiniKey(1): true},
		Delivery: map[int]int{15: 1}, // bought the unpriced mini
		Prices:   map[int]Price{12: price(12, 0, 1000)},
	}
	v := BuildTickets(ticketsCatalog(), snap, 10)
	if want := []string{"Mini Account Bound", "Mini Mid", "Mini Pricey"}; !slices.Equal(miniNames(v.Missing), want) {
		t.Errorf("missing = %q, want %q", miniNames(v.Missing), want)
	}
	if v.Total != 5 || v.Owned != 1 || v.Bought != 1 || v.MissingTickets != 9 {
		t.Errorf("total %d, owned %d, bought %d, missing tickets %d; want 5, 1, 1, 9", v.Total, v.Owned, v.Bought, v.MissingTickets)
	}
	// The best mini to sell raises 850 / 5 = 170 a ticket, so 2 tickets are worth 340.
	if r := v.Missing[0]; r.TicketsValue != 340 || r.Item.ID != 0 {
		t.Errorf("account bound row = %+v", r)
	}
	// The bought mini is flagged in the list to sell, not shown as missing.
	snap.Prices[15] = price(15, 0, 50000)
	v = BuildTickets(ticketsCatalog(), snap, 10)
	if r := v.Sell[0]; r.Mini.Name != "Mini Unpriced" || !r.Bought || r.Owned {
		t.Errorf("bought row = %+v", r)
	}
}

func TestPriceCandidatesIncludeTicketMinis(t *testing.T) {
	c := ticketsCatalog()
	snap := Snapshot{
		Owned:  map[Key]bool{MiniKey(1): true}, // owned minis are still priced, to sell
		Orders: []Order{{ItemID: 12}},          // kept current by the orders refresh
	}
	ids, keep := PriceCandidates(c, snap)
	if want := []int{11, 13, 15}; !slices.Equal(ids, want) {
		t.Errorf("candidates = %v, want %v", ids, want)
	}
	slices.Sort(keep)
	if want := []int{11, 12, 13, 15}; !slices.Equal(keep, want) {
		t.Errorf("keep = %v, want %v", keep, want)
	}
}

func TestCheaperToBuy(t *testing.T) {
	for _, tc := range []struct {
		sell, value int
		want        bool
	}{
		{sell: 800, value: 850, want: true},
		{sell: 850, value: 850},
		{sell: 1000, value: 850},
		{sell: 0, value: 850}, // not on the trading post
	} {
		r := TicketRow{Price: Price{SellPrice: tc.sell}, TicketsValue: tc.value}
		if got := r.CheaperToBuy(); got != tc.want {
			t.Errorf("sell %d, tickets value %d: cheaper to buy = %v, want %v", tc.sell, tc.value, got, tc.want)
		}
	}
}
