package game

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Window is how old a sale may be to enter the game: at least MinAge (so
// nobody meets a sale from last week) and at most MaxAge.
const (
	MinAge = 60 * 24 * time.Hour
	MaxAge = 365 * 24 * time.Hour
)

// Store keeps the weeks in Postgres.
type Store struct {
	Pool   *pgxpool.Pool
	County string
}

// ErrExists means the week was already picked.
var ErrExists = errors.New("week already picked")

// Homes loads the sales a week starting on week may use.
func (s Store) Homes(ctx context.Context, week time.Time) ([]Home, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT listing_key, close_price, contract_date, record
		  FROM sold_listings
		 WHERE county = $1 AND mls_status = 'Sold' AND close_price > 0
		   AND contract_date BETWEEN $2 AND $3`,
		s.County, week.Add(-MaxAge), week.Add(-MinAge))
	if err != nil {
		return nil, fmt.Errorf("game homes: %w", err)
	}
	defer rows.Close()
	var out []Home
	for rows.Next() {
		var key string
		var price float64
		var on time.Time
		var raw []byte
		if err := rows.Scan(&key, &price, &on, &raw); err != nil {
			return nil, err
		}
		var rec map[string]any
		if json.Unmarshal(raw, &rec) != nil {
			continue
		}
		if h, ok := FromRecord(key, price, on, rec); ok {
			out = append(out, h)
		}
	}
	return out, rows.Err()
}

// Used is every listing already in a week.
func (s Store) Used(ctx context.Context) (map[string]bool, error) {
	rows, err := s.Pool.Query(ctx, `SELECT listing_key FROM game_homes`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	used := map[string]bool{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		used[k] = true
	}
	return used, rows.Err()
}

// Save stores a week. With replace, an existing week is deleted first
// (its homes become usable again); without it, ErrExists.
func (s Store) Save(ctx context.Context, week time.Time, seed int64, pairs []Pair, replace bool) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if replace {
			if _, err := tx.Exec(ctx, `DELETE FROM game_weeks WHERE week = $1`, week); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `INSERT INTO game_weeks (week, county, seed) VALUES ($1, $2, $3)
			ON CONFLICT (week) DO NOTHING`, week, s.County, seed)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrExists
		}
		for _, p := range pairs {
			a, _ := json.Marshal(p.A)
			b, _ := json.Marshal(p.B)
			if _, err := tx.Exec(ctx, `INSERT INTO game_pairs (week, pos, level, gap, higher, a, b)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`, week, p.Pos, p.Level, p.Gap, p.Higher, a, b); err != nil {
				return fmt.Errorf("pair %d: %w", p.Pos, err)
			}
			for _, k := range []string{p.A.Key, p.B.Key} {
				if _, err := tx.Exec(ctx, `INSERT INTO game_homes (listing_key, week, pos) VALUES ($1, $2, $3)`,
					k, week, p.Pos); err != nil {
					return fmt.Errorf("home %s: %w", k, err)
				}
			}
		}
		return nil
	})
}

// Week is one week of the game.
type Week struct {
	Week  string `json:"week"` // YYYY-MM-DD, a Monday
	Pairs []Pair `json:"pairs"`
}

// Get returns the week starting on week, or with week nil the newest week
// that has opened by now. nil when there is none. Weeks that haven't
// opened yet are never returned.
func (s Store) Get(ctx context.Context, week *time.Time, now time.Time) (*Week, error) {
	t := now.In(toronto)
	today := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	var w time.Time
	var err error
	if week == nil {
		err = s.Pool.QueryRow(ctx, `SELECT week FROM game_weeks WHERE week <= $1 ORDER BY week DESC LIMIT 1`, today).Scan(&w)
	} else {
		err = s.Pool.QueryRow(ctx, `SELECT week FROM game_weeks WHERE week = $1 AND week <= $2`, *week, today).Scan(&w)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT pos, level, gap, higher, a, b, coalesce(ai_pick, '')
		FROM game_pairs WHERE week = $1 ORDER BY pos`, w)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &Week{Week: w.Format("2006-01-02"), Pairs: []Pair{}}
	for rows.Next() {
		var p Pair
		var a, b []byte
		if err := rows.Scan(&p.Pos, &p.Level, &p.Gap, &p.Higher, &a, &b, &p.AIPick); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(a, &p.A); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &p.B); err != nil {
			return nil, err
		}
		out.Pairs = append(out.Pairs, p)
	}
	return out, rows.Err()
}
