package web

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bbck/gw2tools/internal/gw2"
	"github.com/bbck/gw2tools/internal/store"
	"github.com/bbck/gw2tools/internal/wardrobe"
)

type fakeAPI struct {
	skinCalls  int
	priced     map[int]int // price requests per item, including failed ones
	ownedSkins []int
	failPrice  int // fail price requests that include this item
	delivery   []gw2.DeliveryItem
	listings   map[int]gw2.Listing
	listingErr error
	chestCalls int
	failChest  bool

	matchCalls, guildCalls int
	accountErr             error
	account                gw2.AccountWvW
	guilds                 map[string]string
	relink                 time.Time
}

func (f *fakeAPI) ChestSets(context.Context) ([]string, error) {
	f.chestCalls++
	if f.failChest {
		return nil, errors.New("wiki down")
	}
	return []string{"Flame & Cape"}, nil
}

var fakePrices = map[int]gw2.Price{
	10: {ID: 10, Buys: gw2.PriceSide{UnitPrice: 150, Quantity: 4}, Sells: gw2.PriceSide{UnitPrice: 12345, Quantity: 1}},
	30: {ID: 30, Buys: gw2.PriceSide{UnitPrice: 99, Quantity: 1}, Sells: gw2.PriceSide{UnitPrice: 200, Quantity: 1}},
	60: {ID: 60, Buys: gw2.PriceSide{UnitPrice: 900, Quantity: 1}, Sells: gw2.PriceSide{UnitPrice: 2000, Quantity: 1}},
	20: {ID: 20, Buys: gw2.PriceSide{UnitPrice: 20, Quantity: 4}, Sells: gw2.PriceSide{UnitPrice: 30, Quantity: 1}},
	80: {ID: 80, Buys: gw2.PriceSide{UnitPrice: 5000, Quantity: 1}, Sells: gw2.PriceSide{UnitPrice: 10000, Quantity: 1}},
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

func (f *fakeAPI) AccountSkins(context.Context) ([]int, error) {
	f.skinCalls++
	return f.ownedSkins, nil
}

// Finisher 25 is unlocked; finisher 24 is not.
func (f *fakeAPI) AccountFinishers(context.Context) ([]gw2.AccountFinisher, error) {
	return []gw2.AccountFinisher{{ID: 25, Permanent: true}, {ID: 24}}, nil
}

func (f *fakeAPI) AccountMinis(context.Context) ([]int, error) { return []int{7}, nil }

func (f *fakeAPI) CurrentBuys(context.Context) ([]gw2.Transaction, error) {
	return []gw2.Transaction{
		{ID: 1, ItemID: 10, Price: 140, Quantity: 1}, // outbid on Flame Blade
		{ID: 4, ItemID: 10, Price: 147, Quantity: 1}, // a second, higher bid on it
		{ID: 5, ItemID: 10, Price: 147, Quantity: 1}, // and a third at the highest price
		{ID: 2, ItemID: 30, Price: 99, Quantity: 1},  // skin 3 already owned
		{ID: 3, ItemID: 60, Price: 900, Quantity: 1}, // top bid on the watchwork finisher
	}, nil
}

func (f *fakeAPI) Delivery(context.Context) ([]gw2.DeliveryItem, error) { return f.delivery, nil }

// Prices serves both refreshes: each tick asks for the items with orders, and the
// hourly prices refresh for the rest. With the seeded catalogue, that's only item 20.
func (f *fakeAPI) Prices(_ context.Context, ids []int) ([]gw2.Price, error) {
	for _, id := range ids {
		f.priced[id]++
	}
	if slices.Contains(ids, f.failPrice) {
		return nil, errors.New("api down")
	}
	return pick(fakePrices, ids), nil
}

// Listings only supplies tie depth. Without any, ties are unknown.
func (f *fakeAPI) Listings(_ context.Context, ids []int) ([]gw2.Listing, error) {
	if f.listingErr != nil {
		return nil, f.listingErr
	}
	return pick(f.listings, ids), nil
}

// WvWMatches has two tiers whose week ends 3 hours after the test clock starts.
func (f *fakeAPI) WvWMatches(_ context.Context, region gw2.Region) ([]gw2.WvWMatch, error) {
	f.matchCalls++
	match := func(id string, green, blue, red int) gw2.WvWMatch {
		return gw2.WvWMatch{
			ID: id, EndTime: time.Unix(1_800_000_000, 0).Add(3 * time.Hour),
			AllWorlds:     map[string][]int{"green": {1001, green}, "blue": {blue, 1002}, "red": {red}},
			VictoryPoints: map[string]int{"green": 300, "blue": 200, "red": 100},
			Scores:        map[string]int{"green": 1234567, "blue": 20, "red": 10},
			Kills:         map[string]int{"green": 42111, "blue": 5},
			Deaths:        map[string]int{"green": 26965, "blue": 10},
		}
	}
	if region == gw2.EU {
		return []gw2.WvWMatch{match("2-1", 12001, 12002, 12003)}, nil
	}
	return []gw2.WvWMatch{match("1-2", 11004, 11005, 11006), match("1-1", 11001, 11002, 11003)}, nil
}

func (f *fakeAPI) AccountWvW(context.Context) (gw2.AccountWvW, error) { return f.account, f.accountErr }

func (f *fakeAPI) WvWTimer(_ context.Context, _ gw2.Region, name string) (time.Time, error) {
	if name == "lockout" {
		return f.relink.Add(-4 * 24 * time.Hour), nil
	}
	return f.relink, nil
}

func (f *fakeAPI) WvWGuilds(context.Context, gw2.Region) (map[string]string, error) {
	f.guildCalls++
	return f.guilds, nil
}

// skins keys a catalogue's skins by their ids.
func skins(list ...wardrobe.Skin) map[wardrobe.Key]wardrobe.Skin {
	out := map[wardrobe.Key]wardrobe.Skin{}
	for _, sk := range list {
		out[sk.ID] = sk
	}
	return out
}

func openStore(t *testing.T, seed bool) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "web.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if seed {
		err := st.ReplaceCatalog(context.Background(), wardrobe.Catalog{
			Skins: skins(
				wardrobe.Skin{ID: wardrobe.SkinKey(1), Name: "Flame Blade", Section: "weapon", Type: "Sword", GWU: true},
				wardrobe.Skin{ID: wardrobe.SkinKey(2), Name: "Cheap Helm", Section: "armor", Type: "Helm", GWU: true},
				wardrobe.Skin{ID: wardrobe.SkinKey(3), Name: "Owned Cape", Section: "back", Type: "Back", GWU: true},
				wardrobe.Skin{ID: wardrobe.FinisherKey(24), Name: "Twisted Watchwork Finisher", Section: "finisher", GWU: true},
				wardrobe.Skin{ID: wardrobe.FinisherKey(25), Name: "Owned Finisher", Section: "finisher", GWU: true},
				wardrobe.Skin{ID: wardrobe.MiniKey(7), Name: "Owned Mini", Section: "mini", GWU: true},
			),
			Items: map[int]wardrobe.Item{
				10: {ID: 10, Name: "Carrion Flame Blade", Skins: []wardrobe.Key{wardrobe.SkinKey(1)}},
				20: {ID: 20, Name: "Cheap <Helm>", Skins: []wardrobe.Key{wardrobe.SkinKey(2)}},
				30: {ID: 30, Name: "Owned Cape Item", Skins: []wardrobe.Key{wardrobe.SkinKey(3)}},
				60: {ID: 60, Name: "Permanent Twisted Watchwork Finisher", Skins: []wardrobe.Key{wardrobe.FinisherKey(24)}},
				50: {ID: 50, Name: "Permanent Owned Finisher", Skins: []wardrobe.Key{wardrobe.FinisherKey(25)}},
				70: {ID: 70, Name: "Owned Mini", Skins: []wardrobe.Key{wardrobe.MiniKey(7)}},
			},
			Sets: []wardrobe.Set{{ID: 500, Name: "Flame & Cape", Skins: []int{1, 3}}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return st
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTestServer(t *testing.T, st *store.Store) (*Server, *fakeAPI, *clock) {
	t.Helper()
	api := &fakeAPI{
		ownedSkins: []int{3}, priced: map[int]int{},
		account: gw2.AccountWvW{Team: 11004, Guild: "G1"},
		guilds:  map[string]string{"G1": "11004", "G2": "11001"},
		relink:  time.Unix(1_800_000_000, 0).Add(7*24*time.Hour + 3*time.Hour),
	}
	srv, err := New(st, api, api, slog.New(slog.DiscardHandler), Intervals{}, gw2.NA)
	if err != nil {
		t.Fatal(err)
	}
	clk := &clock{t: time.Unix(1_800_000_000, 0)}
	srv.now = clk.now
	return srv, api, clk
}

func get(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code, rec.Body.String()
}

func TestWardrobePage(t *testing.T) {
	srv, _, _ := newTestServer(t, openStore(t, true))
	if err := srv.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	code, body := get(t, srv.Handler(), "/wardrobe")
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	for _, want := range []string{
		"Flame Blade",
		"Cheap &lt;Helm&gt;", // names are escaped
		`<span class="badge outbid">Outbid</span>`,
		`<span class="g">1</span><span class="s">23</span><span class="c">45</span>`, // 12345 copper
		"Owned Cape Item", // redundant order
		"Tradeable Guaranteed Wardrobe Unlocks: <strong>3</strong> / 6", // owned cape, finisher and mini
		`data-copy="Permanent Twisted Watchwork Finisher"`,              // finisher order is tracked
		`<span class="badge none">No order</span>`,                      // the helm has no order
		`data-copy="Carrion Flame Blade"`,                               // copy button holds the item name
		`data-copy="Cheap &lt;Helm&gt;"`,                                // escaped in the attribute too
		`<meta http-equiv="refresh" content="60">`,
		`<title>Wardrobe Unlocks · gw2tools</title>`,
		`<a href="/wardrobe" class="active">Wardrobe Unlocks</a>`,
		"next in 1h 0m",
		`<span class="detail">+1 lower bid</span> <span class="detail">+1 at the same price</span>`, // the blade's other orders
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	// Only the blade's highest bid (147c) is shown, not the 140c one.
	if strings.Contains(body, `<span class="c">40</span>`) || !strings.Contains(body, `<span class="c">47</span>`) {
		t.Error("only the highest bid on a skin should be shown")
	}
	// Cheapest first: the helm (20c) ranks above the blade (150c).
	if strings.Index(body, "Cheap &lt;Helm&gt;") > strings.Index(body, "Carrion Flame Blade") {
		t.Error("cheapest skin should be listed first")
	}
	if strings.Contains(body, "No skin catalogue") || strings.Contains(body, "failed") {
		t.Error("unexpected banner")
	}
}

// Ties go from the order book to the page. When the order book can't be fetched, the
// rest of the refresh is saved, ties become unknown, and the page reports the error
// until a refresh succeeds.
func TestTiesAndListingsFailure(t *testing.T) {
	const tied, banner = `<span class="badge tied">Tied</span>`, "Last orders refresh failed: "
	ctx := context.Background()
	srv, api, clk := newTestServer(t, openStore(t, true))
	// Someone else is also bidding 900c on the watchwork finisher.
	api.listings = map[int]gw2.Listing{60: {ID: 60, Buys: []gw2.ListingEntry{{UnitPrice: 900, Quantity: 2}}}}
	if err := srv.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if _, body := get(t, srv.Handler(), "/wardrobe"); !strings.Contains(body, tied) || strings.Contains(body, banner) {
		t.Error("page should show the tie and no error")
	}

	clk.t = clk.t.Add(time.Minute)
	api.listingErr = errors.New("listings down")
	api.ownedSkins = []int{2, 3}
	api.delivery = []gw2.DeliveryItem{{ID: 10, Count: 1}}
	if err := srv.Tick(ctx); !errors.Is(err, api.listingErr) {
		t.Errorf("tick error = %v, want the listings error", err)
	}
	snap, err := srv.store.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.OrdersAt.Equal(clk.t) || !snap.Owned[wardrobe.SkinKey(2)] || snap.Delivery[10] != 1 {
		t.Errorf("the rest of the refresh was not saved: %+v", snap)
	}
	if p := snap.Prices[60]; p.BuyPrice != 900 || p.TopBuyQuantity != 0 {
		t.Errorf("price 60 = %+v, want 900 with an unknown tie depth", p)
	}
	_, body := get(t, srv.Handler(), "/wardrobe")
	if strings.Contains(body, tied) {
		t.Error("the old tie should not be shown")
	}
	if !strings.Contains(body, banner) || !strings.Contains(body, "everything else was updated") || !strings.Contains(body, "listings down") {
		t.Error("page should say only the tie check failed")
	}

	clk.t = clk.t.Add(time.Minute)
	api.listingErr = nil
	if err := srv.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if _, body := get(t, srv.Handler(), "/wardrobe"); !strings.Contains(body, tied) || strings.Contains(body, banner) {
		t.Error("the next good refresh should show the tie and clear the error")
	}
}

func TestWardrobeLimit(t *testing.T) {
	srv, _, _ := newTestServer(t, openStore(t, true))
	if err := srv.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, body := get(t, srv.Handler(), "/wardrobe?n=1")
	if !strings.Contains(body, "Cheapest 1 missing") {
		t.Error("limit not applied to heading")
	}
	// Flame Blade drops out of the cheapest list but its order shows under others.
	others := body[strings.Index(body, "Other orders on missing unlocks"):]
	// The blade's cheapest item has a 150c top bid, the finisher's 900c.
	if !strings.Contains(others, `total <span class="coins"><span class="s">10</span><span class="c">50</span></span>`) {
		t.Error("other orders heading should show its total")
	}
	if !strings.Contains(others, "Carrion Flame Blade") {
		t.Error("outbid order outside the limit should be listed under other orders")
	}
	// One row per skin: the blade's highest bid, noting the others.
	if n := strings.Count(others, `data-copy="Carrion Flame Blade"`); n != 1 {
		t.Errorf("blade listed %d times under other orders, want 1", n)
	}
	if !strings.Contains(others, "+1 lower bid") || strings.Contains(others, `<span class="c">40</span>`) {
		t.Error("other orders should show the highest bid and count the rest")
	}
}

func TestTickSchedulesPricesHourly(t *testing.T) {
	ctx := context.Background()
	srv, api, clk := newTestServer(t, openStore(t, true))

	if err := srv.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if api.skinCalls != 1 {
		t.Fatalf("first tick: skins %d, want 1", api.skinCalls)
	}
	// The order items are priced once, by the orders refresh and not again in bulk.
	// Items for owned unlocks (50 and 70) are not priced.
	if want := map[int]int{10: 1, 20: 1, 30: 1, 60: 1}; !maps.Equal(api.priced, want) {
		t.Fatalf("first tick: priced %v, want %v", api.priced, want)
	}

	for i := 0; i < 59; i++ {
		clk.t = clk.t.Add(time.Minute)
		if err := srv.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if api.skinCalls != 60 || api.priced[20] != 1 {
		t.Fatalf("after 59m: skins %d prices %d, want 60 and 1", api.skinCalls, api.priced[20])
	}

	// A restart keeps the prices schedule because it is stored.
	srv2, api2, clk2 := newTestServer(t, srv.store)
	clk2.t = clk.t
	if err := srv2.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if api2.priced[20] != 0 {
		t.Error("restart triggered an early prices refresh")
	}

	clk.t = clk.t.Add(time.Minute)
	if err := srv.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if api.priced[20] != 2 {
		t.Errorf("after 60m: prices %d, want 2", api.priced[20])
	}
}

func TestNewSkinUnlockStopsPricing(t *testing.T) {
	ctx := context.Background()
	srv, api, clk := newTestServer(t, openStore(t, true))
	if err := srv.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	api.ownedSkins = []int{2, 3}
	clk.t = clk.t.Add(time.Hour)
	if err := srv.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if api.priced[20] != 1 {
		t.Errorf("item 20 priced %d times, want only before unlocking skin 2", api.priced[20])
	}
	// Unlocks are kept even if a later response omits them.
	api.ownedSkins = nil
	clk.t = clk.t.Add(time.Minute)
	if err := srv.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	snap, _ := srv.store.LoadSnapshot(ctx)
	if !snap.Owned[wardrobe.SkinKey(2)] || !snap.Owned[wardrobe.SkinKey(3)] || !snap.Owned[wardrobe.MiniKey(7)] {
		t.Errorf("owned = %v", snap.Owned)
	}
}

func TestIntervalsHaveMinimums(t *testing.T) {
	srv, _, _ := newTestServer(t, openStore(t, false))
	if iv := srv.Intervals(); iv.Orders != time.Minute || iv.Prices != time.Hour {
		t.Errorf("intervals = %+v", iv)
	}
	srv, err := New(srv.store, &fakeAPI{}, &fakeAPI{}, srv.log, Intervals{Orders: 5 * time.Minute, Prices: 2 * time.Hour}, gw2.NA)
	if err != nil {
		t.Fatal(err)
	}
	if iv := srv.Intervals(); iv.Orders != 5*time.Minute || iv.Prices != 2*time.Hour {
		t.Errorf("intervals = %+v", iv)
	}
}

func TestUnseededPage(t *testing.T) {
	srv, api, _ := newTestServer(t, openStore(t, false))
	if err := srv.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if api.skinCalls != 0 {
		t.Error("refresh should not call the API before seeding")
	}
	code, body := get(t, srv.Handler(), "/wardrobe")
	if code != http.StatusOK || !strings.Contains(body, "No skin catalogue") {
		t.Fatalf("status %d, body missing seed banner", code)
	}
}

func TestStaticAndHealth(t *testing.T) {
	srv, _, _ := newTestServer(t, openStore(t, false))
	h := srv.Handler()
	for _, path := range []string{"/static/style.css", "/static/app.js", "/healthz"} {
		if code, _ := get(t, h, path); code != http.StatusOK {
			t.Errorf("%s status = %d", path, code)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/wardrobe" {
		t.Errorf("/ = %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestCoins(t *testing.T) {
	cases := map[int]string{
		0:     `<span class="coins none">—</span>`,
		5:     `<span class="coins"><span class="c">5</span></span>`,
		105:   `<span class="coins"><span class="s">1</span><span class="c">5</span></span>`,
		10005: `<span class="coins"><span class="g">1</span><span class="s">0</span><span class="c">5</span></span>`,
	}
	for in, want := range cases {
		if got := string(coins(in)); got != want {
			t.Errorf("coins(%d) = %s, want %s", in, got, want)
		}
	}
}

func TestFailedPricesNotRetriedEarly(t *testing.T) {
	ctx := context.Background()
	srv, api, clk := newTestServer(t, openStore(t, true))
	api.failPrice = 20
	if err := srv.Tick(ctx); err == nil {
		t.Fatal("expected prices error")
	}
	if api.priced[20] != 1 {
		t.Fatalf("price calls = %d", api.priced[20])
	}

	// Restarting 30 minutes later must not retry the failed run.
	srv2, api2, clk2 := newTestServer(t, srv.store)
	api2.failPrice = 20
	clk2.t = clk.t.Add(30 * time.Minute)
	srv2.Tick(ctx)
	if api2.priced[20] != 0 {
		t.Fatal("restart retried a failed prices refresh early")
	}

	// The page shows the real next attempt and the error.
	_, body := get(t, srv2.Handler(), "/wardrobe")
	if !strings.Contains(body, "next in 30m") {
		t.Error("countdown should count from the failed attempt")
	}
	if !strings.Contains(body, "Last prices refresh failed") {
		t.Error("missing prices error banner")
	}

	clk2.t = clk.t.Add(time.Hour)
	api2.failPrice = 0
	if err := srv2.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if api2.priced[20] != 1 {
		t.Errorf("price calls after an hour = %d, want 1", api2.priced[20])
	}
	if _, body := get(t, srv2.Handler(), "/wardrobe"); strings.Contains(body, "Last prices refresh failed") {
		t.Error("a good prices run should clear the error banner")
	}
}

// A run that succeeds clears its error even when shutdown cancels the context just
// after it saved; a run that fails because of shutdown leaves the old error alone.
func TestRunClearsErrorDespiteShutdown(t *testing.T) {
	srv, _, _ := newTestServer(t, openStore(t, true))
	bg := context.Background()
	if err := srv.store.SetError(bg, store.JobPrices, "old failure"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(bg)
	err := srv.run(ctx, store.JobPrices, false, func(time.Time) error {
		cancel() // shutdown begins after the save
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := srv.store.Errors(bg); e.Prices != "" {
		t.Errorf("prices error = %q, want it cleared", e.Prices)
	}

	if err := srv.store.SetError(bg, store.JobChest, "old failure"); err != nil {
		t.Fatal(err)
	}
	srv.run(ctx, store.JobChest, false, func(time.Time) error { return ctx.Err() })
	if e, _ := srv.store.Errors(bg); e.Chest != "old failure" {
		t.Errorf("chest error = %q, want the old one kept", e.Chest)
	}
}

func TestLimitSelectIncludesCurrent(t *testing.T) {
	srv, _, _ := newTestServer(t, openStore(t, true))
	_, body := get(t, srv.Handler(), "/wardrobe?n=30")
	if !strings.Contains(body, `<option value="30" selected>30</option>`) {
		t.Error("select should show the current limit")
	}
	if strings.Index(body, `value="25"`) > strings.Index(body, `value="30"`) || strings.Index(body, `value="30"`) > strings.Index(body, `value="50"`) {
		t.Error("options should stay sorted")
	}
	_, body = get(t, srv.Handler(), "/wardrobe")
	if !strings.Contains(body, `<option value="25" selected>25</option>`) || strings.Count(body, "<option") != 4 {
		t.Error("default limit options wrong")
	}
}

func TestDeliveryBoxSection(t *testing.T) {
	ctx := context.Background()
	srv, api, _ := newTestServer(t, openStore(t, true))
	api.delivery = []gw2.DeliveryItem{{ID: 20, Count: 1}} // bought the cheap helm
	if err := srv.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	// The bought helm is not priced.
	if api.priced[20] != 0 {
		t.Errorf("bought helm priced %d times, want 0", api.priced[20])
	}
	_, body := get(t, srv.Handler(), "/wardrobe")
	box := strings.Index(body, "<h2>Delivery box</h2>")
	cheapest := strings.Index(body, "Cheapest 25 missing")
	if box < 0 || box > cheapest {
		t.Fatal("delivery section should appear above the cheapest list")
	}
	if !strings.Contains(body[box:cheapest], "Cheap &lt;Helm&gt;") {
		t.Error("delivery section should list the helm")
	}
	if strings.Contains(body[cheapest:], "Cheap &lt;Helm&gt;") {
		t.Error("a bought skin should not be in the cheapest list")
	}
}

func TestSetsPage(t *testing.T) {
	ctx := context.Background()
	srv, _, _ := newTestServer(t, openStore(t, true))
	if err := srv.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	code, body := get(t, srv.Handler(), "/black-lion")
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	for _, want := range []string{
		`<a href="/black-lion" class="active">`,
		`<details class="set" id="set-500">`,
		"Flame &amp; Cape",
		"1/2",                 // the cape is owned
		"Carrion Flame Blade", // the missing skin's item, with its copy button
		`data-copy="Carrion Flame Blade"`,
		`badge outbid`, // the fake's 140c order is under the 150c top bid
		"3 orders",     // every bid on the blade counts
		"+1 lower bid",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
}

func TestSetsPageNeedsSeed(t *testing.T) {
	srv, _, _ := newTestServer(t, openStore(t, false))
	_, body := get(t, srv.Handler(), "/black-lion")
	if !strings.Contains(body, "No skin catalogue yet") {
		t.Error("unseeded page should ask for a seed")
	}

	// A catalogue seeded before sets existed asks for a re-seed.
	st := openStore(t, false)
	if err := st.ReplaceCatalog(context.Background(), wardrobe.Catalog{Skins: skins(wardrobe.Skin{ID: wardrobe.SkinKey(1), Name: "x", Section: "weapon"})}); err != nil {
		t.Fatal(err)
	}
	srv, _, _ = newTestServer(t, st)
	if _, body := get(t, srv.Handler(), "/black-lion"); !strings.Contains(body, "No Black Lion weapon sets") {
		t.Error("a catalogue without sets should ask for a re-seed")
	}
}

func TestSetsPageWarnsAboutUnpricedSkins(t *testing.T) {
	st := openStore(t, false)
	err := st.ReplaceCatalog(context.Background(), wardrobe.Catalog{
		Skins: skins(
			wardrobe.Skin{ID: wardrobe.SkinKey(1), Name: "Priced Sword", Section: "weapon"},
			wardrobe.Skin{ID: wardrobe.SkinKey(2), Name: "New Axe", Section: "weapon"},
		),
		Items: map[int]wardrobe.Item{
			20: {ID: 20, Name: "Priced Sword Skin", Skins: []wardrobe.Key{wardrobe.SkinKey(1)}}, // in fakePrices
			40: {ID: 40, Name: "New Axe Skin", Skins: []wardrobe.Key{wardrobe.SkinKey(2)}},      // not priced
		},
		Sets: []wardrobe.Set{{ID: 1, Name: "Half Priced", Skins: []int{1, 2}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv, _, _ := newTestServer(t, st)
	if err := srv.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, body := get(t, srv.Handler(), "/black-lion")
	if !strings.Contains(body, `title="1 missing skin has no price yet, so the total is too low">⚠</span>`) {
		t.Error("a set with an unpriced skin should show the warning icon")
	}
	if !strings.Contains(body, `data-copy="New Axe Skin"`) {
		t.Error("an unpriced skin should still name its item")
	}
}

func TestChestCheckedDailyAfterMidnightUTC(t *testing.T) {
	ctx := context.Background()
	srv, api, clk := newTestServer(t, openStore(t, true))
	// The first check runs straight away (it has never run).
	api.failChest = true
	if err := srv.Tick(ctx); err == nil {
		t.Fatal("expected chest error")
	}
	if api.chestCalls != 1 {
		t.Fatalf("chest calls = %d, want 1", api.chestCalls)
	}
	_, body := get(t, srv.Handler(), "/black-lion")
	if !strings.Contains(body, "Last Black Lion Chest check failed: wiki down") {
		t.Error("missing chest error banner")
	}

	// Not again that day, even after a failure and a restart.
	midnight := lastMidnightUTC(clk.t).Add(24 * time.Hour)
	srv2, api2, clk2 := newTestServer(t, srv.store)
	for _, at := range []time.Time{clk.t.Add(time.Minute), clk.t.Add(time.Hour), midnight.Add(-time.Minute)} {
		clk2.t = at
		srv2.Tick(ctx)
	}
	if api2.chestCalls != 0 {
		t.Fatalf("chest calls before midnight UTC = %d, want 0", api2.chestCalls)
	}
	// The first tick after midnight UTC checks, once.
	for _, at := range []time.Time{midnight.Add(30 * time.Second), midnight.Add(2 * time.Minute), midnight.Add(23 * time.Hour)} {
		clk2.t = at
		if err := srv2.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if api2.chestCalls != 1 {
		t.Fatalf("chest calls the next day = %d, want 1", api2.chestCalls)
	}

	_, body = get(t, srv2.Handler(), "/black-lion")
	if !strings.Contains(body, `<span class="name">Flame &amp; Cape <img class="chest" src="/static/black-lion-chest.png"`) {
		t.Error("the chest set should have the chest icon")
	}
	if strings.Contains(body, "check failed") {
		t.Error("a good check should clear the error")
	}
}

func TestLastMidnightUTC(t *testing.T) {
	pst := time.FixedZone("PST", -8*3600)
	at := time.Date(2026, 11, 5, 19, 30, 0, 0, pst) // 03:30 UTC on the 6th
	if got, want := lastMidnightUTC(at), time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("lastMidnightUTC = %v, want %v", got, want)
	}
}

func TestTicketsPage(t *testing.T) {
	st := openStore(t, false)
	err := st.ReplaceCatalog(context.Background(), wardrobe.Catalog{
		Skins: skins(
			wardrobe.Skin{ID: wardrobe.MiniKey(7), Name: "Owned Mini", Section: "mini"}, // the fake API's unlocked mini
			wardrobe.Skin{ID: wardrobe.MiniKey(8), Name: "Mini Ticket", Section: "mini"},
			wardrobe.Skin{ID: wardrobe.MiniKey(9), Name: "Mini <Bound>", Section: "mini"},
		),
		Items: map[int]wardrobe.Item{
			70: {ID: 70, Name: "Owned Mini", Skins: []wardrobe.Key{wardrobe.MiniKey(7)}}, // no price
			80: {ID: 80, Name: "Mini Ticket", Skins: []wardrobe.Key{wardrobe.MiniKey(8)}},
		},
		Tickets: []wardrobe.TicketMini{{Mini: 7, Item: 70, Cost: 1}, {Mini: 8, Item: 80, Cost: 2}, {Mini: 9, Cost: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv, api, clk := newTestServer(t, st)
	if err := srv.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if api.priced[70] != 1 || api.priced[80] != 1 {
		t.Errorf("priced = %v, want both tradeable ticket minis, owned or not", api.priced)
	}
	code, body := get(t, srv.Handler(), "/tickets?n=10")
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	for _, want := range []string{
		`<title>Mini Claim Tickets · gw2tools</title>`,
		`<a href="/tickets" class="active">Mini Claim Tickets</a>`,
		`<form method="get" action="/tickets">`,
		`<option value="10" selected>10</option>`,
		"Ticket minis unlocked: <strong>1</strong> / 3",
		"Best 10 minis to sell",
		`data-copy="Mini Ticket"`,
		`<span class="type">not unlocked</span>`,
		// 10000c listed is 8500c after fees, for 2 tickets.
		`<strong><span class="coins"><span class="s">42</span><span class="c">50</span></span></strong>`,
		"1 tradeable mini has no sell listing price yet",
		"3 tickets for all 2",
		"Mini &lt;Bound&gt;",
		"Not on the trading post",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	// Fewest tickets first among the missing minis.
	missing := body[strings.Index(body, "Minis you don't have"):]
	if strings.Index(missing, "Mini &lt;Bound&gt;") > strings.Index(missing, "Mini Ticket") {
		t.Error("the 1-ticket mini should be listed before the 2-ticket one")
	}
	if strings.Contains(body, "No claim ticket minis") || strings.Contains(body, "failed") {
		t.Error("unexpected banner")
	}

	// Bought (in the delivery box), the mini to sell is labelled so, not "not unlocked".
	clk.t = clk.t.Add(time.Minute)
	api.delivery = []gw2.DeliveryItem{{ID: 80, Count: 1}}
	if err := srv.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, body = get(t, srv.Handler(), "/tickets")
	if !strings.Contains(body, `data-copy="Mini Ticket" title="Copy name for trading post search">⧉</button> <span class="type">bought</span>`) || strings.Contains(body, "not unlocked") {
		t.Error("a bought mini should be labelled bought in the list to sell")
	}

	// A catalogue seeded before ticket minis existed asks for a re-seed.
	srv, _, _ = newTestServer(t, openStore(t, true))
	if _, body := get(t, srv.Handler(), "/tickets"); !strings.Contains(body, "No claim ticket minis in the catalogue") {
		t.Error("a catalogue without ticket minis should ask for a re-seed")
	}
}

func TestWvWPage(t *testing.T) {
	ctx := context.Background()
	srv, api, clk := newTestServer(t, openStore(t, false)) // needs no catalogue
	page := func(wants ...string) string {
		t.Helper()
		code, body := get(t, srv.Handler(), "/wvw")
		if code != http.StatusOK || !strings.Contains(body, "</html>") {
			t.Fatalf("status %d, or the page is cut short", code)
		}
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("page missing %q", want)
			}
		}
		return body
	}
	tick := func() {
		t.Helper()
		if err := srv.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	page("No matchups yet.") // before the first refresh

	tick()
	body := page(
		`<a href="/wvw" class="active">WvW Matchups</a>`,
		"<strong>Yohlon Haven</strong>", // the account's team
		"Tier 2, place 1",
		"▲ Up to tier 1", "▼ Down to tier 2",
		"1,234,567",
		`title="42,111 kills, 26,965 deaths">1.56<`, ">0.50<",
		`0 deaths"><span class="none">—</span>`,
		"in 7 days 3h", "in 3h 0m",
		"Not out yet", "Typically 3 days before next relink",
	)
	if strings.Index(body, "Moogooloo") > strings.LastIndex(body, "Yohlon Haven") {
		t.Error("tier 1 should come first")
	}

	// The new teams come out.
	clk.t = clk.t.Add(time.Hour)
	api.guilds = map[string]string{"G1": "11003", "G2": "11002"}
	tick()
	page("<strong>Domain of Torment</strong>", "Changing from Yohlon Haven")

	// If the account can't be read, the matchups and the last known team stay.
	clk.t = clk.t.Add(5 * time.Minute)
	api.accountErr = errors.New("account down")
	if err := srv.Tick(ctx); !errors.Is(err, api.accountErr) {
		t.Errorf("tick error = %v", err)
	}
	page("Last matchups refresh failed", "account down", "<strong>Yohlon Haven</strong>", "just now")
}

func TestWvWPageInTheLastWeek(t *testing.T) {
	srv, api, clk := newTestServer(t, openStore(t, false))
	api.relink = clk.t.Add(3*time.Hour + 2*time.Minute)
	api.account.Guild = ""
	if err := srv.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, body := get(t, srv.Handler(), "/wvw")
	if !strings.Contains(body, "Teams relink at this reset") || strings.Contains(body, "Up to tier") {
		t.Error("nobody moves up or down at a relink")
	}
	if !strings.Contains(body, "No WvW guild found") {
		t.Error("page should say the guild is missing")
	}
}

// Restarting with another region drops the old one's matchups and fetches at once.
func TestWvWRegionChange(t *testing.T) {
	ctx := context.Background()
	st := openStore(t, false)
	srv, api, clk := newTestServer(t, st)
	if err := srv.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	restart := func(region gw2.Region) {
		t.Helper()
		var err error
		if srv, err = New(st, api, api, srv.log, Intervals{}, region); err != nil {
			t.Fatal(err)
		}
		srv.now = clk.now
	}
	restart(gw2.NA)
	if _, body := get(t, srv.Handler(), "/wvw"); !strings.Contains(body, "North America<") || !strings.Contains(body, "Moogooloo") {
		t.Error("restarting with the same region should keep its matchups")
	}
	restart(gw2.EU)
	if _, body := get(t, srv.Handler(), "/wvw"); !strings.Contains(body, "No matchups yet.") {
		t.Error("the old region's matchups should be gone")
	}
	if err := srv.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if api.matchCalls != 2 || api.guildCalls != 2 {
		t.Errorf("matches fetched %d times and guilds %d, want 2 each", api.matchCalls, api.guildCalls)
	}
	_, body := get(t, srv.Handler(), "/wvw")
	for _, want := range []string{"Europe<", "Skrittsburgh", "Not in a European matchup"} { // the account is in NA
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(body, "Moogooloo") {
		t.Error("page still shows a North American team")
	}
}

func TestWvWSchedule(t *testing.T) {
	ctx := context.Background()
	srv, api, clk := newTestServer(t, openStore(t, false))
	api.relink = clk.t.Add(90 * time.Minute)
	counts := func(minutes, matches, guilds int) {
		t.Helper()
		for range minutes {
			clk.t = clk.t.Add(time.Minute)
			if err := srv.Tick(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if api.matchCalls != matches || api.guildCalls != guilds {
			t.Errorf("matches fetched %d times and guilds %d, want %d and %d", api.matchCalls, api.guildCalls, matches, guilds)
		}
	}
	counts(1, 1, 1)
	counts(4, 1, 1)
	counts(1, 2, 1)
	counts(55, 13, 2)
	counts(28, 18, 2) // 89 minutes in
	counts(1, 18, 3)  // the relink is checked at once
	counts(10, 20, 3) // and only once, though the API still has the old date
}
