// Package store persists gw2tools data in SQLite.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/bbck/gw2tools/internal/gw2"
	"github.com/bbck/gw2tools/internal/wardrobe"
	"github.com/bbck/gw2tools/internal/wvw"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

const (
	metaSeededAt   = "seeded_at"
	metaOrdersAt   = "orders_refreshed_at"
	metaPricesAt   = "prices_refreshed_at"
	metaChestSets  = "chest_sets"   // JSON list of set names
	metaWvWWeek    = "wvw_week"     // JSON wvw.Week
	metaWvWSeason  = "wvw_season"   // JSON wvw.Season
	metaWvWBase    = "wvw_baseline" // JSON wvw.Baseline
	metaWvWRegion  = "wvw_region"   // the region the WvW data is for; NA if missing
	upsertMetaSQL  = "INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value"
	upsertPriceSQL = `INSERT INTO prices
		(item_id, buy_price, buy_quantity, sell_price, sell_quantity, top_buy_quantity, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (item_id) DO UPDATE SET
			buy_price = excluded.buy_price, buy_quantity = excluded.buy_quantity,
			sell_price = excluded.sell_price, sell_quantity = excluded.sell_quantity,
			top_buy_quantity = excluded.top_buy_quantity, updated_at = excluded.updated_at`
)

type Store struct {
	db *sql.DB
}

// dsn is the connection string for the database at path.
func dsn(path string) string {
	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	// Temp tables and sorts stay in memory; the scratch image has no /tmp.
	q.Add("_pragma", "temp_store(MEMORY)")
	return "file:" + path + "?" + q.Encode()
}

// Open opens (creating if needed) the database at path and applies migrations.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, err
	}
	// One connection keeps SQLite writes simple; the workload is tiny.
	db.SetMaxOpenConns(1)
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// migrate applies migrations/NNN_*.sql in order, tracking progress in user_version.
func migrate(db *sql.DB) error { return migrateTo(db, -1) }

// migrateTo applies migrations up to number last (all of them if last < 0).
func migrateTo(db *sql.DB, last int) error {
	names, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	slices.Sort(names)
	if last >= 0 {
		names = names[:min(last, len(names))]
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	for i, name := range names {
		n := i + 1
		if n <= version {
			continue
		}
		body, err := migrationFS.ReadFile(name)
		if err != nil {
			return err
		}
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s: %w", name, err)
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", n)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Close() error { return s.db.Close() }

// ReplaceCatalog swaps the seeded catalogue (skins, finishers, minis, items, weapon
// sets and claim ticket minis) for a new one.
func (s *Store) ReplaceCatalog(ctx context.Context, c wardrobe.Catalog) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, q := range []string{"DELETE FROM ticket_minis", "DELETE FROM weapon_set_skins", "DELETE FROM weapon_sets", "DELETE FROM item_skins", "DELETE FROM items", "DELETE FROM skins"} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		skinStmt, err := tx.PrepareContext(ctx, "INSERT INTO skins (kind, id, name, section, type, rarity, gwu) VALUES (?, ?, ?, ?, ?, ?, ?)")
		if err != nil {
			return err
		}
		for _, sk := range c.Skins {
			if _, err := skinStmt.ExecContext(ctx, string(sk.ID.Kind), sk.ID.ID, sk.Name, sk.Section, sk.Type, sk.Rarity, sk.GWU); err != nil {
				return err
			}
		}
		itemStmt, err := tx.PrepareContext(ctx, "INSERT INTO items (id, name, rarity) VALUES (?, ?, ?)")
		if err != nil {
			return err
		}
		linkStmt, err := tx.PrepareContext(ctx, "INSERT INTO item_skins (item_id, kind, skin_id) VALUES (?, ?, ?)")
		if err != nil {
			return err
		}
		for _, it := range c.Items {
			if _, err := itemStmt.ExecContext(ctx, it.ID, it.Name, it.Rarity); err != nil {
				return err
			}
			for _, sk := range it.Skins {
				if _, err := linkStmt.ExecContext(ctx, it.ID, string(sk.Kind), sk.ID); err != nil {
					return fmt.Errorf("linking item %d to %s %d: %w", it.ID, sk.Kind, sk.ID, err)
				}
			}
		}
		setStmt, err := tx.PrepareContext(ctx, "INSERT INTO weapon_sets (id, name) VALUES (?, ?)")
		if err != nil {
			return err
		}
		setSkinStmt, err := tx.PrepareContext(ctx, "INSERT INTO weapon_set_skins (set_id, skin_id) VALUES (?, ?)")
		if err != nil {
			return err
		}
		for _, set := range c.Sets {
			if _, err := setStmt.ExecContext(ctx, set.ID, set.Name); err != nil {
				return err
			}
			for _, sk := range set.Skins {
				if _, err := setSkinStmt.ExecContext(ctx, set.ID, sk); err != nil {
					return fmt.Errorf("adding skin %d to set %q: %w", sk, set.Name, err)
				}
			}
		}
		ticketStmt, err := tx.PrepareContext(ctx, "INSERT INTO ticket_minis (mini_id, item_id, cost) VALUES (?, ?, ?)")
		if err != nil {
			return err
		}
		for _, tm := range c.Tickets {
			item := sql.NullInt64{Int64: int64(tm.Item), Valid: tm.Item != 0}
			if _, err := ticketStmt.ExecContext(ctx, tm.Mini, item, tm.Cost); err != nil {
				return fmt.Errorf("adding ticket mini %d: %w", tm.Mini, err)
			}
		}
		return setMetaTime(ctx, tx, metaSeededAt, time.Now())
	})
}

// WeaponSetCount is the number of stored Black Lion weapon sets.
func (s *Store) WeaponSetCount(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM weapon_sets").Scan(&n)
	return n, err
}

// LoadCatalog reads the seeded skins, finishers, minis, items, weapon sets and claim
// ticket minis.
func (s *Store) LoadCatalog(ctx context.Context) (wardrobe.Catalog, error) {
	c := wardrobe.Catalog{Skins: map[wardrobe.Key]wardrobe.Skin{}, Items: map[int]wardrobe.Item{}}
	err := each(ctx, s.db, "SELECT kind, id, name, section, type, rarity, gwu FROM skins", nil, func(rows *sql.Rows) error {
		var sk wardrobe.Skin
		if err := rows.Scan(&sk.ID.Kind, &sk.ID.ID, &sk.Name, &sk.Section, &sk.Type, &sk.Rarity, &sk.GWU); err != nil {
			return err
		}
		c.Skins[sk.ID] = sk
		return nil
	})
	if err != nil {
		return c, err
	}
	err = each(ctx, s.db, "SELECT id, name, rarity FROM items", nil, func(rows *sql.Rows) error {
		var it wardrobe.Item
		if err := rows.Scan(&it.ID, &it.Name, &it.Rarity); err != nil {
			return err
		}
		c.Items[it.ID] = it
		return nil
	})
	if err != nil {
		return c, err
	}
	err = each(ctx, s.db, "SELECT item_id, kind, skin_id FROM item_skins ORDER BY item_id, kind, skin_id", nil, func(rows *sql.Rows) error {
		var itemID int
		var key wardrobe.Key
		if err := rows.Scan(&itemID, &key.Kind, &key.ID); err != nil {
			return err
		}
		it := c.Items[itemID]
		it.Skins = append(it.Skins, key)
		c.Items[itemID] = it
		return nil
	})
	if err != nil {
		return c, err
	}
	err = each(ctx, s.db, `SELECT ws.id, ws.name, wss.skin_id FROM weapon_sets ws
		JOIN weapon_set_skins wss ON wss.set_id = ws.id
		ORDER BY ws.name, ws.id, wss.skin_id`, nil, func(rows *sql.Rows) error {
		var id, skinID int
		var name string
		if err := rows.Scan(&id, &name, &skinID); err != nil {
			return err
		}
		if n := len(c.Sets); n == 0 || c.Sets[n-1].ID != id {
			c.Sets = append(c.Sets, wardrobe.Set{ID: id, Name: name})
		}
		last := &c.Sets[len(c.Sets)-1]
		last.Skins = append(last.Skins, skinID)
		return nil
	})
	if err != nil {
		return c, err
	}
	err = each(ctx, s.db, "SELECT mini_id, coalesce(item_id, 0), cost FROM ticket_minis ORDER BY mini_id", nil, func(rows *sql.Rows) error {
		var tm wardrobe.TicketMini
		if err := rows.Scan(&tm.Mini, &tm.Item, &tm.Cost); err != nil {
			return err
		}
		c.Tickets = append(c.Tickets, tm)
		return nil
	})
	return c, err
}

// SaveOrders records the result of an orders refresh: newly unlocked skins, finishers
// and minis are added (unlocks are never removed), buy orders and the delivery box are
// replaced, and the given prices (for the items we have orders on) are upserted.
func (s *Store) SaveOrders(ctx context.Context, u wardrobe.OrdersUpdate) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		// One statement per kind for the whole unlock list; only new unlocks are inserted.
		owned := map[wardrobe.Kind][]int{}
		for _, k := range u.Owned {
			owned[k.Kind] = append(owned[k.Kind], k.ID)
		}
		for kind, ids := range owned {
			idsJSON, err := jsonIDs(ids)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO account_skins (kind, skin_id, first_seen)
				SELECT ?, value, ? FROM json_each(?) WHERE true
				ON CONFLICT (kind, skin_id) DO NOTHING`, string(kind), u.At.Unix(), idsJSON); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM buy_orders"); err != nil {
			return err
		}
		orders, err := tx.PrepareContext(ctx, "INSERT INTO buy_orders (id, item_id, price, quantity, created) VALUES (?, ?, ?, ?, ?)")
		if err != nil {
			return err
		}
		for _, o := range u.Orders {
			if _, err := orders.ExecContext(ctx, o.ID, o.ItemID, o.Price, o.Quantity, o.Created.Unix()); err != nil {
				return err
			}
		}
		if err := upsertPrices(ctx, tx, u.Prices, u.At); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM delivery"); err != nil {
			return err
		}
		delivery, err := tx.PrepareContext(ctx, "INSERT INTO delivery (item_id, count) VALUES (?, ?)")
		if err != nil {
			return err
		}
		for id, count := range u.Delivery {
			if _, err := delivery.ExecContext(ctx, id, count); err != nil {
				return err
			}
		}
		return setMetaTime(ctx, tx, metaOrdersAt, u.At)
	})
}

// SavePrices records the result of a prices refresh: prices are upserted, and stored
// prices for items not in keep are dropped. Items that were wanted but missing from
// the response keep their previous price.
func (s *Store) SavePrices(ctx context.Context, keep []int, prices map[int]wardrobe.Price, at time.Time) error {
	keepJSON, err := jsonIDs(keep)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM prices WHERE item_id NOT IN (SELECT value FROM json_each(?))", keepJSON); err != nil {
			return err
		}
		if err := upsertPrices(ctx, tx, prices, at); err != nil {
			return err
		}
		return setMetaTime(ctx, tx, metaPricesAt, at)
	})
}

// LoadSnapshot reads the stored account and market state. The reads share one
// transaction, so a refresh saved meanwhile is seen either entirely or not at all.
func (s *Store) LoadSnapshot(ctx context.Context) (wardrobe.Snapshot, error) {
	var snap wardrobe.Snapshot
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		snap, err = loadSnapshot(ctx, tx)
		return err
	})
	return snap, err
}

func loadSnapshot(ctx context.Context, tx *sql.Tx) (wardrobe.Snapshot, error) {
	snap := wardrobe.Snapshot{Owned: map[wardrobe.Key]bool{}, Prices: map[int]wardrobe.Price{}, Delivery: map[int]int{}}
	var err error
	if snap.OrdersAt, err = metaTime(ctx, tx, metaOrdersAt); err != nil {
		return snap, err
	}
	if snap.PricesAt, err = metaTime(ctx, tx, metaPricesAt); err != nil {
		return snap, err
	}
	chest, err := metaValue(ctx, tx, metaChestSets)
	if err != nil {
		return snap, err
	}
	if chest != "" {
		if err := json.Unmarshal([]byte(chest), &snap.Chest); err != nil {
			return snap, fmt.Errorf("meta %s: %w", metaChestSets, err)
		}
	}
	err = each(ctx, tx, "SELECT kind, skin_id FROM account_skins", nil, func(rows *sql.Rows) error {
		var key wardrobe.Key
		if err := rows.Scan(&key.Kind, &key.ID); err != nil {
			return err
		}
		snap.Owned[key] = true
		return nil
	})
	if err != nil {
		return snap, err
	}
	err = each(ctx, tx, "SELECT id, item_id, price, quantity, created FROM buy_orders ORDER BY id", nil, func(rows *sql.Rows) error {
		var o wardrobe.Order
		var created int64
		if err := rows.Scan(&o.ID, &o.ItemID, &o.Price, &o.Quantity, &created); err != nil {
			return err
		}
		o.Created = time.Unix(created, 0).UTC()
		snap.Orders = append(snap.Orders, o)
		return nil
	})
	if err != nil {
		return snap, err
	}
	err = each(ctx, tx, "SELECT item_id, count FROM delivery", nil, func(rows *sql.Rows) error {
		var id, count int
		if err := rows.Scan(&id, &count); err != nil {
			return err
		}
		snap.Delivery[id] = count
		return nil
	})
	if err != nil {
		return snap, err
	}
	err = each(ctx, tx, "SELECT item_id, buy_price, buy_quantity, sell_price, sell_quantity, top_buy_quantity FROM prices", nil, func(rows *sql.Rows) error {
		var p wardrobe.Price
		if err := rows.Scan(&p.ItemID, &p.BuyPrice, &p.BuyQuantity, &p.SellPrice, &p.SellQuantity, &p.TopBuyQuantity); err != nil {
			return err
		}
		snap.Prices[p.ItemID] = p
		return nil
	})
	return snap, err
}

// SaveChestSets records the weapon sets in the current Black Lion Chest.
func (s *Store) SaveChestSets(ctx context.Context, names []string) error {
	b, err := json.Marshal(names)
	if err != nil {
		return err
	}
	return setMeta(ctx, s.db, metaChestSets, string(b))
}

// UseWvWRegion sets the region the WvW data is for. If that is a change, the old
// region's data is dropped, along with its refresh attempts and errors, so the new
// region's is fetched on the next tick.
func (s *Store) UseWvWRegion(ctx context.Context, region gw2.Region) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		old, err := metaValue(ctx, tx, metaWvWRegion)
		if err != nil {
			return err
		}
		if old == "" {
			old = string(gw2.NA) // from before the region could be chosen
		}
		if old != string(region) {
			keys := []string{metaWvWWeek, metaWvWSeason, metaWvWBase}
			for _, job := range []Job{JobWvW, JobSeason} {
				keys = append(keys, string(job)+"_attempted_at", string(job)+"_error")
			}
			for _, key := range keys {
				if err := deleteMeta(ctx, tx, key); err != nil {
					return err
				}
			}
		}
		return setMeta(ctx, tx, metaWvWRegion, string(region))
	})
}

// SaveWvWWeek records the current WvW matchups.
func (s *Store) SaveWvWWeek(ctx context.Context, w wvw.Week) error {
	return setMetaJSON(ctx, s.db, metaWvWWeek, w)
}

// WvWWeek is the stored WvW matchups, empty if there are none yet.
func (s *Store) WvWWeek(ctx context.Context) (w wvw.Week, err error) {
	err = metaJSON(ctx, s.db, metaWvWWeek, &w)
	return w, err
}

// SaveWvWSeason records the WvW season and the guild list it was worked out from.
func (s *Store) SaveWvWSeason(ctx context.Context, season wvw.Season, base wvw.Baseline) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := setMetaJSON(ctx, tx, metaWvWBase, base); err != nil {
			return err
		}
		return setMetaJSON(ctx, tx, metaWvWSeason, season)
	})
}

// WvWSeason is the stored WvW season, empty if there is none yet.
func (s *Store) WvWSeason(ctx context.Context) (season wvw.Season, err error) {
	err = metaJSON(ctx, s.db, metaWvWSeason, &season)
	return season, err
}

// WvWBaseline is the stored WvW guild list, empty if there is none yet.
func (s *Store) WvWBaseline(ctx context.Context) (base wvw.Baseline, err error) {
	err = metaJSON(ctx, s.db, metaWvWBase, &base)
	return base, err
}

// Job is one of the server's refreshes. Each has meta keys for when it was last
// attempted and for its last error.
type Job string

const (
	JobOrders Job = "orders"
	JobPrices Job = "prices"
	JobChest  Job = "chest" // the Black Lion Chest check
	JobWvW    Job = "wvw"   // the matchups and the account's team
	JobSeason Job = "wvw_season"
)

// SetAttempt records when a run of job started. For scheduled jobs it is the
// schedule clock: a failing run is not retried early, even across restarts.
func (s *Store) SetAttempt(ctx context.Context, job Job, at time.Time) error {
	return setMetaTime(ctx, s.db, string(job)+"_attempted_at", at)
}

// AttemptedAt is when the last run of job started, zero if never.
func (s *Store) AttemptedAt(ctx context.Context, job Job) (time.Time, error) {
	return metaTime(ctx, s.db, string(job)+"_attempted_at")
}

// SetError records why the last run of job failed; "" clears it after a good run.
func (s *Store) SetError(ctx context.Context, job Job, msg string) error {
	key := string(job) + "_error"
	if msg == "" {
		return deleteMeta(ctx, s.db, key)
	}
	return setMeta(ctx, s.db, key, msg)
}

// SeededAt is when the catalogue was last seeded, zero if never.
func (s *Store) SeededAt(ctx context.Context) (time.Time, error) {
	return metaTime(ctx, s.db, metaSeededAt)
}

// Errors from the last failed refreshes; each is cleared by the next good run.
type Errors struct {
	Orders string
	Prices string
	Chest  string
	WvW    string
	Season string
}

func (s *Store) Errors(ctx context.Context) (Errors, error) {
	var e Errors
	for job, dst := range map[Job]*string{JobOrders: &e.Orders, JobPrices: &e.Prices, JobChest: &e.Chest, JobWvW: &e.WvW, JobSeason: &e.Season} {
		var err error
		if *dst, err = metaValue(ctx, s.db, string(job)+"_error"); err != nil {
			return e, err
		}
	}
	return e, nil
}

func upsertPrices(ctx context.Context, tx *sql.Tx, prices map[int]wardrobe.Price, at time.Time) error {
	stmt, err := tx.PrepareContext(ctx, upsertPriceSQL)
	if err != nil {
		return err
	}
	for _, p := range prices {
		if _, err := stmt.ExecContext(ctx, p.ItemID, p.BuyPrice, p.BuyQuantity, p.SellPrice, p.SellQuantity, p.TopBuyQuantity, at.Unix()); err != nil {
			return err
		}
	}
	return nil
}

func each(ctx context.Context, q dbtx, query string, args []any, fn func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// metaValue is the stored value for key, "" if there is none.
func metaValue(ctx context.Context, q dbtx, key string) (string, error) {
	var v string
	err := q.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = ?", key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func metaTime(ctx context.Context, q dbtx, key string) (time.Time, error) {
	v, err := metaValue(ctx, q, key)
	if err != nil || v == "" {
		return time.Time{}, err
	}
	sec, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("meta %s: %w", key, err)
	}
	return time.Unix(sec, 0).UTC(), nil
}

// dbtx is satisfied by both *sql.DB and *sql.Tx.
type dbtx interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func setMeta(ctx context.Context, ex dbtx, key, value string) error {
	_, err := ex.ExecContext(ctx, upsertMetaSQL, key, value)
	return err
}

func setMetaJSON(ctx context.Context, ex dbtx, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return setMeta(ctx, ex, key, string(b))
}

// metaJSON decodes the value stored for key into out, left alone if there is none.
func metaJSON(ctx context.Context, q dbtx, key string, out any) error {
	v, err := metaValue(ctx, q, key)
	if err != nil || v == "" {
		return err
	}
	if err := json.Unmarshal([]byte(v), out); err != nil {
		return fmt.Errorf("meta %s: %w", key, err)
	}
	return nil
}

func setMetaTime(ctx context.Context, ex dbtx, key string, t time.Time) error {
	return setMeta(ctx, ex, key, strconv.FormatInt(t.Unix(), 10))
}

func deleteMeta(ctx context.Context, ex dbtx, key string) error {
	_, err := ex.ExecContext(ctx, "DELETE FROM meta WHERE key = ?", key)
	return err
}

// jsonIDs encodes ids as a JSON array for use with json_each.
func jsonIDs(ids []int) (string, error) {
	if ids == nil {
		ids = []int{}
	}
	b, err := json.Marshal(ids)
	return string(b), err
}

func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}
