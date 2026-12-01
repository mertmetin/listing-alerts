package game

import (
	"fmt"
	"testing"
	"time"
)

var day0 = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

func rec(area, region, subType, street string, beds, baths int) map[string]any {
	return map[string]any{
		"City": area, "CityRegion": region, "PropertySubType": subType,
		"StreetNumber": "12", "StreetName": street, "StreetSuffix": "St",
		"ListPrice": 600000.0, "DaysOnMarket": 9.0, "LivingAreaRange": "1500-2000",
		"BedroomsAboveGrade": float64(beds), "BathroomsTotalInteger": float64(baths),
		"InternetEntireListingDisplayYN": true, "InternetAddressDisplayYN": true,
		"PublicRemarks": "gorgeous", "TaxAnnualAmount": 4200.0,
	}
}

func home(t *testing.T, key string, price float64, daysLater int, r map[string]any) Home {
	t.Helper()
	h, ok := FromRecord(key, price, day0.AddDate(0, 0, daysLater), r)
	if !ok {
		t.Fatalf("%s not usable", key)
	}
	return h
}

func TestFromRecord(t *testing.T) {
	r := rec("Barrhaven", "7706 - Longfields", "Att/Row/Townhouse", "Maple", 3, 3)
	r["UnitNumber"] = "4"
	h := home(t, "X1", 640000, 0, r)
	if h.Full != "4-12 Maple St" || h.Street != "Maple St" || h.Sold != "2026-06-01" || h.DOM != 9 {
		t.Fatalf("home: %+v", h)
	}
	if _, ok := h.Facts["PublicRemarks"]; ok {
		t.Fatal("remarks would give the answer away")
	}
	if _, ok := h.Facts["TaxAnnualAmount"]; ok {
		t.Fatal("tax would give the answer away")
	}
	for _, k := range []string{"InternetEntireListingDisplayYN", "InternetAddressDisplayYN"} {
		r := rec("Barrhaven", "7706 - Longfields", "Detached", "Maple", 3, 3)
		r[k] = false
		if _, ok := FromRecord("X2", 1, day0, r); ok {
			t.Fatalf("%s=false was used", k)
		}
	}
	r = rec("Barrhaven", "7706 - Longfields", "Detached", "Maple", 3, 3)
	delete(r, "LivingAreaRange")
	if _, ok := FromRecord("X3", 1, day0, r); ok {
		t.Fatal("no size: can't make a fair pair")
	}
}

func TestLevelOf(t *testing.T) {
	for gap, want := range map[float64]Level{0.02: "", 0.03: Hard, 0.049: Hard, 0.05: Medium, 0.079: Medium,
		0.08: Easy, 0.12: Easy, 0.13: ""} {
		if got := LevelOf(gap); got != want {
			t.Errorf("LevelOf(%v) = %q, want %q", gap, got, want)
		}
	}
}

func TestCandidatesRules(t *testing.T) {
	base := func(street string) map[string]any {
		return rec("Kanata", "9007 - Bridlewood", "Detached", street, 4, 3)
	}
	a := home(t, "A", 800000, 0, base("Oak"))
	b := home(t, "B", 860000, 10, base("Elm")) // 7.5%: medium
	sameStreet := home(t, "C", 860000, 10, base("Oak"))
	tooBig := home(t, "D", 1000000, 10, base("Pine"))   // 25%
	tooLate := home(t, "E", 860000, 120, base("Birch")) // sold 4 months apart
	otherType := home(t, "F", 860000, 10, rec("Kanata", "9007 - Bridlewood", "Semi-Detached", "Ash", 4, 3))
	moreBeds := home(t, "G", 860000, 10, rec("Kanata", "9007 - Bridlewood", "Detached", "Fir", 5, 3))
	got := Candidates([]Home{a, b, sameStreet, tooBig, tooLate, otherType, moreBeds})
	if len(got) != 1 || got[0].A.Key != "A" || got[0].B.Key != "B" {
		t.Fatalf("want only A-B, got %+v", got)
	}
	if p := got[0]; p.Level != Medium || p.Higher != "b" || p.Gap != 0.075 {
		t.Fatalf("A-B: %+v", p)
	}
}

// world makes, per area, one easy, one medium and one hard pair.
func world(t *testing.T, areas []string, subType string, price float64) []Home {
	var hs []Home
	for i, area := range areas {
		region := fmt.Sprintf("%d - %s", 1000+i, area)
		for j, gap := range []float64{0.10, 0.06, 0.04} {
			lo := price + float64(j)*1000
			s := fmt.Sprintf("%s-%d", area, j)
			hs = append(hs,
				home(t, s+"-lo", lo, 0, rec(area, region, subType, s+"a", 3, 2)),
				home(t, s+"-hi", lo*(1+gap), 5, rec(area, region, subType, s+"b", 3, 2)))
		}
	}
	return hs
}

func TestChooseLadderAndLimits(t *testing.T) {
	var hs []Home
	hs = append(hs, world(t, []string{"Orleans", "Kanata", "Barrhaven"}, "Detached", 650000)...)      // band 1
	hs = append(hs, world(t, []string{"Nepean", "Vanier", "Westboro"}, "Condo Apartment", 420000)...) // band 0
	hs = append(hs, world(t, []string{"Stittsville", "Riverside"}, "Semi-Detached", 950000)...)       // band 3
	cands := Candidates(hs)
	week := Choose(cands, map[string]bool{"Kanata-0-lo": true}, 42)
	if len(week) != len(Ladder) {
		t.Fatalf("picked %d pairs", len(week))
	}
	areas, bands, types, condos := map[string]bool{}, map[int]int{}, map[string]int{}, 0
	sawA := false
	for i, p := range week {
		if p.Pos != i+1 || p.Level != Ladder[i] {
			t.Fatalf("pair %d: pos %d level %s", i, p.Pos, p.Level)
		}
		if areas[p.A.Area] {
			t.Fatalf("area %s twice", p.A.Area)
		}
		areas[p.A.Area] = true
		hi, lo := p.B, p.A
		if p.Higher == "a" {
			hi, lo = p.A, p.B
			sawA = true
		}
		if hi.Price <= lo.Price {
			t.Fatalf("pair %d: higher is wrong", p.Pos)
		}
		if p.A.Key == "Kanata-0-lo" || p.B.Key == "Kanata-0-lo" {
			t.Fatal("used home picked again")
		}
		bands[Band(hi.Price)]++
		types[p.A.SubType]++
		if condo(p.A.SubType) {
			condos++
		}
	}
	for b, n := range bands {
		if n > 2 {
			t.Fatalf("band %d has %d pairs", b, n)
		}
	}
	for ty, n := range types {
		if n > MaxPerType {
			t.Fatalf("%s has %d pairs", ty, n)
		}
	}
	if condos > 2 {
		t.Fatalf("%d condo pairs", condos)
	}
	if !sawA {
		t.Log("note: higher was always B with this seed")
	}
	again := Choose(cands, map[string]bool{"Kanata-0-lo": true}, 42)
	for i := range week {
		if week[i].A.Key != again[i].A.Key || week[i].B.Key != again[i].B.Key {
			t.Fatal("same seed, different week")
		}
	}
}

func TestChooseShortWhenNotEnough(t *testing.T) {
	week := Choose(Candidates(world(t, []string{"Orleans"}, "Detached", 650000)), nil, 1)
	if len(week) != 1 { // one area: only the first easy pair fits
		t.Fatalf("picked %d", len(week))
	}
}

func TestMonday(t *testing.T) {
	// Sunday 11 PM in Toronto is still the week of the previous Monday,
	// though it's Monday in UTC.
	sun := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
	if got := Monday(sun).Format("2006-01-02"); got != "2026-11-30" {
		t.Fatalf("Monday = %s", got)
	}
	if got := Monday(time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)).Format("2006-01-02"); got != "2026-12-07" {
		t.Fatalf("Monday = %s", got)
	}
}

func TestChooseCapsHomeType(t *testing.T) {
	// Five areas of townhouses and two of semis: only two townhouse pairs fit.
	var hs []Home
	hs = append(hs, world(t, []string{"Orleans", "Kanata", "Barrhaven", "Riverside", "Findlay Creek"}, "Att/Row/Townhouse", 450000)...)
	hs = append(hs, world(t, []string{"Nepean", "Vanier"}, "Semi-Detached", 680000)...)
	hs = append(hs, world(t, []string{"Stittsville"}, "Detached", 950000)...)
	week := Choose(Candidates(hs), nil, 3)
	n := 0
	for _, p := range week {
		if p.A.SubType == "Att/Row/Townhouse" {
			n++
		}
	}
	if n > MaxPerType || len(week) != len(Ladder) {
		t.Fatalf("%d townhouse pairs in %d", n, len(week))
	}
}
