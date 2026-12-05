package wardrobe

import (
	"cmp"
	"slices"
)

// afterFees is what selling one item at price on the trading post pays out: the price
// less the 5% listing fee and 10% exchange fee, each rounded and at least 1 copper.
func afterFees(price int) int {
	fee := func(percent int) int { return max(1, (price*percent+50)/100) }
	return max(price-fee(5)-fee(10), 0)
}

// TicketRow is a mini sold for Black Lion Miniature Claim Tickets.
type TicketRow struct {
	Rank   int // position in the list to sell; only set on Sell rows
	Mini   Skin
	Item   Item  // the vendor's item, zero if it can't be sold
	Cost   int   // in tickets
	Price  Price // trading post state for Item
	Owned  bool  // unlocked
	Bought bool  // waiting in the delivery box
	// Listing and Instant are what selling one pays after the trading post fees,
	// listed at the lowest sell price or sold to the top bid; 0 without that price.
	Listing int
	Instant int
	// TicketsValue is what the mini's tickets would raise spent on the best mini to
	// sell instead: Cost times the view's BestPerTicket. Only set on Missing rows.
	TicketsValue int
}

// CheaperToBuy reports whether buying the mini on the trading post costs less than its
// tickets would raise spent on the best mini to sell.
func (r TicketRow) CheaperToBuy() bool {
	return r.Price.SellPrice > 0 && r.Price.SellPrice < r.TicketsValue
}

// PerTicket is Listing per ticket spent.
func (r TicketRow) PerTicket() int { return perTicket(r.Listing, r.Cost) }

// InstantPerTicket is Instant per ticket spent.
func (r TicketRow) InstantPerTicket() int { return perTicket(r.Instant, r.Cost) }

func perTicket(value, cost int) int {
	if cost <= 0 {
		return 0
	}
	return value / cost
}

type TicketsView struct {
	Limit int
	// Sell are the Limit best minis to buy with tickets and sell: the most per ticket
	// listed at the lowest sell price, after fees.
	Sell []TicketRow
	// Unpriced counts tradeable ticket minis without a lowest sell price (not priced
	// yet, or no sell listings), so they can't be ranked.
	Unpriced int
	// Missing are the ticket minis neither unlocked nor bought, fewest tickets first.
	Missing []TicketRow
	// MissingTickets is the tickets needed for all of Missing.
	MissingTickets int
	// Total ticket minis; Owned are unlocked and Bought are waiting in the delivery box.
	Total  int
	Owned  int
	Bought int
}

// BestPerTicket is the most a ticket raises, the best mini to sell's PerTicket; 0 if
// no mini is priced.
func (v TicketsView) BestPerTicket() int {
	if len(v.Sell) == 0 {
		return 0
	}
	return v.Sell[0].PerTicket()
}

// BuildTickets combines the catalogue and the latest snapshot into the claim tickets
// page.
func BuildTickets(c Catalog, snap Snapshot, limit int) TicketsView {
	v := TicketsView{Limit: limit, Total: len(c.Tickets)}
	state := c.unlockState(snap)
	for _, tm := range c.Tickets {
		key := MiniKey(tm.Mini)
		st := state(key)
		r := TicketRow{Mini: c.Skins[key], Item: c.Items[tm.Item], Cost: tm.Cost, Owned: st == UnlockOwned, Bought: st == UnlockBought}
		if p, ok := snap.Prices[tm.Item]; ok {
			r.Price = p
			r.Listing, r.Instant = afterFees(p.SellPrice), afterFees(p.BuyPrice)
		}
		switch {
		case r.Owned:
			v.Owned++
		case r.Bought:
			v.Bought++
		default:
			v.Missing = append(v.Missing, r)
			v.MissingTickets += r.Cost
		}
		if tm.Item != 0 {
			if r.Price.SellPrice == 0 {
				v.Unpriced++
			} else {
				v.Sell = append(v.Sell, r)
			}
		}
	}
	slices.SortFunc(v.Sell, func(a, b TicketRow) int {
		return cmp.Or(cmp.Compare(b.PerTicket(), a.PerTicket()), cmp.Compare(b.InstantPerTicket(), a.InstantPerTicket()),
			compareSkins(a.Mini, b.Mini))
	})
	if len(v.Sell) > limit {
		v.Sell = v.Sell[:limit]
	}
	for i := range v.Sell {
		v.Sell[i].Rank = i + 1
	}
	best := v.BestPerTicket()
	for i := range v.Missing {
		v.Missing[i].TicketsValue = v.Missing[i].Cost * best
	}
	slices.SortFunc(v.Missing, func(a, b TicketRow) int {
		return cmp.Or(cmp.Compare(a.Cost, b.Cost), compareSkins(a.Mini, b.Mini))
	})
	return v
}
