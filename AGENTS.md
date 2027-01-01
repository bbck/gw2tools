# AGENTS.md

This file provides guidance to AI agents when working with code in this repository.

## Overview

gw2tools is a personal website for tracking things in Guild Wars 2. It is a single Go binary with a SQLite database, run locally during development and eventually in the homelab (`~/Projects/homelab`) as a container using the bjw-s `app-template` Helm chart. It sits on a private network behind the owner's GW2 API key and has no authentication.

### Features

- **Wardrobe** (`/wardrobe`): bought GWU unlocks waiting in the delivery box, then the cheapest missing Guaranteed Wardrobe Unlock (GWU) skins, finishers and minis on the trading post, mixed together as on immortius' analyser, whether there is a buy order on each, and whether that order is still the top bid. Also lists orders on missing skins outside the cheapest N (e.g. the price rose) and orders on skins that are already unlocked or bought.
- **Mini Claim Tickets** (`/tickets`): the minis sold for Black Lion Miniature Claim Tickets. First the best ones to buy and sell, ranked by what one ticket raises listing the mini at the lowest sell price after the 15% trading post fees (5% listing, 10% exchange), with the instant-sell (top bid) value alongside and the same 10/25/50/100 limit as the wardrobe page. Then every ticket mini not yet unlocked or bought, fewest tickets first, with what its tickets would raise spent on the best mini to sell, flagged when buying it on the trading post costs less.
- **Black Lion Sets** (`/black-lion`): every Black Lion weapon set, sorted by the cost to complete it (sets with skins not on the trading post come after, complete sets last). A ⚠ next to a total means some missing skins have no price yet, so the total is too low. Sets in the current Black Lion Chest get the Black Lion Chest icon next to their name. Each set expands (`<details>`) to its missing skins with the cheapest item, prices and order status, the same as the wardrobe page. A little JS keeps expanded sets open across the page's auto-refresh.
- **WvW Matchups** (`/wvw`): the tiers of the configured region (NA or EU), teams in the order green, blue, red, with each team's rank by victory points, war score, kill/death ratio and where it would go if the week ended now. Above them: the account's team, its team after the next relink once the API has it, and the time to the next relink and reset.

### Layout

- `main.go`: `serve` (default) and `seed` subcommands
- `internal/gw2`: GW2 API client
- `internal/store`: SQLite storage; schema in `migrations/`
- `internal/wardrobe`: the unlock catalogue and account state types, orders and prices refresh (live API data), and view logic (ranking, order status, Black Lion sets, claim tickets)
- `internal/seed`: builds the static skin, finisher, mini, item and weapon set catalogue
- `internal/wiki`: reads the current Black Lion Chest sets (server) and the claim ticket minis (seed) from the GW2 wiki
- `internal/wvw`: WvW matchups and season refresh, and the matchups view (projection, upcoming team)
- `internal/web`: HTTP handlers, `templates/`, and `static/` (embedded into the binary), and the refresh scheduler (`refresh.go`; each refresh is a `store.Job` run through `Server.run`, which records its attempt and error)

### Data

- **Catalogue (static)**: skins, finishers and minis, their GWU flag, and the tradeable items that unlock them. GWU membership comes from immortius' [Wardrobe Unlock Analyser](https://github.com/immortius/gw2-wardrobe-unlock) `content.json`, because the GW2 API does not expose it. Item-to-skin and item-to-mini mapping come from `/v2/items` (`default_skin`, `details.skins`, `details.minipet_id`); items don't name their finisher, so item-to-finisher comes from `/v2/finishers` (`unlock_items`). Loaded only by `gw2tools seed`.
- **Unlock kinds**: finishers and minis share the skin tables and code paths. The API's ids are only unique per kind (there is a skin 24 and a finisher 24), so every unlock is a `wardrobe.Key` of kind (`skin`, `finisher`, `mini`) and id, and the tables store a `kind` column next to each skin id. In the code, "skin" means any of the three. Only permanent finishers count as unlocked; ones with only charges left are still missing. Other GWU unlock types in `content.json` (dyes, outfits, gliders, mail carriers) are not tracked; adding one means a new kind, its `content.json` section in `seed.sections`, an item mapping, and an account endpoint in the orders refresh.
- **Black Lion weapon sets (static)**: the achievements in the "Black Lion Collections" category (`seed.BlackLionCategory`, 76) whose bits are all skins; the category also holds mini and toy collections. The " Weapon Collection" suffix is dropped from names. Set skins missing from `content.json` (a set newer than immortius' data) are fetched from `/v2/skins`.
- **Claim ticket minis (static)**: the vendor list isn't in the API, so `seed` reads the wiki's "Black Lion Miniature Claim Ticket" page source (one MediaWiki API request) and takes the `{{Vendor table row|item=...|cost=N Black Lion Miniature Claim Ticket}}` rows in its "Items offered" section (`wiki.ParseTicketMinis`; any other template line there, such as a row costing something else or split over several lines, is logged and skipped). Each name is matched, ignoring case and apostrophe style, to the mini that tradeable items of that name unlock, else to a mini of that name; names that match no mini or more than one are logged and dropped. Stored in `ticket_minis` with the vendor's item: the lowest-id tradeable item of that name unlocking the mini, else the mini's only tradeable item, else NULL (can't be sold). The wiki is read before the bulk item fetch, and a failure stops the seed and keeps the old catalogue. On 2026-12-04 the page listed 232 minis, all matched, 170 tradeable.
- **New sets** release every 4–6 months, each with a new collection achievement. Re-running `gw2tools seed` picks them up with no code change (in the homelab: `kubectl -n default exec deploy/gw2tools -- /gw2tools seed`). Check the seed log's `sets` count went up. Skipped achievements (minis, toys, anything with a non-skin bit) are logged by name, so a new set with an unexpected shape shows up there. Sets are only ever added: a seed that finds fewer sets than are stored fails before the bulk item fetch and leaves the catalogue alone.
- **Account and market state (live)**, refreshed by the server:
  - **Orders refresh** (every minute at most): `/v2/account/skins`, `/v2/account/finishers`, `/v2/account/minis`, `/v2/commerce/transactions/current/buys`, `/v2/commerce/delivery`, and, for catalogue items with an order, `/v2/commerce/prices` (top bid and lowest sell) and `/v2/commerce/listings` (tie depth only). About 7–8 requests.
  - Don't take the top bid from `/v2/commerce/listings`: it can be many minutes out of date. Its `Cache-Control` is `max-age=1200`, against `max-age=120` for `/v2/commerce/prices`, and on 2026-11-30 it was still missing 7 of 26 open orders 7–11 minutes after they were placed, which showed a top bid as outbid. Its quantity at the top bid is only used when its highest bid matches the price from `/v2/commerce/prices`; otherwise ties are unknown and an order at the top price shows as the top bid. Even when they match, the quantity can be out of date, and prices can lag by a couple of minutes.
  - If `/v2/commerce/listings` fails, the rest of the orders refresh is still saved with ties unknown, and the page shows the error (`OrdersUpdate.TiesErr`).
  - If one of our bids is above the top bid from `/v2/commerce/prices` (prices haven't caught up with a new order), our bid is saved as the top bid, with ties unknown. Costs and our lower orders' statuses then agree with it.
  - Skins with an item in the delivery box count as bought: they're listed in their own section, left out of the cheapest list, and not priced. Orders still open on them are listed with the redundant ones.
  - Inventory isn't tracked. The design assumes an item taken from the delivery box is unlocked within about a minute, before the next orders refresh. Until then its skin may briefly reappear as missing, or have no price until the next hourly pass; that's accepted.
  - **Prices refresh** (every hour at most): `/v2/commerce/prices` for items that unlock a missing GWU skin, finisher or mini, or Black Lion set skin, and every tradeable claim ticket mini (owned or not, to rank them for selling), excluding items with orders. About 1,650 items at 200 per request, so about 9 requests at 200 ms spacing, shrinking as skins are unlocked. The start time of every run, including failed ones, is stored in `meta` (`prices_attempted_at`, the schedule clock), so restarts and failures don't trigger extra runs. Saving drops stored prices only for items no longer wanted; wanted items missing from a response keep their old price.
  - Unlocked skins accumulate in `account_skins` with `first_seen` and are never deleted. Items for unlocked skins are never priced, except claim ticket minis.
  - **Black Lion Chest check** (once a day, on the first tick after midnight UTC, which gives the wiki time to catch up with a game update; a server that was down at midnight checks on start): one MediaWiki API request for the wiki's "Black Lion Chest" page source. The sets are the `* [[<Name> weapon skins]]` entries in its Contents section, matched to set names ignoring case and apostrophe style. Names are stored in `meta` (`chest_sets`), with the attempt time as the schedule clock like prices. A page that lists no sets is an error and keeps the old list. If the wiki changes that page's layout, `wiki.ParseChestSets` is the one place to update (section finding is shared with the ticket page, in `wiki.section`).
  - **WvW matchups** (every 5 minutes): `/v2/wvw/matches` for the region's tiers and `/v2/account/wvw`, 2 requests. Stored as JSON in `meta` (`wvw_week`). If only the account request fails, the matchups are saved with the last known team and the page shows the error. The WvW refreshes don't need the seeded catalogue.
  - **WvW season** (every hour, and once as soon as a relink is due): `/v2/wvw/timers/lockout`, `/v2/wvw/timers/teamAssignment` (the relink) and `/v2/wvw/guilds/<region>` (guild to team, about 215 KB), 3 requests. The guild list switches to the next season's teams a few days before the relink, with nothing in the API to say so. `wvw.RefreshSeason` keeps the first list read in a season (`meta` `wvw_baseline`) and takes the list as new once over a quarter of its guilds are on another team. If the first read came after the lockout it can't tell, and the page says so. That the list switches early comes from third-party sites, not ArenaNet; as of 2027-01-01 it hasn't been seen here.
  - **WvW teams**: ids from 11001 (NA) and 12001 (EU), mixed in `all_worlds` with the old worlds' ids (below 10000). The API has no names for them, so they're in `wvw.teamNames`; an unknown id shows as "Team N".
  - **WvW region**: one region at a time (`GW2TOOLS_WVW_REGION`). The server stores the region its WvW data is for (`meta` `wvw_region`, NA if missing); starting with the other one drops the stored matchups, season, baseline and WvW attempt times, so the new region is fetched on the first tick.
  - **WvW moves**: at a weekly reset a tier's winner goes up (red), its last goes down (green), and the rest stay (blue). The page shows each team's current side but not its projected one. At a relink results move nobody. Ties are ordered by war score, which may not be how the game breaks them. Players call the current team assignments a "link" and the 4-weekly change a "relink"; use those words.
  - Minimum intervals are enforced in code (`web.MinOrdersInterval`, `web.MinPricesInterval`, the WvW intervals, and the daily chest check). Don't add on-demand refresh that bypasses them.
- Only skins with a tradeable item count toward the page's GWU totals. immortius' main count includes skins that can't be bought on the trading post.
- `seed` downloads `content.json` (about 7 MB), reads the Black Lion sets (2 requests, plus `/v2/skins` for any set skins `content.json` lacks), the claim ticket minis (1 wiki request) and the finishers (1 request), and fetches details for every tradeable item (about 135 requests). It replaces the catalogue and leaves account state alone. `--content` also accepts a local file.
- Schema changes go in a new `internal/store/migrations/NNN_*.sql` file (applied in order, tracked by `PRAGMA user_version`). Never edit an applied migration.
- The GW2 API rate limit is believed to be a token bucket (about 300 burst, refilling at 5 per second; not verified). The client spaces requests by 200 ms and retries HTTP 429 with backoff.

### Configuration

| Variable | Default | |
| --- | --- | --- |
| `GW2_API_KEY` | | API key with `account`, `unlocks`, `tradingpost`, and `wvw` (to read the WvW guild; without it the page can't tell the upcoming team) |
| `GW2TOOLS_DB` | `gw2tools.db` (`/data/gw2tools.db` in the image) | SQLite path |
| `GW2TOOLS_LISTEN` | `:8080` | Listen address |
| `GW2TOOLS_ORDERS_INTERVAL` | `1m` (minimum `1m`) | Unlocks and buy orders refresh |
| `GW2TOOLS_PRICES_INTERVAL` | `1h` (minimum `1h`) | Candidate item prices refresh |
| `GW2TOOLS_WVW_REGION` | `na` | WvW region to track, `na` or `eu`; anything else stops the server from starting |
| `GW2TOOLS_WIKI_URL` | `https://wiki.guildwars2.com` | Wiki base URL for the daily Black Lion Chest check and the seed's claim ticket minis |

## Commands

All tooling is pinned in `mise.toml`; use the tasks rather than calling tools directly.

- `mise run test`: run all tests
- `mise run lint`: gofmt check and `go vet`
- `mise run dev`: run the server locally at http://127.0.0.1:8080, with `GW2_API_KEY` taken from 1Password (`op://Homelab/gw2tools/GW2_API_KEY`) via `op run`
- `mise run seed`: load the catalogue into the local database
- `mise run build` / `mise run docker-build`: build the binary or the image

## Release

- `.github/workflows/ci.yaml` lints and tests every PR and push. It builds the image for `linux/amd64` and `linux/arm64`.
- Pushes to `master` publish `ghcr.io/bbck/gw2tools:rolling` and `:sha-<commit>`, with a build provenance attestation.
- The homelab pins `rolling@sha256:...`; Renovate opens a digest-update PR there when `rolling` moves.
- The image build is reproducible, so a push that doesn't change the image (docs, CI, Renovate config) publishes the same digest and `rolling` doesn't move. Keep it that way: no per-commit labels or annotations (static labels go in the Dockerfile), no buildx provenance (`actions/attest` covers it), and `SOURCE_DATE_EPOCH=0` with `rewrite-timestamp=true`. The cost: the image's created date is 1970-01-01 and it has no `revision` label, so the `sha-<commit>` tag and the attestation are what tie a digest to a commit. An already-published digest isn't attested again. A BuildKit or base image update can still change the digest. To check, build twice with the CI options (`mise run docker-build` doesn't use them) and compare digests: `SOURCE_DATE_EPOCH=0 docker buildx build --no-cache --provenance=false --platform linux/amd64,linux/arm64 --output type=oci,dest=<file>,rewrite-timestamp=true --metadata-file <json> .`, then `containerimage.digest` in the JSON.
- Renovate (`.renovaterc.json5`) updates Go modules, the Go toolchain (grouped across `mise.toml`, `go.mod` and the Dockerfile), Dockerfile base images and Action pins. Non-major updates to 1.0+ dependencies automerge once CI passes.
- The runtime image is `scratch`: the static binary, CA certificates, and an empty `/data` owned by 65534. Anything else the binary needs at runtime must be embedded or copied in explicitly.

## Rules

- NEVER dynamically scrape bulk data. The server only makes targeted requests (account data, and prices for items relevant to the account). If seeding data is needed, write a script or subcommand that the owner runs by hand, like `gw2tools seed`.
- Always write tests for features, and verify `mise run test` passes after making changes.
- The frontend only needs to support dark mode.
- No external asset URLs. All CSS, JS, fonts, and any frameworks must be embedded in and served by the application. This includes GW2 render-service icons.
- Game assets: `static/black-lion-chest.png` is the in-game Black Lion Chest icon (item 20316), downloaded once from the render service with the owner's approval and used under ArenaNet's content terms for non-commercial fan sites. Add other game assets the same way: downloaded by hand, committed, and noted here.
- Keep the frontend simple: server-rendered `html/template` and plain CSS. JavaScript is optional enhancement only; pages must work without it.
- Ask before accessing wiki.guildwars2.com. The approved uses are the server's Black Lion Chest check (one page request a day) and `seed`'s claim ticket page (one request per seed).
- Never put the API key in code, config, or logs. It comes from the `GW2_API_KEY` environment variable.
