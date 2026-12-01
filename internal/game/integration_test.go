//go:build integration

package game

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mertmetin/listing-alerts/internal/db"
)

func isolated(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	schema := fmt.Sprintf("itest_game_%d", time.Now().UnixNano())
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

func TestPickSaveGet(t *testing.T) {
	ctx := context.Background()
	pool := isolated(t)
	week := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	areas := []string{"Orleans", "Kanata", "Barrhaven", "Nepean", "Stittsville"}
	for i, area := range areas {
		for j, gap := range []float64{0.10, 0.06, 0.04} {
			for k, price := range []float64{600000 + float64(i*5000+j*1000), 0} {
				if k == 1 {
					price = (600000 + float64(i*5000+j*1000)) * (1 + gap)
				}
				r := rec(area, fmt.Sprintf("%d - %s", i, area), "Detached", fmt.Sprintf("%s%d%d", area, j, k), 3, 2)
				raw, _ := json.Marshal(r)
				on := week.AddDate(0, -3, k*5)
				if _, err := pool.Exec(ctx, `INSERT INTO sold_listings (listing_key, county, mls_status, close_price,
					contract_date, modified_at, record) VALUES ($1, 'Ottawa', 'Sold', $2, $3, now(), $4)`,
					fmt.Sprintf("%s-%d-%d", area, j, k), price, on, raw); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	// Too recent: must not be used.
	raw, _ := json.Marshal(rec("Vanier", "1 - Vanier", "Detached", "Fresh", 3, 2))
	pool.Exec(ctx, `INSERT INTO sold_listings (listing_key, county, mls_status, close_price, contract_date, modified_at, record)
		VALUES ('FRESH', 'Ottawa', 'Sold', 600000, $1, now(), $2)`, week.AddDate(0, 0, -10), raw)

	st := Store{Pool: pool, County: "Ottawa"}
	homes, err := st.Homes(ctx, week)
	if err != nil {
		t.Fatal(err)
	}
	if len(homes) != 30 {
		t.Fatalf("%d homes, want 30 (the fresh sale left out)", len(homes))
	}
	pairs := Choose(Candidates(homes), nil, 7)
	if len(pairs) != 5 {
		t.Fatalf("picked %d", len(pairs))
	}
	if err := st.Save(ctx, week, 7, pairs, false); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(ctx, week, 7, pairs, false); !errors.Is(err, ErrExists) {
		t.Fatalf("second save: %v", err)
	}
	used, err := st.Used(ctx)
	if err != nil || len(used) != 10 {
		t.Fatalf("used %d %v", len(used), err)
	}

	// Not open on the Sunday before; open on the Monday.
	if w, err := st.Get(ctx, nil, week.Add(-time.Hour)); err != nil || w != nil {
		t.Fatalf("unopened week served: %v %v", w, err)
	}
	monday := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	w, err := st.Get(ctx, nil, monday)
	if err != nil || w == nil || w.Week != "2026-12-07" || len(w.Pairs) != 5 {
		t.Fatalf("current: %+v %v", w, err)
	}
	p := w.Pairs[0]
	if p.Pos != 1 || p.Level != Easy || p.A.Price == 0 || p.A.Full == "" || p.AIPick != "" {
		t.Fatalf("pair 1: %+v", p)
	}
	if got, err := st.Get(ctx, &week, monday); err != nil || got == nil {
		t.Fatalf("by week: %v %v", got, err)
	}
	// Replace frees the week's homes and stores the new pick.
	if err := st.Save(ctx, week, 8, pairs[:1], true); err != nil {
		t.Fatal(err)
	}
	if used, _ := st.Used(ctx); len(used) != 2 {
		t.Fatalf("after replace: %d used", len(used))
	}
}
