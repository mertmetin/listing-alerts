package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/mertmetin/listing-alerts/internal/vow"
)

// VOWSearch answers the market reports' questions from the VOW mirror (vow.Store).
type VOWSearch interface {
	Ready(ctx context.Context) (bool, error)
	Search(ctx context.Context, q vow.Query) ([]map[string]any, bool, error)
}

// VOWPhotos looks up listings' main photos (vow.Photos).
type VOWPhotos interface {
	Main(ctx context.Context, keys []string) (map[string]string, error)
}

// vowSearch: POST /v1/vow/search with a vow.Query as JSON.
//
// Sold, leased, active and past listings from the VOW mirror, as PropTx sent
// them, for VOW sites only. 503 until the mirror has read the whole feed
// once, so a report never goes out built on half the listings.
func (s *Server) vowSearch(_ http.ResponseWriter, r *http.Request, site string) (int, any) {
	if !s.VOWSites[site] {
		return http.StatusForbidden, errBody("VOW data is for VOW sites only")
	}
	var q vow.Query
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&q); err != nil {
		return http.StatusBadRequest, errBody("invalid JSON: " + err.Error())
	}
	if err := q.Validate(); err != nil {
		return http.StatusBadRequest, errBody(err.Error())
	}
	ready, err := s.VOW.Ready(r.Context())
	if err != nil {
		s.Log.Error("vow ready", "err", err)
		return http.StatusInternalServerError, errBody("internal error")
	}
	if !ready {
		return http.StatusServiceUnavailable, errBody("the VOW mirror is still filling")
	}
	rows, truncated, err := s.VOW.Search(r.Context(), q)
	if err != nil {
		s.Log.Error("vow search", "err", err)
		return http.StatusInternalServerError, errBody("internal error")
	}
	return http.StatusOK, map[string]any{"listings": rows, "truncated": truncated}
}

// vowPhotos: POST /v1/vow/photos {"keys": ["X1", ...]} (at most 100).
//
// Each listing's main photo URL, asked of PropTx now. VOW sites only.
func (s *Server) vowPhotos(_ http.ResponseWriter, r *http.Request, site string) (int, any) {
	if !s.VOWSites[site] {
		return http.StatusForbidden, errBody("VOW data is for VOW sites only")
	}
	var in struct {
		Keys []string `json:"keys"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		return http.StatusBadRequest, errBody("invalid JSON: " + err.Error())
	}
	if len(in.Keys) == 0 || len(in.Keys) > 100 {
		return http.StatusBadRequest, errBody("give 1 to 100 keys")
	}
	for _, k := range in.Keys {
		if !listingKeyRe.MatchString(k) {
			return http.StatusBadRequest, errBody("keys must be letters, digits and dashes")
		}
	}
	photos, err := s.Photos.Main(r.Context(), in.Keys)
	if err != nil {
		s.Log.Error("vow photos", "err", err)
		return http.StatusBadGateway, errBody("could not get the photos from PropTx")
	}
	return http.StatusOK, map[string]any{"photos": photos}
}
