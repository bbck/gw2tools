package wardrobe

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/bbck/gw2tools/internal/gw2"
)

// API is the subset of the GW2 API a refresh uses.
type API interface {
	AccountSkins(ctx context.Context) ([]int, error)
	AccountFinishers(ctx context.Context) ([]gw2.AccountFinisher, error)
	AccountMinis(ctx context.Context) ([]int, error)
	CurrentBuys(ctx context.Context) ([]gw2.Transaction, error)
	Delivery(ctx context.Context) ([]gw2.DeliveryItem, error)
	Prices(ctx context.Context, ids []int) ([]gw2.Price, error)
	Listings(ctx context.Context, ids []int) ([]gw2.Listing, error)
}

// RefreshOrders is the frequent, cheap refresh: unlocked skins, finishers and minis,
// open buy orders, the delivery box, and the prices and order book for the skin items
// we have orders on. A handful of requests.
//
// Prices come from /v2/commerce/prices. The order book (/v2/commerce/listings) can be
// many minutes older, so it is only used for how much is wanted at the top bid, and
// only when it agrees on what the top bid is. If it can't be fetched, the update is
// still complete apart from ties, and TiesErr is set.
//
// Prices can lag too, so a bid of ours above the reported top bid becomes the top bid.
func RefreshOrders(ctx context.Context, api API, c Catalog, now time.Time) (OrdersUpdate, error) {
	u := OrdersUpdate{At: now, Delivery: map[int]int{}}
	var err error
	if u.Owned, err = ownedUnlocks(ctx, api); err != nil {
		return u, err
	}
	buys, err := api.CurrentBuys(ctx)
	if err != nil {
		return u, fmt.Errorf("buy orders: %w", err)
	}
	orderItems := map[int]bool{}
	for _, b := range buys {
		u.Orders = append(u.Orders, Order{ID: b.ID, ItemID: b.ItemID, Price: b.Price, Quantity: b.Quantity, Created: b.Created})
		if _, ok := c.Items[b.ItemID]; ok {
			orderItems[b.ItemID] = true
		}
	}
	// The delivery box is read after the orders, so an order that fills in between is
	// seen twice (open, and delivered) rather than not at all. The leftover order then
	// shows as redundant until the next refresh, instead of the skin briefly showing as
	// missing with no order.
	box, err := api.Delivery(ctx)
	if err != nil {
		return u, fmt.Errorf("delivery box: %w", err)
	}
	for _, it := range box {
		u.Delivery[it.ID] += it.Count
	}
	ids := slices.Sorted(maps.Keys(orderItems))
	if u.Prices, err = FetchPrices(ctx, api, ids); err != nil {
		return u, err
	}
	listings, err := api.Listings(ctx, ids)
	if err != nil {
		u.TiesErr = fmt.Errorf("couldn't check for ties, but everything else was updated: listings: %w", err)
	}
	for _, l := range listings {
		if p, ok := u.Prices[l.ID]; ok {
			p.TopBuyQuantity = topBuyQuantity(l, p.BuyPrice)
			u.Prices[l.ID] = p
		}
	}
	for _, o := range u.Orders {
		if p, ok := u.Prices[o.ItemID]; ok && o.Price > p.BuyPrice {
			p.BuyPrice, p.TopBuyQuantity = o.Price, 0
			u.Prices[o.ItemID] = p
		}
	}
	return u, nil
}

// ownedUnlocks returns every skin, finisher and mini the account has unlocked.
func ownedUnlocks(ctx context.Context, api API) ([]Key, error) {
	skins, err := api.AccountSkins(ctx)
	if err != nil {
		return nil, fmt.Errorf("account skins: %w", err)
	}
	finishers, err := api.AccountFinishers(ctx)
	if err != nil {
		return nil, fmt.Errorf("account finishers: %w", err)
	}
	minis, err := api.AccountMinis(ctx)
	if err != nil {
		return nil, fmt.Errorf("account minis: %w", err)
	}
	owned := make([]Key, 0, len(skins)+len(finishers)+len(minis))
	for _, id := range skins {
		owned = append(owned, SkinKey(id))
	}
	// A finisher with only charges left is not unlocked.
	for _, f := range finishers {
		if f.Permanent {
			owned = append(owned, FinisherKey(f.ID))
		}
	}
	for _, id := range minis {
		owned = append(owned, MiniKey(id))
	}
	return owned, nil
}

// PriceCandidates returns the items worth pricing: those that unlock a Guaranteed
// Wardrobe Unlock skin, finisher or mini, or a Black Lion weapon set skin, we don't
// have and haven't bought (an item for it in the delivery box), and every tradeable
// claim ticket mini, owned or not, to rank them for selling. Items we have orders on
// are left out because RefreshOrders keeps them current. keep is the items whose
// stored prices a prices refresh keeps: the candidates and the items with orders.
func PriceCandidates(c Catalog, snap Snapshot) (ids, keep []int) {
	skip := map[int]bool{}
	for _, o := range snap.Orders {
		skip[o.ItemID] = true
	}
	want := map[int]bool{}
	for _, tm := range c.Tickets {
		if tm.Item != 0 {
			want[tm.Item] = true
		}
	}
	locked := c.locked(snap)
	tracked := c.tracked()
	for _, it := range c.Items {
		for _, s := range it.Skins {
			if tracked[s] && locked(s) {
				want[it.ID] = true
				break
			}
		}
	}
	for id := range want {
		if !skip[id] {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	keep = append(slices.Clone(ids), slices.Collect(maps.Keys(skip))...)
	return ids, keep
}

// FetchPrices returns the current prices for ids, from /v2/commerce/prices.
func FetchPrices(ctx context.Context, api API, ids []int) (map[int]Price, error) {
	prices, err := api.Prices(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("prices: %w", err)
	}
	out := make(map[int]Price, len(prices))
	for _, p := range prices {
		out[p.ID] = Price{
			ItemID:       p.ID,
			BuyPrice:     p.Buys.UnitPrice,
			BuyQuantity:  p.Buys.Quantity,
			SellPrice:    p.Sells.UnitPrice,
			SellQuantity: p.Sells.Quantity,
		}
	}
	return out, nil
}

// topBuyQuantity is the quantity wanted at top in the order book, or 0 (unknown) when
// the book's own highest bid is different, which means it is out of step with top.
func topBuyQuantity(l gw2.Listing, top int) int {
	quantity := 0
	for _, b := range l.Buys {
		if b.UnitPrice > top {
			return 0
		}
		if b.UnitPrice == top {
			quantity = b.Quantity
		}
	}
	return quantity
}
