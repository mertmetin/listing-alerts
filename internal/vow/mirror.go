// Package vow keeps a mirror of the PropTx VOW feed for one area (Ottawa)
// and answers the market reports' questions from it: what sold, leased or is
// for sale on these streets or in these neighbourhoods, and what a home's
// own past listings say.
//
// The reports (mertmetin-site, market-report/report.py) used to ask PropTx
// directly, about 20 seconds a question. The mirror follows the feed the same
// way the pollers and the sold archive do (reso.Source: a baseline by
// ListingKey, then ModificationTimestamp), so a report gets the same records
// PropTx would have sent, from one VOW pipeline.
package vow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mertmetin/listing-alerts/internal/reso"
)

// Fields is what the mirror downloads: what a report reads or filters on.
// Anything not here (private remarks, showing instructions, seller details)
// is never downloaded.
var Fields = []string{
	"ListingKey", "ListingId", "StandardStatus", "MlsStatus", "TransactionType", "PropertyType", "PropertySubType",
	"ListPrice", "ClosePrice", "CloseDate", "PurchaseContractDate", "ListingContractDate",
	"UnparsedAddress", "StreetNumber", "StreetName", "StreetSuffix", "UnitNumber", "City", "CityRegion", "CountyOrParish",
	"BedroomsTotal", "BathroomsTotalInteger", "AssociationFee", "TaxAnnualAmount", "PublicRemarks",
	"InternetEntireListingDisplayYN", "OriginalEntryTimestamp", "ModificationTimestamp",
	// Commercial listings (the restaurant farm, tools/resto_farm): what kind of
	// business, its name, who lists it, and when the listing runs out.
	"BusinessType", "BusinessName", "ListOfficeName", "ExpirationDate", "DaysOnMarket",
}

// Feed is the part of reso.Source the mirror uses.
type Feed interface {
	Fetch(ctx context.Context, cur reso.Cursor, now time.Time) (reso.Page, error)
	Keys(ctx context.Context, filter string) ([]string, error)
}

// Mirror follows the feed into vow_listings.
type Mirror struct {
	Pool     *pgxpool.Pool
	Feed     Feed
	Log      *slog.Logger
	Interval time.Duration // wait between polls once caught up
	// ReconcileEvery is how often active listings are checked against the
	// feed's key list, to catch listings PropTx removed. 0 turns it off.
	ReconcileEvery time.Duration
	Now            func() time.Time

	reconciled time.Time
}

type row struct {
	key, county, status, transaction, region, address string
	closeDate                                         *time.Time
	modified                                          time.Time
	record                                            []byte
}

func str(r map[string]any, k string) string {
	s, _ := r[k].(string)
	return s
}

func prepare(recs []map[string]any) []row {
	out := make([]row, 0, len(recs))
	for _, r := range recs {
		key := str(r, "ListingKey")
		mod, err := time.Parse(time.RFC3339Nano, str(r, "ModificationTimestamp"))
		if key == "" || err != nil {
			continue
		}
		rec, err := json.Marshal(r)
		if err != nil {
			continue
		}
		x := row{
			key: key, county: str(r, "CountyOrParish"), status: str(r, "StandardStatus"),
			transaction: str(r, "TransactionType"), region: str(r, "CityRegion"),
			address: strings.ToLower(str(r, "UnparsedAddress")), modified: mod.UTC(), record: rec,
		}
		if d := str(r, "CloseDate"); len(d) >= 10 {
			if t, err := time.Parse("2006-01-02", d[:10]); err == nil {
				x.closeDate = &t
			}
		}
		out = append(out, x)
	}
	return out
}

// commit upserts rows and saves the cursor in one transaction. An older
// version never replaces a newer one, so overlap re-reads are harmless.
func (m *Mirror) commit(ctx context.Context, rows []row, cur reso.Cursor) (int, error) {
	c, err := json.Marshal(cur)
	if err != nil {
		return 0, err
	}
	changed := 0
	err = pgx.BeginFunc(ctx, m.Pool, func(tx pgx.Tx) error {
		for _, r := range rows {
			tag, err := tx.Exec(ctx, `
				INSERT INTO vow_listings (listing_key, county, standard_status, transaction, city_region, address,
					close_date, modified_at, record)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
				ON CONFLICT (listing_key) DO UPDATE SET county = EXCLUDED.county,
					standard_status = EXCLUDED.standard_status, transaction = EXCLUDED.transaction,
					city_region = EXCLUDED.city_region, address = EXCLUDED.address, close_date = EXCLUDED.close_date,
					modified_at = EXCLUDED.modified_at, record = EXCLUDED.record, gone = false, gone_at = NULL, updated_at = now()
				WHERE vow_listings.modified_at <= EXCLUDED.modified_at`,
				r.key, r.county, r.status, r.transaction, r.region, r.address, r.closeDate, r.modified, r.record)
			if err != nil {
				return fmt.Errorf("store %s: %w", r.key, err)
			}
			changed += int(tag.RowsAffected())
		}
		_, err := tx.Exec(ctx, `INSERT INTO vow_state (k, v) VALUES ('cursor', $1)
			ON CONFLICT (k) DO UPDATE SET v = EXCLUDED.v`, string(c))
		return err
	})
	return changed, err
}

// Cursor loads the saved position (zero when none: start the baseline).
func (m *Mirror) Cursor(ctx context.Context) (reso.Cursor, error) {
	var v string
	err := m.Pool.QueryRow(ctx, `SELECT v FROM vow_state WHERE k = 'cursor'`).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return reso.Cursor{}, nil
	}
	if err != nil {
		return reso.Cursor{}, err
	}
	var c reso.Cursor
	return c, json.Unmarshal([]byte(v), &c)
}

// Step fetches and stores one page. more is true when the next page should
// be fetched right away; caughtUp when the mirror is past its baseline.
func (m *Mirror) Step(ctx context.Context) (more, caughtUp bool, err error) {
	cur, err := m.Cursor(ctx)
	if err != nil {
		return false, false, fmt.Errorf("load cursor: %w", err)
	}
	page, err := m.Feed.Fetch(ctx, cur, m.Now())
	if err != nil {
		return false, false, fmt.Errorf("fetch: %w", err)
	}
	n, err := m.commit(ctx, prepare(page.Records), page.Next)
	if err != nil {
		return false, false, err
	}
	if len(page.Records) > 0 || page.Next.Phase != cur.Phase {
		m.Log.Info("vow mirror", "phase", cur.Phase, "read", len(page.Records), "stored", n, "next_phase", page.Next.Phase)
	}
	return page.More, page.Next.Phase == reso.Incremental, nil
}

// MinKeepFraction: a key list this much shorter than the mirror's active
// listings is taken for a feed problem, not a mass removal.
const MinKeepFraction = 0.5

// ReconcileStatuses are the listings Reconcile checks against the feed.
// Residential sales and expiries arrive as changes, but PropTx's VOW feed
// keeps no closed or expired commercial listings: those just disappear,
// conditional sales included. gone_at is when the mirror noticed.
var ReconcileStatuses = []string{"Active", "Active Under Contract"}

// Reconcile marks listings the feed no longer lists as gone. A sale or
// expiry normally arrives as a change; this is for listings that just
// disappear (commercial ones always do).
func (m *Mirror) Reconcile(ctx context.Context) (int, error) {
	started := m.Now().UTC()
	conds := make([]string, len(ReconcileStatuses))
	for i, s := range ReconcileStatuses {
		conds[i] = "StandardStatus eq " + reso.Quote(s)
	}
	keys, err := m.Feed.Keys(ctx, strings.Join(conds, " or "))
	if err != nil {
		return 0, fmt.Errorf("active keys: %w", err)
	}
	var have int
	if err := m.Pool.QueryRow(ctx, `SELECT count(*) FROM vow_listings WHERE standard_status = ANY($1) AND NOT gone`,
		ReconcileStatuses).Scan(&have); err != nil {
		return 0, err
	}
	if float64(len(keys)) < MinKeepFraction*float64(have) {
		return 0, fmt.Errorf("feed lists %d active listings, mirror has %d: not reconciling", len(keys), have)
	}
	// Rows changed since the key list was read are left for the next round.
	tag, err := m.Pool.Exec(ctx, `
		UPDATE vow_listings SET gone = true, gone_at = now(), updated_at = now()
		 WHERE standard_status = ANY($3) AND NOT gone AND updated_at < $2 AND NOT (listing_key = ANY($1))`,
		keys, started, ReconcileStatuses)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// Run polls until ctx ends. Errors are logged and retried after a pause.
func (m *Mirror) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		more, caughtUp, err := m.Step(ctx)
		wait := m.Interval
		switch {
		case err != nil:
			var se *reso.StatusError
			if errors.As(err, &se) && se.Unauthorized() {
				return err // a bad token will not fix itself
			}
			m.Log.Error("vow mirror step failed", "err", err)
			wait = 30 * time.Second
		case more:
			continue
		case caughtUp && m.ReconcileEvery > 0 && m.Now().Sub(m.reconciled) >= m.ReconcileEvery:
			m.reconciled = m.Now()
			if n, err := m.Reconcile(ctx); err != nil {
				m.Log.Error("vow mirror reconcile failed", "err", err)
			} else if n > 0 {
				m.Log.Info("vow mirror reconcile", "gone", n)
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
	return ctx.Err()
}
