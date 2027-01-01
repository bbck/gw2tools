// Package web serves the gw2tools UI.
package web

import (
	"context"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bbck/gw2tools/internal/gw2"
	"github.com/bbck/gw2tools/internal/store"
	"github.com/bbck/gw2tools/internal/wardrobe"
	"github.com/bbck/gw2tools/internal/wvw"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

const (
	defaultLimit = 25
	maxLimit     = 500

	// MinOrdersInterval and MinPricesInterval cap how often the server calls the API.
	MinOrdersInterval = time.Minute
	MinPricesInterval = time.Hour

	// wvwInterval is how often the WvW matchups are fetched, seasonInterval the
	// relink timers and guild list, which the API caches for an hour.
	wvwInterval    = 5 * time.Minute
	seasonInterval = time.Hour
)

// API is the GW2 API calls the refreshes make.
type API interface {
	wardrobe.API
	wvw.API
}

// ChestSource names the weapon sets in the current Black Lion Chest.
type ChestSource interface {
	ChestSets(ctx context.Context) ([]string, error)
}

// Intervals are how often each refresh runs. Values below the minimums are raised.
type Intervals struct {
	Orders time.Duration
	Prices time.Duration
}

func (i Intervals) clamp() Intervals {
	return Intervals{Orders: max(i.Orders, MinOrdersInterval), Prices: max(i.Prices, MinPricesInterval)}
}

type Server struct {
	store     *store.Store
	api       API
	chest     ChestSource
	log       *slog.Logger
	tmpl      *template.Template
	now       func() time.Time
	intervals Intervals
	region    gw2.Region // the WvW region

	mu      sync.Mutex // serialises refreshes, should Tick ever be called concurrently
	pricing atomic.Bool

	catMu       sync.Mutex
	catalog     wardrobe.Catalog
	catalogSeed time.Time
}

// New returns a server for the store's data. Stored WvW data for a region other than
// region is dropped.
func New(st *store.Store, api API, chest ChestSource, log *slog.Logger, iv Intervals, region gw2.Region) (*Server, error) {
	tmpl, err := template.New("").Funcs(funcs).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	if err := st.UseWvWRegion(context.Background(), region); err != nil {
		return nil, err
	}
	return &Server{store: st, api: api, chest: chest, log: log, tmpl: tmpl, now: time.Now, intervals: iv.clamp(), region: region}, nil
}

func (s *Server) Intervals() Intervals { return s.intervals }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/wardrobe", http.StatusFound)
	})
	mux.HandleFunc("GET /wardrobe", s.view("wardrobe.html", func(c wardrobe.Catalog, snap wardrobe.Snapshot, n int) any {
		return wardrobe.BuildView(c, snap, n)
	}))
	mux.HandleFunc("GET /black-lion", s.view("sets.html", func(c wardrobe.Catalog, snap wardrobe.Snapshot, _ int) any {
		return wardrobe.BuildSets(c, snap)
	}))
	mux.HandleFunc("GET /tickets", s.view("tickets.html", func(c wardrobe.Catalog, snap wardrobe.Snapshot, n int) any {
		return wardrobe.BuildTickets(c, snap, n)
	}))
	mux.HandleFunc("GET /wvw", s.wvw)
	return mux
}

// loadCatalog returns the seeded catalogue, cached until the next seed, and whether
// there is one.
func (s *Server) loadCatalog(ctx context.Context) (wardrobe.Catalog, bool, error) {
	seeded, err := s.store.SeededAt(ctx)
	if err != nil {
		return wardrobe.Catalog{}, false, err
	}
	s.catMu.Lock()
	defer s.catMu.Unlock()
	if !seeded.Equal(s.catalogSeed) {
		cat, err := s.store.LoadCatalog(ctx)
		if err != nil {
			return cat, false, err
		}
		cat.Index() // reused by every render until the next seed
		s.catalog, s.catalogSeed = cat, seeded
	}
	return s.catalog, !seeded.IsZero(), nil
}

// navLinks are the pages, in nav order. Each page's title is its label.
var navLinks = []struct{ Path, Label string }{
	{"/wardrobe", "Wardrobe Unlocks"},
	{"/wvw", "WvW Matchups"},
	{"/black-lion", "Black Lion Sets"},
	{"/tickets", "Mini Claim Tickets"},
}

// pageState is what every page's layout, toolbar and banners show.
type pageState struct {
	Path       string
	Title      string
	OrdersAt   time.Time // last orders refresh
	PricesAt   time.Time // start of the last successful prices refresh
	Seeded     bool
	Pricing    bool
	Errors     store.Errors
	Now        time.Time
	NextPrices time.Time
}

// load reads the catalogue, the stored snapshot and the state for the page at r's path.
func (s *Server) load(r *http.Request) (wardrobe.Catalog, wardrobe.Snapshot, pageState, error) {
	ctx := r.Context()
	ps := pageState{Path: r.URL.Path}
	for _, l := range navLinks {
		if l.Path == ps.Path {
			ps.Title = l.Label
		}
	}
	cat, seeded, err := s.loadCatalog(ctx)
	if err != nil {
		return cat, wardrobe.Snapshot{}, ps, err
	}
	snap, err := s.store.LoadSnapshot(ctx)
	if err != nil {
		return cat, snap, ps, err
	}
	if ps.Errors, err = s.store.Errors(ctx); err != nil {
		return cat, snap, ps, err
	}
	tried, err := s.store.AttemptedAt(ctx, store.JobPrices)
	if err != nil {
		return cat, snap, ps, err
	}
	ps.OrdersAt, ps.PricesAt = snap.OrdersAt, snap.PricesAt
	ps.Seeded, ps.Pricing, ps.Now = seeded, s.pricing.Load(), s.now()
	if !tried.IsZero() {
		ps.NextPrices = tried.Add(s.intervals.Prices)
	}
	return cat, snap, ps, nil
}

func (s *Server) render(w http.ResponseWriter, name string, page any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl.ExecuteTemplate(w, name, page); err != nil {
		s.log.Error("rendering page", "template", name, "err", err)
	}
}

// page is what every page template renders: the shared state and the page's view.
type page struct {
	pageState
	View any
}

// view serves the page rendered by template name from the view build makes of the
// catalogue, the snapshot and the "Show" limit (which pages without one ignore).
func (s *Server) view(name string, build func(cat wardrobe.Catalog, snap wardrobe.Snapshot, limit int) any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cat, snap, ps, err := s.load(r)
		if err != nil {
			s.fail(w, err)
			return
		}
		s.render(w, name, page{pageState: ps, View: build(cat, snap, limitParam(r))})
	}
}

// wvw serves the matchups page.
func (s *Server) wvw(w http.ResponseWriter, r *http.Request) {
	_, _, ps, err := s.load(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	week, err := s.store.WvWWeek(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	season, err := s.store.WvWSeason(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "wvw.html", struct {
		page
		WvWAt  time.Time
		Region gw2.Region
	}{page{pageState: ps, View: wvw.BuildView(week, season, ps.Now)}, week.At, s.region})
}

// limitParam is the page's "Show" choice, from ?n=.
func limitParam(r *http.Request) int {
	if n, err := strconv.Atoi(r.URL.Query().Get("n")); err == nil && n > 0 {
		return min(n, maxLimit)
	}
	return defaultLimit
}

// limitOptions are the "Show" choices, including the current limit so the select
// always matches the page.
func limitOptions(current int) []int {
	opts := []int{10, 25, 50, 100}
	if !slices.Contains(opts, current) {
		opts = append(opts, current)
		slices.Sort(opts)
	}
	return opts
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	s.log.Error("request failed", "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

var funcs = template.FuncMap{
	"nav":      func() any { return navLinks },
	"limits":   limitOptions,
	"coins":    coins,
	"ago":      ago,
	"until":    until,
	"days":     days,
	"utc":      func(t time.Time) string { return t.UTC().Format("Mon 2 Jan 15:04 UTC") },
	"num":      num,
	"datetime": func(t time.Time) string { return t.Format(time.RFC3339) },
}

// coins renders a copper amount as gold, silver and copper.
func coins(c int) template.HTML {
	if c <= 0 {
		return `<span class="coins none">—</span>`
	}
	g, sv, cp := c/10000, c/100%100, c%100
	out := `<span class="coins">`
	if g > 0 {
		out += fmt.Sprintf(`<span class="g">%d</span>`, g)
	}
	if g > 0 || sv > 0 {
		out += fmt.Sprintf(`<span class="s">%d</span>`, sv)
	}
	out += fmt.Sprintf(`<span class="c">%d</span></span>`, cp)
	return template.HTML(out)
}

func ago(t, now time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

func until(t, now time.Time) string {
	if t.IsZero() {
		return "soon"
	}
	d := t.Sub(now)
	switch {
	case d < time.Minute:
		return "within a minute"
	case d < time.Hour:
		return fmt.Sprintf("in %dm", int(d.Minutes()))
	default:
		return fmt.Sprintf("in %dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

// days is until for times that may be days away.
func days(t, now time.Time) string {
	d := t.Sub(now)
	if d < 24*time.Hour {
		return until(t, now)
	}
	n, unit := int(d.Hours())/24, "days"
	if n == 1 {
		unit = "day"
	}
	return fmt.Sprintf("in %d %s %dh", n, unit, int(d.Hours())%24)
}

// num renders a count with thousands separators.
func num(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
