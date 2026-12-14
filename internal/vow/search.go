package vow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mertmetin/listing-alerts/internal/reso"
)

// Query is one question a report asks. Every set part must hold (they are
// and-ed); Streets, Regions and Keys each match any of their values.
type Query struct {
	// Streets: the address contains any of these, upper or lower case alike
	// (PropTx's contains(UnparsedAddress,'…') does the same).
	Streets []string `json:"streets,omitempty"`
	// Regions: CityRegion is one of these (the neighbourhood, exact).
	Regions []string `json:"regions,omitempty"`
	// Keys: ListingKey is one of these.
	Keys []string `json:"keys,omitempty"`
	// County, Status and Transaction are exact: "Ottawa", "Closed", "For Lease".
	County      string `json:"county,omitempty"`
	Status      string `json:"status,omitempty"`
	Transaction string `json:"transaction,omitempty"`
	// PropertyType is exact: "Commercial", "Residential Freehold", ...
	PropertyType string `json:"property_type,omitempty"`
	// BusinessTypes: the listing's BusinessType list holds any of these
	// ("Restaurant", "Cafe", ...). Commercial listings only have one.
	BusinessTypes []string `json:"business_types,omitempty"`
	// IncludeGone also returns listings PropTx stopped sending (commercial
	// listings that expired, ended or sold), each with "_gone": true and
	// "_gone_at" (RFC 3339). Without it they are left out.
	IncludeGone bool `json:"include_gone,omitempty"`
	// ClosedSince: CloseDate on or after this day (YYYY-MM-DD).
	ClosedSince string `json:"closed_since,omitempty"`
	// Order is one of Orders; empty is by ListingKey.
	Order string `json:"order,omitempty"`
	// Fields limits each record to these RESO fields; empty is all of them.
	Fields []string `json:"fields,omitempty"`
}

// Orders are the sort orders a report uses, by the RESO name. Ties go by
// ListingKey so the same question always gets the same answer. Listings
// without the value come last, as they do from PropTx.
var Orders = map[string]string{
	"":                         "listing_key",
	"CloseDate desc":           "close_date DESC NULLS LAST, listing_key",
	"ListPrice desc":           "(record->>'ListPrice')::numeric DESC NULLS LAST, listing_key",
	"ListingContractDate desc": "record->>'ListingContractDate' DESC NULLS LAST, listing_key",
}

// MaxRows is the most one search returns. A report's questions are a few
// streets or a neighbourhood, far below this; Truncated says when it was hit.
const MaxRows = 5000

var (
	keyRe   = regexp.MustCompile(`^[A-Za-z0-9-]{1,40}$`)
	fieldRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,60}$`)
	dayRe   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

// Validate reports what is wrong with q, in words a caller can act on.
func (q Query) Validate() error {
	if len(q.Streets)+len(q.Regions)+len(q.Keys)+len(q.BusinessTypes) == 0 {
		return errors.New("give streets, regions, keys or business_types")
	}
	if len(q.BusinessTypes) > 50 {
		return errors.New("at most 50 business_types")
	}
	for _, b := range q.BusinessTypes {
		if b == "" || len(b) > 60 {
			return errors.New("each business type must be 1 to 60 characters")
		}
	}
	if len(q.PropertyType) > 60 {
		return errors.New("property_type is at most 60 characters")
	}
	if len(q.Streets) > 100 || len(q.Regions) > 100 || len(q.Keys) > 500 {
		return errors.New("at most 100 streets, 100 regions and 500 keys")
	}
	for _, s := range q.Streets {
		if n := len(strings.TrimSpace(s)); n < 2 || n > 80 {
			return errors.New("each street must be 2 to 80 characters")
		}
	}
	for _, s := range q.Regions {
		if s == "" || len(s) > 120 {
			return errors.New("each region must be 1 to 120 characters")
		}
	}
	for _, k := range q.Keys {
		if !keyRe.MatchString(k) {
			return errors.New("keys must be letters, digits and dashes")
		}
	}
	for _, f := range q.Fields {
		if !fieldRe.MatchString(f) {
			return errors.New("fields must be RESO field names")
		}
	}
	if q.ClosedSince != "" {
		if !dayRe.MatchString(q.ClosedSince) {
			return errors.New("closed_since must be YYYY-MM-DD")
		}
		if _, err := time.Parse("2006-01-02", q.ClosedSince); err != nil {
			return errors.New("closed_since must be YYYY-MM-DD")
		}
	}
	if _, ok := Orders[q.Order]; !ok {
		return errors.New(`order must be "CloseDate desc", "ListPrice desc" or "ListingContractDate desc"`)
	}
	return nil
}

// likeEscape makes s a literal inside a LIKE pattern.
var likeEscape = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// Store answers searches from the mirror.
type Store struct {
	Pool *pgxpool.Pool
}

// Search returns the matching records as PropTx sent them, and whether the
// answer was cut at MaxRows. Listings PropTx removed while active are left out.
func (s Store) Search(ctx context.Context, q Query) (recs []map[string]any, truncated bool, err error) {
	if err := q.Validate(); err != nil {
		return nil, false, err
	}
	conds, args := []string{}, []any{}
	if !q.IncludeGone {
		conds = append(conds, "NOT gone")
	}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if len(q.Streets) > 0 {
		pats := make([]string, len(q.Streets))
		for i, st := range q.Streets {
			pats[i] = "%" + likeEscape.Replace(strings.ToLower(st)) + "%"
		}
		conds = append(conds, "address LIKE ANY("+arg(pats)+")")
	}
	if len(q.Regions) > 0 {
		conds = append(conds, "city_region = ANY("+arg(q.Regions)+")")
	}
	if len(q.Keys) > 0 {
		conds = append(conds, "listing_key = ANY("+arg(q.Keys)+")")
	}
	if q.County != "" {
		conds = append(conds, "county = "+arg(q.County))
	}
	if q.Status != "" {
		conds = append(conds, "standard_status = "+arg(q.Status))
	}
	if q.Transaction != "" {
		conds = append(conds, "transaction = "+arg(q.Transaction))
	}
	if q.PropertyType != "" {
		conds = append(conds, "record->>'PropertyType' = "+arg(q.PropertyType))
	}
	if len(q.BusinessTypes) > 0 {
		conds = append(conds, "record->'BusinessType' ?| "+arg(q.BusinessTypes))
	}
	if q.ClosedSince != "" {
		conds = append(conds, "close_date >= "+arg(q.ClosedSince)+"::date")
	}
	if len(conds) == 0 {
		conds = append(conds, "true")
	}
	rows, err := s.Pool.Query(ctx, `SELECT record, gone, gone_at FROM vow_listings WHERE `+strings.Join(conds, " AND ")+
		` ORDER BY `+Orders[q.Order]+fmt.Sprintf(` LIMIT %d`, MaxRows+1), args...)
	if err != nil {
		return nil, false, fmt.Errorf("vow search: %w", err)
	}
	defer rows.Close()
	recs = []map[string]any{}
	for rows.Next() {
		var raw []byte
		var gone bool
		var goneAt *time.Time
		if err := rows.Scan(&raw, &gone, &goneAt); err != nil {
			return nil, false, err
		}
		var rec map[string]any
		if err := json.Unmarshal(raw, &rec); err != nil {
			continue
		}
		if len(q.Fields) > 0 {
			only := make(map[string]any, len(q.Fields))
			for _, f := range q.Fields {
				if v, ok := rec[f]; ok {
					only[f] = v
				}
			}
			rec = only
		}
		if q.IncludeGone {
			rec["_gone"] = gone
			if goneAt != nil {
				rec["_gone_at"] = goneAt.UTC().Format(time.RFC3339)
			}
		}
		recs = append(recs, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(recs) > MaxRows {
		recs, truncated = recs[:MaxRows], true
	}
	return recs, truncated, nil
}

// Ready reports whether the mirror has finished its first full read. Until
// then an answer could be missing listings, so the API refuses to give one.
func (s Store) Ready(ctx context.Context) (bool, error) {
	var v string
	err := s.Pool.QueryRow(ctx, `SELECT v FROM vow_state WHERE k = 'cursor'`).Scan(&v)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	var c reso.Cursor
	if err := json.Unmarshal([]byte(v), &c); err != nil {
		return false, err
	}
	return c.Phase == reso.Incremental, nil
}

// Getter is the part of reso.Client the photo lookup uses.
type Getter interface {
	Get(ctx context.Context, resource string, q reso.Query) ([]map[string]any, error)
}

// Photos looks up listings' main photos at PropTx. Photos aren't mirrored:
// a report shows a few dozen, and PropTx's links are what it embeds.
type Photos struct {
	Client Getter
}

// sizeRank: the report card wants the large photo; PropTx names sizes loosely.
var sizeRank = map[string]int{"Large": 0, "Largest": 1, "Medium": 2}

// Main returns each listing's preferred photo URL, the largest size on offer.
// A listing without one is simply absent.
func (p Photos) Main(ctx context.Context, keys []string) (map[string]string, error) {
	out, best := map[string]string{}, map[string]int{}
	for len(keys) > 0 {
		n := min(20, len(keys))
		batch := keys[:n]
		keys = keys[n:]
		quoted := make([]string, len(batch))
		for i, k := range batch {
			if !keyRe.MatchString(k) {
				return nil, errors.New("keys must be letters, digits and dashes")
			}
			quoted[i] = reso.Quote(k)
		}
		rows, err := p.Client.Get(ctx, "Media", reso.Query{
			Filter: "ResourceRecordKey in (" + strings.Join(quoted, ",") + ") and PreferredPhotoYN eq true",
			Select: []string{"ResourceRecordKey", "MediaURL", "ImageSizeDescription"},
			Top:    200,
		})
		if err != nil {
			return nil, fmt.Errorf("media: %w", err)
		}
		for _, r := range rows {
			k, url := str(r, "ResourceRecordKey"), str(r, "MediaURL")
			if k == "" || url == "" {
				continue
			}
			rank, ok := sizeRank[str(r, "ImageSizeDescription")]
			if !ok {
				rank = 3
			}
			if have, seen := best[k]; !seen || rank < have {
				out[k], best[k] = url, rank
			}
		}
	}
	return out, nil
}
