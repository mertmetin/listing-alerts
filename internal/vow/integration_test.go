//go:build integration

package vow

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mertmetin/listing-alerts/internal/db"
	"github.com/mertmetin/listing-alerts/internal/reso"
)

func isolated(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	schema := fmt.Sprintf("itest_vow_%d", time.Now().UnixNano())
	admin, err := pgxpool.New(ctx, os.Getenv("POSTGRES_URL"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	cfg, _ := pgxpool.ParseConfig(os.Getenv("POSTGRES_URL"))
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		admin.Close()
	})
	return pool
}

type feed struct {
	p    []reso.Page
	keys []string
}

func (f *feed) Fetch(context.Context, reso.Cursor, time.Time) (reso.Page, error) {
	if len(f.p) == 0 {
		return reso.Page{Next: reso.Cursor{Phase: reso.Incremental}}, nil
	}
	p := f.p[0]
	f.p = f.p[1:]
	return p, nil
}

func (f *feed) Keys(context.Context, string) ([]string, error) { return f.keys, nil }

func rec(key, mod, status, tx, addr string, extra map[string]any) map[string]any {
	r := map[string]any{"ListingKey": key, "ModificationTimestamp": mod, "StandardStatus": status, "TransactionType": tx,
		"UnparsedAddress": addr, "CountyOrParish": "Ottawa", "CityRegion": "7902 - Bridlewood"}
	for k, v := range extra {
		r[k] = v
	}
	return r
}

func keysOf(rows []map[string]any) string {
	var out []string
	for _, r := range rows {
		out = append(out, r["ListingKey"].(string))
	}
	return strings.Join(out, ",")
}

func TestMirrorAndSearch(t *testing.T) {
	ctx := context.Background()
	pool := isolated(t)
	st := Store{Pool: pool}
	if ready, err := st.Ready(ctx); err != nil || ready {
		t.Fatalf("empty mirror ready = %v, %v", ready, err)
	}
	inc := reso.Cursor{Phase: reso.Incremental, TS: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	f := &feed{p: []reso.Page{
		{Records: []map[string]any{
			rec("S1", "2026-11-01T00:00:00Z", "Closed", "For Sale", "12 Bank Street, Ottawa, ON", map[string]any{"CloseDate": "2026-10-15", "ClosePrice": 700000.0, "PublicRemarks": "Bright."}),
			rec("S2", "2026-11-01T00:00:00Z", "Closed", "For Sale", "40 Bankfield Road, Ottawa, ON", map[string]any{"CloseDate": "2026-11-20", "ClosePrice": 900000.0}),
			rec("S3", "2026-11-01T00:00:00Z", "Closed", "For Sale", "9 Elm Street, Ottawa, ON", map[string]any{"CloseDate": "2025-01-10"}),
			rec("L1", "2026-11-01T00:00:00Z", "Closed", "For Lease", "14 Bank Street, Ottawa, ON", map[string]any{"CloseDate": "2026-11-01", "ClosePrice": 2400.0}),
			rec("A1", "2026-11-01T00:00:00Z", "Active", "For Sale", "16 BANK Street, Ottawa, ON", map[string]any{"ListPrice": 650000.0}),
			rec("A2", "2026-11-01T00:00:00Z", "Active", "For Sale", "18 Bank Street, Ottawa, ON", map[string]any{"ListPrice": 800000.0}),
			rec("T1", "2026-11-01T00:00:00Z", "Closed", "For Sale", "12 Bank Street, Toronto, ON", map[string]any{"CloseDate": "2026-11-01", "CountyOrParish": "Toronto"}),
		}, Next: inc},
		// A1 sells; a stale re-read of S1 must not win.
		{Records: []map[string]any{
			rec("A1", "2026-12-01T00:00:00Z", "Closed", "For Sale", "16 Bank Street, Ottawa, ON", map[string]any{"CloseDate": "2026-12-01", "ClosePrice": 640000.0}),
			rec("S1", "2026-10-01T00:00:00Z", "Closed", "For Sale", "12 Bank Street, Ottawa, ON", map[string]any{"CloseDate": "2026-10-15", "ClosePrice": 1.0}),
		}, Next: inc},
	}}
	m := &Mirror{Pool: pool, Feed: f, Now: time.Now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for i := 0; i < 2; i++ {
		if _, _, err := m.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if ready, err := st.Ready(ctx); err != nil || !ready {
		t.Fatalf("ready = %v, %v", ready, err)
	}

	sold := Query{Streets: []string{"bank"}, County: "Ottawa", Status: "Closed", Transaction: "For Sale",
		ClosedSince: "2026-06-01", Order: "CloseDate desc"}
	got, cut, err := st.Search(ctx, sold)
	if err != nil || cut || keysOf(got) != "A1,S2,S1" {
		t.Fatalf("sold on Bank = %s, %v, %v", keysOf(got), cut, err)
	}
	if got[2]["ClosePrice"] != 700000.0 {
		t.Fatalf("stale re-read replaced S1: %v", got[2])
	}
	if got, _, _ := st.Search(ctx, Query{Streets: []string{"Bank"}, Status: "Closed", Transaction: "For Lease"}); keysOf(got) != "L1" {
		t.Fatalf("leased = %s", keysOf(got))
	}
	if got, _, _ := st.Search(ctx, Query{Regions: []string{"7902 - Bridlewood"}, Status: "Active", Order: "ListPrice desc"}); keysOf(got) != "A2" {
		t.Fatalf("active in region = %s", keysOf(got))
	}
	// "%" and "_" in a street are text, not wildcards.
	if got, _, _ := st.Search(ctx, Query{Streets: []string{"b_nk", "%%"}}); len(got) != 0 {
		t.Fatalf("wildcards matched: %s", keysOf(got))
	}
	got, _, _ = st.Search(ctx, Query{Keys: []string{"S1", "S3", "nope"}, Fields: []string{"ListingKey", "PublicRemarks"}})
	if keysOf(got) != "S1,S3" || got[0]["PublicRemarks"] != "Bright." || len(got[0]) != 2 || len(got[1]) != 1 {
		t.Fatalf("by key = %v", got)
	}

	// PropTx drops A2 without a change record: reconcile hides it.
	f.keys = []string{"other"}
	pool.Exec(ctx, `UPDATE vow_listings SET updated_at = now() - interval '1 hour'`)
	if n, err := m.Reconcile(ctx); err != nil || n != 1 {
		t.Fatalf("reconcile = %d, %v", n, err)
	}
	if got, _, _ := st.Search(ctx, Query{Streets: []string{"Bank"}, Status: "Active"}); len(got) != 0 {
		t.Fatalf("gone listing still served: %s", keysOf(got))
	}
	// Commercial: restaurants by business type; a conditional sale that
	// vanishes (PropTx keeps no closed commercial) is gone too, with a date.
	f.p = []reso.Page{{Records: []map[string]any{
		rec("C1", "2026-12-02T00:00:00Z", "Active", "For Sale", "3940 Innes Road, Ottawa, ON", map[string]any{"PropertyType": "Commercial", "BusinessType": []any{"Restaurant"}}),
		rec("C2", "2026-12-02T00:00:00Z", "Active Under Contract", "For Sale", "2200 Montreal Road, Ottawa, ON", map[string]any{"PropertyType": "Commercial", "BusinessType": []any{"Cafe"}}),
		rec("C3", "2026-12-02T00:00:00Z", "Active", "For Sale", "1 Office Park, Ottawa, ON", map[string]any{"PropertyType": "Commercial", "BusinessType": []any{"Professional Office"}}),
	}, Next: inc}}
	if _, _, err := m.Step(ctx); err != nil {
		t.Fatal(err)
	}
	food := Query{BusinessTypes: []string{"Restaurant", "Cafe"}, PropertyType: "Commercial", IncludeGone: true}
	if got, _, _ := st.Search(ctx, food); keysOf(got) != "C1,C2" || got[0]["_gone"] != false {
		t.Fatalf("food = %v", got)
	}
	pool.Exec(ctx, `UPDATE vow_listings SET updated_at = now() - interval '1 hour'`)
	f.keys = []string{"C1", "C3", "x1", "x2"}
	if _, err := m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	got, _, _ = st.Search(ctx, food)
	if keysOf(got) != "C1,C2" || got[1]["_gone"] != true || got[1]["_gone_at"] == nil {
		t.Fatalf("vanished conditional = %v", got)
	}
	if got, _, _ := st.Search(ctx, Query{BusinessTypes: []string{"Cafe"}}); len(got) != 0 {
		t.Fatalf("gone listing served without include_gone: %s", keysOf(got))
	}

	// An empty key list is a feed problem, not every listing gone.
	pool.Exec(ctx, `UPDATE vow_listings SET gone = false`)
	f.keys = nil
	if _, err := m.Reconcile(ctx); err == nil {
		t.Fatal("reconciled against an empty key list")
	}
}
