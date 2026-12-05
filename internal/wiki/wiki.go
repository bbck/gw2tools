// Package wiki reads the few facts gw2tools needs from the Guild Wars 2 wiki that the
// API does not expose. It makes one targeted request per lookup: the server checks the
// Black Lion Chest once a day, and `gw2tools seed` reads the mini ticket vendor.
package wiki

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bbck/gw2tools/internal/gw2"
)

const DefaultBaseURL = "https://wiki.guildwars2.com"

const (
	// chestPage is the wiki page listing the current Black Lion Chest's contents.
	chestPage = "Black Lion Chest"
	// ticketPage lists the minis the Black Lion Miniature Claim Ticket buys.
	ticketPage = "Black Lion Miniature Claim Ticket"
)

type Client struct {
	BaseURL string
	HTTP    *http.Client
}

func New(baseURL string) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), HTTP: &http.Client{Timeout: 30 * time.Second}}
}

// ChestSets returns the names of the weapon sets in the current Black Lion Chest.
func (c *Client) ChestSets(ctx context.Context) ([]string, error) {
	text, err := c.wikitext(ctx, chestPage)
	if err != nil {
		return nil, err
	}
	sets := ParseChestSets(text)
	if len(sets) == 0 {
		return nil, fmt.Errorf("wiki: no weapon sets found on the %q page", chestPage)
	}
	return sets, nil
}

var (
	// A level-2 heading, e.g. "== Contents ==".
	heading = regexp.MustCompile(`(?m)^==[^=].*?==\s*$`)
	// A top-level list entry linking a set's page, e.g. "* [[Foefire weapon skins]]".
	setLink = regexp.MustCompile(`(?m)^\*\s*\[\[([^\]|]+?) weapon skins(?:\|[^\]]*)?\]\]`)
)

// section is the body of the level-2 section titled title, up to the next level-2
// heading; "" if the page has no such section.
func section(text, title string) string {
	h := "== " + title + " =="
	start := strings.Index(text, h)
	if start < 0 {
		return ""
	}
	body := text[start+len(h):]
	if next := heading.FindStringIndex(body); next != nil {
		body = body[:next[0]]
	}
	return body
}

// ParseChestSets finds the weapon sets listed in the Contents section of the Black
// Lion Chest page's wikitext.
func ParseChestSets(text string) []string {
	var sets []string
	for _, m := range setLink.FindAllStringSubmatch(section(text, "Contents"), -1) {
		if name := strings.TrimSpace(m[1]); !slices.Contains(sets, name) {
			sets = append(sets, name)
		}
	}
	return sets
}

// TicketOffer is a mini the Black Lion Miniature Claim Ticket vendor sells.
type TicketOffer struct {
	Name string // the item's name
	Cost int    // in tickets
}

// TicketMinis returns the minis the Black Lion Miniature Claim Ticket buys. skipped
// are vendor rows that couldn't be read, e.g. a cost in another currency.
func (c *Client) TicketMinis(ctx context.Context) (offers []TicketOffer, skipped []string, err error) {
	text, err := c.wikitext(ctx, ticketPage)
	if err != nil {
		return nil, nil, err
	}
	offers, skipped = ParseTicketMinis(text)
	if len(offers) == 0 {
		return nil, skipped, fmt.Errorf("wiki: no minis found on the %q page", ticketPage)
	}
	return offers, skipped, nil
}

var (
	// A vendor table row's parameters, e.g.
	// "{{Vendor table row|item=Mini Brown Bear|cost=1 Black Lion Miniature Claim Ticket}}".
	vendorRow = regexp.MustCompile(`(?i)^\{\{\s*Vendor table row\s*\|(.*)\}\}$`)
	// The table header before each group of rows.
	vendorHeader = regexp.MustCompile(`(?i)^\{\{\s*Vendor table header\b`)
	// A cost in tickets.
	ticketCost = regexp.MustCompile(`^(\d+) Black Lion Miniature Claim Tickets?$`)
)

// ParseTicketMinis reads the vendor rows in the "Items offered" section of the Black
// Lion Miniature Claim Ticket page's wikitext. A mini listed twice keeps its first
// cost. skipped are the section's other template lines: rows without an item or a
// cost in tickets, and anything else that couldn't be read, such as a row split over
// several lines.
func ParseTicketMinis(text string) (offers []TicketOffer, skipped []string) {
	seen := map[string]bool{}
	for line := range strings.Lines(section(text, "Items offered")) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{{") || vendorHeader.MatchString(line) {
			continue
		}
		m := vendorRow.FindStringSubmatch(line)
		if m == nil {
			skipped = append(skipped, line)
			continue
		}
		params := map[string]string{}
		for p := range strings.SplitSeq(m[1], "|") {
			if k, v, ok := strings.Cut(p, "="); ok {
				params[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		}
		name := params["item"]
		cost := ticketCost.FindStringSubmatch(params["cost"])
		n := 0
		if cost != nil {
			n, _ = strconv.Atoi(cost[1])
		}
		if name == "" || n <= 0 {
			skipped = append(skipped, line)
			continue
		}
		if !seen[name] {
			seen[name] = true
			offers = append(offers, TicketOffer{Name: name, Cost: n})
		}
	}
	return offers, skipped
}

// wikitext fetches a page's source through the MediaWiki API.
func (c *Client) wikitext(ctx context.Context, page string) (string, error) {
	q := url.Values{"action": {"parse"}, "page": {page}, "prop": {"wikitext"}, "format": {"json"}, "formatversion": {"2"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/api.php?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", gw2.UserAgent)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("wiki: %s: status %d", page, resp.StatusCode)
	}
	var body struct {
		Parse struct {
			Wikitext string `json:"wikitext"`
		} `json:"parse"`
		Error *struct {
			Info string `json:"info"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", fmt.Errorf("wiki: decoding %s: %w", page, err)
	}
	if body.Error != nil {
		return "", fmt.Errorf("wiki: %s: %s", page, body.Error.Info)
	}
	if body.Parse.Wikitext == "" {
		return "", errors.New("wiki: " + page + ": empty page")
	}
	return body.Parse.Wikitext, nil
}
