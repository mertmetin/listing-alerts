package vow

import (
	"context"
	"strings"
	"testing"

	"github.com/mertmetin/listing-alerts/internal/reso"
)

func TestValidate(t *testing.T) {
	ok := []Query{
		{Streets: []string{"Bank"}, County: "Ottawa", Status: "Closed", ClosedSince: "2026-06-01", Order: "CloseDate desc"},
		{Regions: []string{"7902 - Bridlewood"}, Order: "ListPrice desc"},
		{Keys: []string{"X12345678"}, Fields: []string{"ListingKey", "PublicRemarks"}},
		{BusinessTypes: []string{"Restaurant", "Cafe"}, County: "Ottawa", PropertyType: "Commercial", IncludeGone: true},
	}
	for _, q := range ok {
		if err := q.Validate(); err != nil {
			t.Errorf("%+v: %v", q, err)
		}
	}
	bad := []Query{
		{},                            // would be the whole mirror
		{Streets: []string{"a"}},      // matches nearly every address
		{Keys: []string{"X1'; drop"}}, //
		{Keys: []string{"X1"}, Fields: []string{"record->>'x'"}},
		{Streets: []string{"Bank"}, ClosedSince: "June"},
		{Streets: []string{"Bank"}, ClosedSince: "2026-13-40"},
		{Streets: []string{"Bank"}, Order: "ListPrice; drop table"},
		{PropertyType: "Commercial"},        // no streets, regions, keys or business types
		{BusinessTypes: []string{""}},       //
		{BusinessTypes: make([]string, 51)}, //
	}
	for _, q := range bad {
		if err := q.Validate(); err == nil {
			t.Errorf("%+v: accepted", q)
		}
	}
}

type fakeMedia struct{ filters []string }

func (f *fakeMedia) Get(_ context.Context, resource string, q reso.Query) ([]map[string]any, error) {
	f.filters = append(f.filters, q.Filter)
	return []map[string]any{
		{"ResourceRecordKey": "X1", "MediaURL": "https://img/x1-m", "ImageSizeDescription": "Medium"},
		{"ResourceRecordKey": "X1", "MediaURL": "https://img/x1-l", "ImageSizeDescription": "Large"},
		{"ResourceRecordKey": "X1", "MediaURL": "https://img/x1-t", "ImageSizeDescription": "Thumbnail"},
		{"ResourceRecordKey": "X2", "MediaURL": "https://img/x2-t", "ImageSizeDescription": "Thumbnail"},
		{"ResourceRecordKey": "X3", "MediaURL": "", "ImageSizeDescription": "Large"},
	}, nil
}

func TestMainPhotoPrefersLarge(t *testing.T) {
	m := &fakeMedia{}
	got, err := Photos{Client: m}.Main(context.Background(), []string{"X1", "X2", "X3"})
	if err != nil {
		t.Fatal(err)
	}
	if got["X1"] != "https://img/x1-l" || got["X2"] != "https://img/x2-t" || len(got) != 2 {
		t.Fatalf("photos = %v", got)
	}
	if len(m.filters) != 1 || !strings.Contains(m.filters[0], "'X1','X2','X3'") || !strings.Contains(m.filters[0], "PreferredPhotoYN eq true") {
		t.Fatalf("filters = %v", m.filters)
	}
	if _, err := (Photos{Client: m}).Main(context.Background(), []string{"X1') or (1 eq 1"}); err == nil {
		t.Fatal("a key that isn't a key reached PropTx")
	}
}
