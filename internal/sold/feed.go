package sold

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Sale is one archived sale as the sold feed serves it to VOW sites: the
// sale itself plus the listing record (the hub fields and the sale fields,
// minus the valuation-only extras).
type Sale struct {
	Seq          int64          `json:"seq"`
	Key          string         `json:"key"`
	County       string         `json:"county"`
	MlsStatus    string         `json:"mls_status"`
	ClosePrice   *float64       `json:"close_price"`
	ContractDate *string        `json:"contract_date"` // YYYY-MM-DD the sale went firm
	CloseDate    *string        `json:"close_date"`    // YYYY-MM-DD closing day
	ModifiedAt   time.Time      `json:"modified_at"`
	Lat          *float64       `json:"lat"`
	Lng          *float64       `json:"lng"`
	Record       map[string]any `json:"record"`
}

// valuationOnly are archive fields kept for research that the sites don't need.
var valuationOnly = []string{"FoundationDetails", "HeatSource", "CentralVacuumYN", "LotSizeSource", "PriceChangeTimestamp", "PriorMlsStatus"}

// Sales serves the sold feed.
type Sales struct {
	Pool *pgxpool.Pool
}

// Changes returns sales with seq > after, oldest change first.
func (s Sales) Changes(ctx context.Context, after int64, limit int) ([]Sale, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT seq, listing_key, county, mls_status, close_price::float8, contract_date::text, close_date::text,
		       modified_at, lat, lng, record
		  FROM sold_listings WHERE seq > $1 ORDER BY seq LIMIT $2`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Sale{}
	for rows.Next() {
		var x Sale
		var rec []byte
		if err := rows.Scan(&x.Seq, &x.Key, &x.County, &x.MlsStatus, &x.ClosePrice, &x.ContractDate, &x.CloseDate,
			&x.ModifiedAt, &x.Lat, &x.Lng, &rec); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(rec, &x.Record)
		for _, f := range valuationOnly {
			delete(x.Record, f)
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// Get returns the archived sales among keys (at most 100), keyed by
// listing key. A key that isn't in the archive is simply absent.
func (s Sales) Get(ctx context.Context, keys []string) (map[string]Sale, error) {
	out := map[string]Sale{}
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT seq, listing_key, county, mls_status, close_price::float8, contract_date::text, close_date::text,
		       modified_at, lat, lng, record
		  FROM sold_listings WHERE listing_key = ANY($1)`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var x Sale
		var rec []byte
		if err := rows.Scan(&x.Seq, &x.Key, &x.County, &x.MlsStatus, &x.ClosePrice, &x.ContractDate, &x.CloseDate,
			&x.ModifiedAt, &x.Lat, &x.Lng, &rec); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(rec, &x.Record)
		for _, f := range valuationOnly {
			delete(x.Record, f)
		}
		out[x.Key] = x
	}
	return out, rows.Err()
}

// OffMarket is one for-sale listing that ended without selling (expired,
// terminated or suspended), as the off-market feed serves it to VOW sites.
type OffMarket struct {
	Seq               int64          `json:"seq"`
	Key               string         `json:"key"`
	County            string         `json:"county"`
	StandardStatus    string         `json:"standard_status"` // Expired, Cancelled, Withdrawn
	MlsStatus         string         `json:"mls_status"`      // Expired, Terminated, Suspended
	ListPrice         *float64       `json:"list_price"`
	OriginalListPrice *float64       `json:"original_list_price"`
	ListDate          *string        `json:"list_date"`       // YYYY-MM-DD
	OffMarketDate     *string        `json:"off_market_date"` // YYYY-MM-DD
	DaysOnMarket      *int           `json:"days_on_market"`
	ModifiedAt        time.Time      `json:"modified_at"`
	Lat               *float64       `json:"lat"`
	Lng               *float64       `json:"lng"`
	Record            map[string]any `json:"record"`
}

// OffMarketChanges returns off-market listings with seq > after, oldest change first.
func (s Sales) OffMarketChanges(ctx context.Context, after int64, limit int) ([]OffMarket, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT seq, listing_key, county, standard_status, mls_status, list_price::float8, original_list_price::float8,
		       list_date::text, off_market_date::text, days_on_market, modified_at, lat, lng, record
		  FROM offmarket_listings WHERE seq > $1 ORDER BY seq LIMIT $2`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OffMarket{}
	for rows.Next() {
		var x OffMarket
		var rec []byte
		if err := rows.Scan(&x.Seq, &x.Key, &x.County, &x.StandardStatus, &x.MlsStatus, &x.ListPrice, &x.OriginalListPrice,
			&x.ListDate, &x.OffMarketDate, &x.DaysOnMarket, &x.ModifiedAt, &x.Lat, &x.Lng, &rec); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(rec, &x.Record)
		for _, f := range valuationOnly {
			delete(x.Record, f)
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// HistorySource is the feed whose status and price changes listing_history
// keeps (ingest.HistorySource): VOW, the only one with the full lifecycle.
const HistorySource = "vow"

// Event is one status or price change of a listing, as the VOW poller saw it.
type Event struct {
	Seq            int64     `json:"seq"`
	Key            string    `json:"key"`
	At             time.Time `json:"at"` // the record's ModificationTimestamp
	StandardStatus string    `json:"standard_status"`
	MlsStatus      string    `json:"mls_status"`
	ListPrice      *float64  `json:"list_price"`
}

// HistoryChanges returns listing-history rows with seq > after, oldest first.
// Only for-sale listings: a row whose listing is known to be a lease is left out.
func (s Sales) HistoryChanges(ctx context.Context, after int64, limit int) ([]Event, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT h.seq, h.listing_key, h.at, h.standard_status, h.mls_status, h.list_price::float8
		  FROM listing_history h
		  LEFT JOIN source_listings l ON l.source = h.source AND l.listing_key = h.listing_key
		 WHERE h.seq > $1 AND h.source = $2
		   AND COALESCE(l.listing->>'transaction_type', 'For Sale') = 'For Sale'
		 ORDER BY h.seq LIMIT $3`, after, HistorySource, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var x Event
		if err := rows.Scan(&x.Seq, &x.Key, &x.At, &x.StandardStatus, &x.MlsStatus, &x.ListPrice); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}
