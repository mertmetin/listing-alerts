// Package game picks the weekly pairs for "Which sold for more?" on
// mertmetin.ca: five pairs of similar homes that sold, one easy-to-hard
// ladder per week, every home used once ever.
//
// A fair pair is two homes of the same type in the same neighbourhood
// (CityRegion), with the same bedrooms and size range, baths within one,
// on different streets, that went firm within 90 days of each other, and
// whose sold prices differ by 3–12%. The gap sets the level: easy 8–12%,
// medium 5–8%, hard 3–5%.
//
// Homes come from the sold archive (VOW data). Only sales 2–12 months old
// are used, so nobody meets last week's sale, and listings that PropTx
// marks as not for internet display are skipped.
package game

import (
	"math"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mertmetin/listing-alerts/internal/geocode"
)

// Home is one side of a pair, as the site shows it. Number and Unit stay
// hidden until the reveal; Price, ListPrice and DOM are the answer.
type Home struct {
	Key       string         `json:"key"`
	Area      string         `json:"area"`   // PropTx City: the district (Barrhaven, Orleans...)
	Region    string         `json:"region"` // CityRegion: the neighbourhood
	SubType   string         `json:"sub_type"`
	Street    string         `json:"street"` // "Main St", no number
	Number    string         `json:"number"`
	Unit      string         `json:"unit,omitempty"`
	Full      string         `json:"address"` // for the reveal only
	Facts     map[string]any `json:"facts"`
	Price     float64        `json:"sold_price"`
	ListPrice float64        `json:"list_price"`
	DOM       int            `json:"dom"`
	Sold      string         `json:"sold_on"` // YYYY-MM-DD the sale went firm

	beds, bedsBelow, baths int
	size                   string
	streetCore             string
	soldAt                 time.Time
}

// ShownFacts are the property facts the cards may show. No prices, taxes,
// remarks or listing office: the description and tax would give the answer
// away, and the office isn't part of the game.
var ShownFacts = []string{
	"PropertySubType", "BedroomsAboveGrade", "BedroomsBelowGrade", "BathroomsTotalInteger",
	"LivingAreaRange", "ApproximateAge", "Basement", "CoveredSpaces", "GarageType", "HeatType",
	"Cooling", "FireplaceYN", "PoolFeatures", "KitchensTotal", "ArchitecturalStyle", "LotSizeArea",
	"LotWidth", "LotDepth", "AssociationFee", "DenFamilyroomYN",
}

// Level is a pair's difficulty.
type Level string

const (
	Easy   Level = "easy"
	Medium Level = "medium"
	Hard   Level = "hard"
)

// Ladder is the week's order: two easy, two medium, one hard.
var Ladder = []Level{Easy, Easy, Medium, Medium, Hard}

// LevelOf is the level for a price gap, "" when the gap is out of range.
func LevelOf(gap float64) Level {
	switch {
	case gap >= 0.08 && gap <= 0.12:
		return Easy
	case gap >= 0.05 && gap < 0.08:
		return Medium
	case gap >= 0.03 && gap < 0.05:
		return Hard
	}
	return ""
}

// Pair is one question. Higher is "a" or "b".
type Pair struct {
	Pos    int     `json:"pos"`
	Level  Level   `json:"level"`
	Gap    float64 `json:"gap"`
	Higher string  `json:"higher"`
	A      Home    `json:"a"`
	B      Home    `json:"b"`
	AIPick string  `json:"ai_pick,omitempty"`
}

// MaxSoldApart is how far apart two sales may be in time.
const MaxSoldApart = 90 * 24 * time.Hour

// FromRecord builds a Home from a sold archive row. ok is false when the
// record can't be used: not for internet display, no price, or missing the
// facts a fair pair needs.
func FromRecord(key string, price float64, soldOn time.Time, rec map[string]any) (Home, bool) {
	if no(rec["InternetEntireListingDisplayYN"]) || no(rec["InternetAddressDisplayYN"]) {
		return Home{}, false
	}
	h := Home{
		Key: key, Price: price, soldAt: soldOn, Sold: soldOn.Format("2006-01-02"),
		Area: str(rec["City"]), Region: str(rec["CityRegion"]), SubType: str(rec["PropertySubType"]),
		Number: str(rec["StreetNumber"]), Unit: str(rec["UnitNumber"]),
		ListPrice: num(rec["ListPrice"]), DOM: int(num(rec["DaysOnMarket"])),
		beds: int(num(rec["BedroomsAboveGrade"])), bedsBelow: int(num(rec["BedroomsBelowGrade"])),
		baths: int(num(rec["BathroomsTotalInteger"])), size: str(rec["LivingAreaRange"]),
	}
	name := str(rec["StreetName"])
	h.Street = strings.TrimSpace(name + " " + str(rec["StreetSuffix"]))
	h.streetCore = geocode.StreetCore(name)
	h.Full = h.Number + " " + h.Street
	if h.Unit != "" {
		h.Full = h.Unit + "-" + h.Full
	}
	if h.Price <= 0 || h.ListPrice <= 0 || h.Region == "" || h.SubType == "" || h.size == "" ||
		h.beds <= 0 || h.baths <= 0 || h.Number == "" || h.streetCore == "" {
		return Home{}, false
	}
	h.Facts = map[string]any{}
	for _, f := range ShownFacts {
		if v, ok := rec[f]; ok && v != nil && v != "" {
			h.Facts[f] = v
		}
	}
	return h, true
}

func condo(subType string) bool { return strings.Contains(strings.ToLower(subType), "condo") }

// Candidates lists every fair pair among homes, with A the lower-priced one.
func Candidates(homes []Home) []Pair {
	groups := map[string][]Home{}
	for _, h := range homes {
		k := strings.Join([]string{h.Region, h.SubType, h.size, strconv.Itoa(h.beds)}, "|")
		groups[k] = append(groups[k], h)
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys) // map order must not leak into the pick
	var out []Pair
	for _, k := range keys {
		g := groups[k]
		sort.Slice(g, func(i, j int) bool { return g[i].Key < g[j].Key })
		for i := 0; i < len(g); i++ {
			for j := i + 1; j < len(g); j++ {
				if p, ok := fair(g[i], g[j]); ok {
					out = append(out, p)
				}
			}
		}
	}
	return out
}

func fair(x, y Home) (Pair, bool) {
	if x.streetCore == y.streetCore || abs(x.baths-y.baths) > 1 || abs(x.bedsBelow-y.bedsBelow) > 1 {
		return Pair{}, false
	}
	if d := x.soldAt.Sub(y.soldAt); d > MaxSoldApart || -d > MaxSoldApart {
		return Pair{}, false
	}
	lo, hi := x, y
	if lo.Price > hi.Price {
		lo, hi = hi, lo
	}
	gap := (hi.Price - lo.Price) / lo.Price
	lvl := LevelOf(gap)
	if lvl == "" {
		return Pair{}, false
	}
	return Pair{Level: lvl, Gap: math.Round(gap*10000) / 10000, Higher: "b", A: lo, B: hi}, true
}

// Choose picks the week's pairs from the candidates, following Ladder:
// every pair in a different area (district), at most two pairs of one home
// type (MaxPerType), at most two condo pairs and
// at most two pairs in one price band, no home in used or used twice.
// Sides are shuffled so the higher home isn't always B. The same seed and
// candidates give the same week. It returns fewer pairs than the ladder
// when there aren't enough.
func Choose(cands []Pair, used map[string]bool, seed int64) []Pair {
	rng := rand.New(rand.NewSource(seed))
	byLevel := map[Level][]Pair{}
	for _, p := range cands {
		byLevel[p.Level] = append(byLevel[p.Level], p)
	}
	for _, l := range []Level{Easy, Medium, Hard} {
		ps := byLevel[l]
		rng.Shuffle(len(ps), func(i, j int) { ps[i], ps[j] = ps[j], ps[i] })
	}
	taken := map[string]bool{}
	for k := range used {
		taken[k] = true
	}
	areas := map[string]bool{}
	bands := map[int]int{}
	condos := 0
	types := map[string]int{}
	var week []Pair
	for _, lvl := range Ladder {
		for _, p := range byLevel[lvl] {
			if taken[p.A.Key] || taken[p.B.Key] || areas[p.A.Area] {
				continue
			}
			band := Band(p.B.Price)
			if bands[band] >= 2 || types[p.A.SubType] >= MaxPerType || (condo(p.A.SubType) && condos >= 2) {
				continue
			}
			taken[p.A.Key], taken[p.B.Key] = true, true
			areas[p.A.Area] = true
			bands[band]++
			types[p.A.SubType]++
			if condo(p.A.SubType) {
				condos++
			}
			if rng.Intn(2) == 0 {
				p.A, p.B, p.Higher = p.B, p.A, "a"
			}
			p.Pos = len(week) + 1
			week = append(week, p)
			break
		}
	}
	return week
}

// MaxPerType is how many pairs of one home type a week may hold, so a week
// isn't four townhouse pairs.
const MaxPerType = 2

// Band is a price band: under $500K, $500–700K, $700–900K, $900K and up.
func Band(price float64) int {
	switch {
	case price < 500_000:
		return 0
	case price < 700_000:
		return 1
	case price < 900_000:
		return 2
	}
	return 3
}

// Monday is the Monday on or before t, in Toronto, as a date at UTC midnight.
func Monday(t time.Time) time.Time {
	t = t.In(toronto)
	d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	return d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7))
}

var toronto = func() *time.Location {
	l, err := time.LoadLocation("America/Toronto")
	if err != nil {
		return time.FixedZone("EST", -5*3600)
	}
	return l
}()

func no(v any) bool {
	switch b := v.(type) {
	case bool:
		return !b
	case string:
		return strings.EqualFold(b, "false") || strings.EqualFold(b, "N")
	}
	return false
}

func str(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func num(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	}
	return 0
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
