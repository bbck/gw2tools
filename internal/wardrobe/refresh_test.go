package wardrobe

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/bbck/gw2tools/internal/gw2"
)

type fakeAPI struct {
	owned      []int
	finishers  []gw2.AccountFinisher
	minis      []int
	buys       []gw2.Transaction
	prices     map[int]gw2.Price
	listings   map[int]gw2.Listing
	delivery   []gw2.DeliveryItem
	err        error
	listingErr error
	priceIDs   []int
	listingIDs []int
}

func (f *fakeAPI) AccountSkins(context.Context) ([]int, error) { return f.owned, f.err }
func (f *fakeAPI) AccountFinishers(context.Context) ([]gw2.AccountFinisher, error) {
	return f.finishers, nil
}
func (f *fakeAPI) AccountMinis(context.Context) ([]int, error) { return f.minis, nil }
func (f *fakeAPI) CurrentBuys(context.Context) ([]gw2.Transaction, error) {
	return f.buys, nil
}
func (f *fakeAPI) Delivery(context.Context) ([]gw2.DeliveryItem, error) { return f.delivery, nil }

func (f *fakeAPI) Prices(_ context.Context, ids []int) ([]gw2.Price, error) {
	f.priceIDs = ids
	return pick(f.prices, ids), nil
}
func (f *fakeAPI) Listings(_ context.Context, ids []int) ([]gw2.Listing, error) {
	f.listingIDs = ids
	if f.listingErr != nil {
		return nil, f.listingErr
	}
	return pick(f.listings, ids), nil
}

func TestRefreshOrders(t *testing.T) {
	api := &fakeAPI{
		owned: []int{1, 2},
		// Finisher 7 has only charges left, so it is not unlocked.
		finishers: []gw2.AccountFinisher{{ID: 9, Permanent: true}, {ID: 7}},
		minis:     []int{1},
		buys: []gw2.Transaction{
			{ID: 1, ItemID: 20, Price: 100, Quantity: 1},
			{ID: 2, ItemID: 50, Price: 100, Quantity: 1},
			{ID: 3, ItemID: 999, Price: 100, Quantity: 1}, // not in the catalogue
		},
		delivery: []gw2.DeliveryItem{{ID: 30, Count: 1}, {ID: 30, Count: 2}, {ID: 40, Count: 1}},
		prices: map[int]gw2.Price{
			50: {ID: 50, Buys: gw2.PriceSide{UnitPrice: 110, Quantity: 12}, Sells: gw2.PriceSide{UnitPrice: 199, Quantity: 6}},
		},
		// The order book's total is out of date; only its quantity at the top bid is used.
		listings: map[int]gw2.Listing{
			20: {ID: 20, Buys: []gw2.ListingEntry{{UnitPrice: 110, Quantity: 1}}}, // not in prices
			50: {ID: 50, Buys: []gw2.ListingEntry{{UnitPrice: 110, Quantity: 2}, {UnitPrice: 90, Quantity: 9}}},
		},
	}
	now := time.Unix(1_800_000_000, 0)
	u, err := RefreshOrders(context.Background(), api, testCatalog(), now)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(api.priceIDs, []int{20, 50}) {
		t.Errorf("price ids = %v, want only catalogue items with orders", api.priceIDs)
	}
	if !slices.Equal(api.listingIDs, []int{20, 50}) {
		t.Errorf("listing ids = %v, want only catalogue items with orders", api.listingIDs)
	}
	if len(u.Orders) != 3 || !slices.Equal(u.Owned, []Key{sk(1), sk(2), FinisherKey(9), MiniKey(1)}) || !u.At.Equal(now) {
		t.Errorf("update = %+v", u)
	}
	if u.Delivery[30] != 3 || u.Delivery[40] != 1 {
		t.Errorf("delivery = %v", u.Delivery)
	}
	want := Price{ItemID: 50, BuyPrice: 110, BuyQuantity: 12, SellPrice: 199, SellQuantity: 6, TopBuyQuantity: 2}
	if p := u.Prices[50]; p != want {
		t.Errorf("price 50 = %+v, want %+v", p, want)
	}
	if p, ok := u.Prices[20]; ok {
		t.Errorf("price 20 = %+v, want none: it must not come from the order book", p)
	}
}

// The order book can be many minutes older than the prices. The top bid must come from
// the prices, and the book must not be used for ties when its top bid is different.
func TestRefreshOrdersStaleListings(t *testing.T) {
	entry := func(price, quantity int) gw2.ListingEntry {
		return gw2.ListingEntry{UnitPrice: price, Quantity: quantity}
	}
	for _, tc := range []struct {
		name   string
		ours   int
		top    int // from prices
		book   []gw2.ListingEntry
		status Status
	}{
		{"book has an old higher bid and lacks our order", 90780, 90780,
			[]gw2.ListingEntry{entry(90852, 1), entry(90779, 2)}, StatusTop},
		{"book has an old higher bid above a tie at our price", 90780, 90780,
			[]gw2.ListingEntry{entry(90852, 1), entry(90780, 2)}, StatusTop},
		{"book lacks our order", 91182, 91182, []gw2.ListingEntry{entry(91181, 3)}, StatusTop},
		{"book lacks the bid above ours", 90496, 90498, []gw2.ListingEntry{entry(90496, 1)}, StatusOutbid},
		{"book agrees, tied", 100, 100, []gw2.ListingEntry{entry(100, 2)}, StatusTied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &fakeAPI{
				buys:     []gw2.Transaction{{ID: 1, ItemID: 20, Price: tc.ours, Quantity: 1}},
				prices:   map[int]gw2.Price{20: {ID: 20, Buys: gw2.PriceSide{UnitPrice: tc.top, Quantity: 26}}},
				listings: map[int]gw2.Listing{20: {ID: 20, Buys: tc.book}},
			}
			u, err := RefreshOrders(context.Background(), api, testCatalog(), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			v := BuildView(testCatalog(), Snapshot{Orders: u.Orders, Prices: u.Prices}, 25)
			r := v.Cheapest[0].Orders[0]
			outbidBy := max(0, tc.top-tc.ours)
			if r.Status != tc.status || r.OutbidBy != outbidBy || r.Market.BuyPrice != tc.top {
				t.Errorf("status %v, outbid by %d, top %d; want %v, %d, %d",
					r.Status, r.OutbidBy, r.Market.BuyPrice, tc.status, outbidBy, tc.top)
			}
		})
	}
}

// The order book is only needed for ties, so failing to fetch it doesn't lose the rest.
func TestRefreshOrdersListingsError(t *testing.T) {
	api := &fakeAPI{
		owned:      []int{1},
		buys:       []gw2.Transaction{{ID: 1, ItemID: 20, Price: 100, Quantity: 1}},
		delivery:   []gw2.DeliveryItem{{ID: 30, Count: 1}},
		prices:     map[int]gw2.Price{20: {ID: 20, Buys: gw2.PriceSide{UnitPrice: 100, Quantity: 5}}},
		listingErr: errors.New("api down"),
	}
	u, err := RefreshOrders(context.Background(), api, testCatalog(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(u.TiesErr, api.listingErr) {
		t.Errorf("TiesErr = %v, want the listings error", u.TiesErr)
	}
	if want := (Price{ItemID: 20, BuyPrice: 100, BuyQuantity: 5}); u.Prices[20] != want {
		t.Errorf("price 20 = %+v, want %+v", u.Prices[20], want)
	}
	if len(u.Orders) != 1 || !slices.Equal(u.Owned, []Key{sk(1)}) || u.Delivery[30] != 1 {
		t.Errorf("update = %+v", u)
	}
}

// Prices can lag behind our orders. A bid of ours above the reported top bid is the top
// bid, for costs and for our lower orders, and whether it is tied is unknown.
func TestRefreshOrdersOwnBidAbovePrices(t *testing.T) {
	for _, tc := range []struct {
		name string
		top  int // from prices
		book []gw2.ListingEntry
	}{
		{"book agrees with the old price", 100, []gw2.ListingEntry{{UnitPrice: 100, Quantity: 3}}},
		{"book has our new price", 100, []gw2.ListingEntry{{UnitPrice: 110, Quantity: 3}, {UnitPrice: 100, Quantity: 3}}},
		{"no bids reported", 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &fakeAPI{
				buys: []gw2.Transaction{
					{ID: 1, ItemID: 20, Price: 110, Quantity: 1},
					{ID: 2, ItemID: 20, Price: 100, Quantity: 1},
				},
				prices: map[int]gw2.Price{20: {ID: 20,
					Buys:  gw2.PriceSide{UnitPrice: tc.top},
					Sells: gw2.PriceSide{UnitPrice: 500, Quantity: 1},
				}},
				listings: map[int]gw2.Listing{20: {ID: 20, Buys: tc.book}},
			}
			u, err := RefreshOrders(context.Background(), api, testCatalog(), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			v := BuildView(testCatalog(), Snapshot{Orders: u.Orders, Prices: u.Prices}, 25)
			r := v.Cheapest[0]
			if r.Cost != 110 || r.SuggestedBid != 111 {
				t.Errorf("cost %d, suggested bid %d; want 110, 111", r.Cost, r.SuggestedBid)
			}
			high, low := r.Orders[0], r.Orders[1]
			if high.Status != StatusTop || low.Status != StatusBehindOwn || low.SuggestedBid != 0 {
				t.Errorf("110 is %v; 100 is %v, suggesting %d; want %v; %v, 0",
					high.Status, low.Status, low.SuggestedBid, StatusTop, StatusBehindOwn)
			}
		})
	}
}

func TestPriceCandidates(t *testing.T) {
	// Skin 1 owned; item 40 has an order; item 50 is a non-GWU skin.
	snap := Snapshot{Owned: map[Key]bool{sk(1): true}, Orders: []Order{{ItemID: 40}}}
	got, keep := PriceCandidates(testCatalog(), snap)
	if want := []int{20, 30}; !slices.Equal(got, want) {
		t.Errorf("candidates = %v, want %v", got, want)
	}
	// The order item's price is kept current by the orders refresh, so it is kept.
	if want := []int{20, 30, 40}; !slices.Equal(keep, want) {
		t.Errorf("keep = %v, want %v", keep, want)
	}
	// Bought the helm (item 20 in the delivery box): its skin is no longer priced.
	snap.Delivery = map[int]int{20: 1}
	got, _ = PriceCandidates(testCatalog(), snap)
	if want := []int{30}; !slices.Equal(got, want) {
		t.Errorf("candidates with delivery = %v, want %v", got, want)
	}
}

func TestFetchPrices(t *testing.T) {
	api := &fakeAPI{prices: map[int]gw2.Price{
		20: {ID: 20, Buys: gw2.PriceSide{UnitPrice: 5, Quantity: 1}, Sells: gw2.PriceSide{UnitPrice: 9, Quantity: 2}},
	}}
	got, err := FetchPrices(context.Background(), api, []int{20, 30})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[20].BuyPrice != 5 || got[20].SellQuantity != 2 {
		t.Errorf("prices = %+v", got)
	}
}

func TestRefreshOrdersError(t *testing.T) {
	api := &fakeAPI{err: errors.New("invalid key")}
	if _, err := RefreshOrders(context.Background(), api, testCatalog(), time.Now()); err == nil {
		t.Fatal("expected error")
	}
}

// pick returns the entries of m for the requested ids, like a batched API lookup.
func pick[T any](m map[int]T, ids []int) []T {
	var out []T
	for _, id := range ids {
		if v, ok := m[id]; ok {
			out = append(out, v)
		}
	}
	return out
}
