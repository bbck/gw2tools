package wiki

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// chestText mimics the structure of the wiki's Black Lion Chest page.
const chestText = `{{Item infobox}}
Intro mentioning [[Old weapon skins]] outside the contents.

== Contents ==
=== New Exclusive (~1.9%) ===

=== Uncommon (~5.0%) ===
* [[Foefire weapon skins]] <small>(0.22% per weapon)</small>
** {{contains|Foefire Sword Skin}}

=== Rare (~1.8%) ===
* [[Calligrapher's weapon skins|Calligrapher's]] <small>(0.06% per weapon)</small>
** {{contains|Calligrapher's Sword Skin}}
* [[Foefire weapon skins]]
** [[Not a set weapon skins]] (nested, ignored)

== Notes ==
* [[Retired weapon skins]] were removed.
`

func TestParseChestSets(t *testing.T) {
	if got, want := ParseChestSets(chestText), []string{"Foefire", "Calligrapher's"}; !slices.Equal(got, want) {
		t.Errorf("sets = %q, want %q", got, want)
	}
	if got := ParseChestSets("no contents here"); got != nil {
		t.Errorf("sets without a contents section = %q", got)
	}
}

func TestChestSets(t *testing.T) {
	text := chestText
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/api.php" || q.Get("page") != "Black Lion Chest" || q.Get("prop") != "wikitext" {
			t.Errorf("request = %s", r.URL)
		}
		if r.Header.Get("User-Agent") != "gw2tools" {
			t.Errorf("user agent = %q", r.Header.Get("User-Agent"))
		}
		json.NewEncoder(w).Encode(map[string]any{"parse": map[string]any{"wikitext": text}})
	}))
	defer srv.Close()
	c := New(srv.URL)

	sets, err := c.ChestSets(context.Background())
	if err != nil || len(sets) != 2 {
		t.Fatalf("sets = %q, %v", sets, err)
	}
	// A page that no longer lists any sets is an error, not an empty chest.
	text = "== Contents ==\nnothing"
	if _, err := c.ChestSets(context.Background()); err == nil {
		t.Error("expected an error when no sets are found")
	}
}

// ticketText mimics the structure of the wiki's Black Lion Miniature Claim Ticket page.
const ticketText = `{{Item infobox}}
{{Vendor table row|item=Mini Outside Section|cost=1 Black Lion Miniature Claim Ticket}}

== Items offered ==
=== Mini Collection - Set I ===
{{Vendor table header|showLevel=false|showTP=true|showFacts=false}}
{{Vendor table row|item=Mini Brown Bear|cost=1 Black Lion Miniature Claim Ticket}}
{{Vendor table row|item=Mini Peggellegg the "Pirate"|cost=2 Black Lion Miniature Claim Ticket}}
{{Vendor table row|item=Mini Jack-a-lop|cost=25 Black Lion Miniature Claim Tickets}}
|}

=== Other ===
{{Vendor table header|showLevel=false|showTP=true|showFacts=false}}
{{ Vendor table row | item = Mini Svanir | cost = 5 Black Lion Miniature Claim Ticket }}
{{vendor table row|item=Mini Lower Case|cost=2 Black Lion Miniature Claim Ticket}}
{{Vendor table row|item=Mini Split Row
|cost=1 Black Lion Miniature Claim Ticket}}
{{Vendor table row|item=Mini Brown Bear|cost=3 Black Lion Miniature Claim Ticket}}
{{Vendor table row|item=Mini For Gems|cost=500 Gem}}
|}

== Notes ==
* Some miniatures like {{item icon|Mini Risen Abomination}} are not sold.
{{Vendor table row|item=Mini In Notes|cost=1 Black Lion Miniature Claim Ticket}}
`

func TestParseTicketMinis(t *testing.T) {
	offers, skipped := ParseTicketMinis(ticketText)
	want := []TicketOffer{
		{"Mini Brown Bear", 1}, // listed again later at 3; the first cost is kept
		{`Mini Peggellegg the "Pirate"`, 2},
		{"Mini Jack-a-lop", 25},
		{"Mini Svanir", 5},
		{"Mini Lower Case", 2},
	}
	if !slices.Equal(offers, want) {
		t.Errorf("offers = %+v, want %+v", offers, want)
	}
	if len(skipped) != 2 || !strings.Contains(skipped[0], "Mini Split Row") || !strings.Contains(skipped[1], "Mini For Gems") {
		t.Errorf("skipped = %q, want the split row and the row costing gems", skipped)
	}
	if offers, _ := ParseTicketMinis("no items offered here"); offers != nil {
		t.Errorf("offers without an items offered section = %+v", offers)
	}
}

func TestTicketMinis(t *testing.T) {
	text := ticketText
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Get("page") != "Black Lion Miniature Claim Ticket" || q.Get("prop") != "wikitext" {
			t.Errorf("request = %s", r.URL)
		}
		json.NewEncoder(w).Encode(map[string]any{"parse": map[string]any{"wikitext": text}})
	}))
	defer srv.Close()
	c := New(srv.URL)

	offers, skipped, err := c.TicketMinis(context.Background())
	if err != nil || len(offers) != 5 || len(skipped) != 2 {
		t.Fatalf("offers = %+v, skipped = %q, %v", offers, skipped, err)
	}
	// A page that no longer lists any minis is an error.
	text = "== Items offered ==\nnothing"
	if _, _, err := c.TicketMinis(context.Background()); err == nil {
		t.Error("expected an error when no minis are found")
	}
}
