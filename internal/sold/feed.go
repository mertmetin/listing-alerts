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
