package gw2

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New(srv.URL, "test-key")
	c.MinInterval = 0
	c.RetryBackoff = time.Millisecond
	return c
}

func TestAccountSkinsSendsKey(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("Authorization = %q", got)
		}
		if r.URL.Path != "/v2/account/skins" {
			t.Errorf("path = %q", r.URL.Path)
		}
		w.Write([]byte(`[1,2,3]`))
	})
	ids, err := c.AccountSkins(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 3 {
		t.Fatalf("ids = %v", ids)
	}
}

func TestFinishers(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/account/finishers":
			if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
				t.Errorf("Authorization = %q", got)
			}
			w.Write([]byte(`[{"id":24,"permanent":true},{"id":7,"permanent":false,"quantity":3}]`))
		case "/v2/finishers":
			if got := r.URL.Query().Get("ids"); got != "all" {
				t.Errorf("ids = %q", got)
			}
			w.Write([]byte(`[{"id":24,"name":"Twisted Watchwork Finisher","unlock_items":[44601]},{"id":1,"name":"Rabbit Finisher"}]`))
		default:
			http.NotFound(w, r)
		}
	})
	owned, err := c.AccountFinishers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(owned) != 2 || owned[0] != (AccountFinisher{ID: 24, Permanent: true}) || owned[1].Permanent {
		t.Errorf("account finishers = %+v", owned)
	}
	all, err := c.Finishers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all[0].Name != "Twisted Watchwork Finisher" || len(all[0].UnlockItems) != 1 || all[0].UnlockItems[0] != 44601 {
		t.Errorf("finishers = %+v", all)
	}
}

func TestAccountMinis(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/account/minis" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("request = %s, Authorization %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		w.Write([]byte(`[1,863]`))
	})
	owned, err := c.AccountMinis(context.Background())
	if err != nil || len(owned) != 2 || owned[1] != 863 {
		t.Errorf("account minis = %v, %v", owned, err)
	}
}

func TestAuthRequiresKey(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("request should not be sent without a key")
	})
	c.APIKey = ""
	if _, err := c.AccountSkins(context.Background()); err == nil {
		t.Fatal("expected error without API key")
	}
}

func TestCurrentBuysPaginates(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Page-Total", "2")
		switch r.URL.Query().Get("page") {
		case "0":
			w.Write([]byte(`[{"id":1,"item_id":10,"price":100,"quantity":1,"created":"2026-01-01T00:00:00Z"}]`))
		case "1":
			w.Write([]byte(`[{"id":2,"item_id":11,"price":200,"quantity":2,"created":"2026-01-02T00:00:00Z"}]`))
		default:
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"text":"page out of range"}`))
		}
	})
	orders, err := c.CurrentBuys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(orders) != 2 || orders[1].ItemID != 11 || orders[1].Quantity != 2 {
		t.Fatalf("orders = %+v", orders)
	}
}

func TestCurrentBuysEmpty(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Page-Total", "0")
		w.Write([]byte(`[]`))
	})
	orders, err := c.CurrentBuys(context.Background())
	if err != nil || len(orders) != 0 {
		t.Fatalf("orders = %v, err = %v", orders, err)
	}
}

func TestPricesBatchesAndSkipsInvalid(t *testing.T) {
	var calls int
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		ids := strings.Split(r.URL.Query().Get("ids"), ",")
		if len(ids) > MaxIDs {
			t.Errorf("batch of %d ids", len(ids))
		}
		switch ids[0] {
		case "1":
			// Partial content: only some ids valid.
			w.WriteHeader(http.StatusPartialContent)
			w.Write([]byte(`[{"id":1,"buys":{"quantity":5,"unit_price":10},"sells":{"quantity":3,"unit_price":20}}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"text":"all ids provided are invalid"}`))
		}
	})
	ids := make([]int, MaxIDs+5)
	for i := range ids {
		ids[i] = i + 1
	}
	prices, err := c.Prices(context.Background(), ids)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Errorf("calls = %d, want 2", calls)
	}
	if len(prices) != 1 || prices[0].Buys.UnitPrice != 10 || prices[0].Sells.UnitPrice != 20 {
		t.Fatalf("prices = %+v", prices)
	}
}

func TestErrorText(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"text":"requires scope tradingpost"}`))
	})
	_, err := c.CurrentBuys(context.Background())
	if err == nil || !strings.Contains(err.Error(), "requires scope tradingpost") {
		t.Fatalf("err = %v", err)
	}
}

func TestItemsDecodesSkins(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[
			{"id":1,"name":"Sword","type":"Weapon","rarity":"Rare","default_skin":5232,"details":{"type":"Sword"}},
			{"id":2,"name":"Unlock","type":"Consumable","rarity":"Exotic","details":{"type":"Transmutation","skins":[7,8]}},
			{"id":98084,"name":"Mini Black Tigris Cub","type":"MiniPet","rarity":"Rare","details":{"minipet_id":863}}
		]`))
	})
	items, err := c.Items(context.Background(), []int{1, 2, 98084})
	if err != nil {
		t.Fatal(err)
	}
	if items[0].DefaultSkin != 5232 || len(items[1].Details.Skins) != 2 || items[2].Details.MinipetID != 863 {
		t.Fatalf("items = %+v", items)
	}
}

func TestRetriesRateLimit(t *testing.T) {
	var calls int
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls < 3 {
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"text":"too many requests"}`))
			return
		}
		w.Write([]byte(`[1]`))
	})
	ids, err := c.CommerceItemIDs(context.Background())
	if err != nil || len(ids) != 1 || calls != 3 {
		t.Fatalf("ids = %v, err = %v, calls = %d", ids, err, calls)
	}
}

func TestRateLimitGivesUp(t *testing.T) {
	var calls int
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusTooManyRequests)
	})
	if _, err := c.CommerceItemIDs(context.Background()); err == nil {
		t.Fatal("expected error")
	}
	if calls != maxRetries+1 {
		t.Errorf("calls = %d, want %d", calls, maxRetries+1)
	}
}

func TestCurrentBuysEmptyOutOfRange(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"text":"page out of range. Use page values 0 - -1."}`))
	})
	orders, err := c.CurrentBuys(context.Background())
	if err != nil || len(orders) != 0 {
		t.Fatalf("orders = %v, err = %v", orders, err)
	}
}

func TestBatchedOther404IsError(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`not found`))
	})
	if _, err := c.Prices(context.Background(), []int{1, 2}); err == nil {
		t.Fatal("a 404 that isn't 'all ids invalid' should be an error")
	}
}

func TestCurrentBuysPageVanishes(t *testing.T) {
	// Orders closed while paging: page 1 is out of range by the time it's fetched.
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Page-Total", "2")
		if r.URL.Query().Get("page") == "0" {
			w.Write([]byte(`[{"id":1,"item_id":10,"price":100,"quantity":1,"created":"2026-01-01T00:00:00Z"}]`))
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"text":"page out of range. Use page values 0 - 0."}`))
	})
	orders, err := c.CurrentBuys(context.Background())
	if err != nil || len(orders) != 1 {
		t.Fatalf("orders = %v, err = %v", orders, err)
	}
}

func TestRequests(t *testing.T) {
	for n, want := range map[int]int{0: 0, 1: 1, MaxIDs: 1, MaxIDs + 1: 2} {
		if got := Requests(n); got != want {
			t.Errorf("Requests(%d) = %d, want %d", n, got, want)
		}
	}
}

func TestDelivery(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/commerce/delivery" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("request = %s %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		w.Write([]byte(`{"coins":1234,"items":[{"id":10,"count":2},{"id":11,"count":1}]}`))
	})
	d, err := c.Delivery(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 2 || d[0].ID != 10 || d[0].Count != 2 {
		t.Fatalf("delivery = %+v", d)
	}
}

func TestNonJSONErrorIsSummarised(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte("<html><body><p>Page not found</p><dd>203.0.113.7</dd></body></html>"))
	})
	_, err := c.AccountSkins(context.Background())
	if err == nil || err.Error() != "gw2 api: status 404: Not Found (non-JSON response)" {
		t.Fatalf("err = %v", err)
	}
}

func TestAchievementsAndSkins(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("%s sent the API key", r.URL.Path)
		}
		switch r.URL.Path {
		case "/v2/achievements/categories/76":
			w.Write([]byte(`{"id":76,"name":"Black Lion Collections","achievements":[1732,5066]}`))
		case "/v2/achievements":
			if got := r.URL.Query().Get("ids"); got != "1732,5066" {
				t.Errorf("achievement ids = %q", got)
			}
			w.Write([]byte(`[{"id":1732,"name":"Chaos Weapon Collection","bits":[{"type":"Skin","id":4672},{"type":"Skin","id":4673}]},
				{"id":5066,"name":"Skyscale Toy Training","bits":[{"type":"Item","id":12}]}]`))
		case "/v2/skins":
			w.Write([]byte(`[{"id":4672,"name":"Chaos Longbow","type":"Weapon","rarity":"Exotic","details":{"type":"LongBow"}}]`))
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	ids, err := c.AchievementCategory(ctx, 76)
	if err != nil || len(ids) != 2 {
		t.Fatalf("category = %v, %v", ids, err)
	}
	as, err := c.Achievements(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(as) != 2 || as[0].Name != "Chaos Weapon Collection" || len(as[0].Bits) != 2 || as[0].Bits[1] != (AchievementBit{Type: "Skin", ID: 4673}) {
		t.Fatalf("achievements = %+v", as)
	}
	skins, err := c.Skins(ctx, []int{4672})
	if err != nil {
		t.Fatal(err)
	}
	if len(skins) != 1 || skins[0].Type != "Weapon" || skins[0].Details.Type != "LongBow" {
		t.Fatalf("skins = %+v", skins)
	}
}

func TestWvW(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization") != ""
		if want := r.URL.Path == "/v2/account/wvw"; auth != want {
			t.Errorf("%s: key sent = %v, want %v", r.URL.Path, auth, want)
		}
		switch r.URL.Path {
		case "/v2/wvw/matches":
			if r.URL.Query().Get("ids") == "2-1,2-2,2-3,2-4,2-5,2-6,2-7,2-8,2-9" {
				w.Write([]byte(`[{"id":"2-1"}]`))
				return
			}
			w.WriteHeader(http.StatusPartialContent) // tiers that don't exist were asked for
			w.Write([]byte(`[{"id":"1-1","end_time":"2027-01-02T01:58:00Z","all_worlds":{"red":[11002,1017,1002]},"victory_points":{"red":1833},"scores":{"red":587704},"kills":{"red":42111},"deaths":{"red":26965}}]`))
		case "/v2/account/wvw":
			w.Write([]byte(`{"team":11002}`)) // a key without the wvw permission
		case "/v2/wvw/timers/lockout":
			w.Write([]byte(`{"na":"2027-01-05T07:59:00Z","eu":"2027-01-06T07:59:00Z"}`))
		case "/v2/wvw/guilds/na":
			w.Write([]byte(`{"001D8557-12B6-4F6C-93FB-452529808948":"11009"}`))
		case "/v2/wvw/guilds/eu":
			w.Write([]byte(`{"G":"12001"}`))
		case "/v2/wvw/timers/teamAssignment":
			w.Write([]byte(`{"na":"2027-01-09T02:00:00Z"}`))
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	})
	ctx := context.Background()
	m, err := c.WvWMatches(ctx, NA)
	if err != nil || len(m) != 1 || m[0].ID != "1-1" || m[0].AllWorlds["red"][0] != 11002 || m[0].VictoryPoints["red"] != 1833 || m[0].Scores["red"] != 587704 || m[0].Kills["red"] != 42111 || m[0].Deaths["red"] != 26965 || m[0].EndTime.Hour() != 1 {
		t.Errorf("matches = %+v, %v", m, err)
	}
	if a, err := c.AccountWvW(ctx); err != nil || a != (AccountWvW{Team: 11002}) {
		t.Errorf("account = %+v, %v", a, err)
	}
	if at, err := c.WvWTimer(ctx, NA, "lockout"); err != nil || at.Day() != 5 {
		t.Errorf("lockout = %v, %v", at, err)
	}
	if g, err := c.WvWGuilds(ctx, NA); err != nil || g["001D8557-12B6-4F6C-93FB-452529808948"] != "11009" {
		t.Errorf("guilds = %v, %v", g, err)
	}

	if m, err := c.WvWMatches(ctx, EU); err != nil || len(m) != 1 || m[0].ID != "2-1" {
		t.Errorf("EU matches = %+v, %v", m, err)
	}
	if at, err := c.WvWTimer(ctx, EU, "lockout"); err != nil || at.Day() != 6 {
		t.Errorf("EU lockout = %v, %v", at, err)
	}
	if g, err := c.WvWGuilds(ctx, EU); err != nil || g["G"] != "12001" {
		t.Errorf("EU guilds = %v, %v", g, err)
	}
	if _, err := c.WvWTimer(ctx, EU, "teamAssignment"); err == nil {
		t.Error("a timer without the region should be an error")
	}
}

func TestParseRegion(t *testing.T) {
	for in, want := range map[string]Region{"na": NA, "EU": EU, "": "", "asia": ""} {
		if got, err := ParseRegion(in); got != want || (err == nil) != (want != "") {
			t.Errorf("ParseRegion(%q) = %q, %v", in, got, err)
		}
	}
}
