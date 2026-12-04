// Command poller follows one listing source into the listing.changes topic.
//
//	SOURCE=vow     PropTx VOW (PROPTX_VOW_TOKEN): full lifecycle incl. sold and leased prices
//	SOURCE=idx     PropTx IDX (PROPTX_IDX_TOKEN): what may be shown publicly; reconciled hourly
//	SOURCE=offmls  hotrentals.ca off-MLS rental files (OFFMLS_FILES)
//	SOURCE=sold    sold archive from the VOW feed (PROPTX_VOW_TOKEN): every closed
//	               sale in SOLD_AREA since SOLD_SINCE, then new sales; no events
//	SOURCE=offmarket  the same for listings that ended unsold (expired, terminated,
//	               suspended) listed since SOLD_SINCE; no events
//	SOURCE=vowmirror  every listing of the VOW feed in VOW_MIRROR_AREA, any status,
//	               for the market reports (POST /v1/vow/search); no events
//
// Run one replica per source: a source's cursor has a single writer. Scaling
// happens downstream, where listing.changes partitions fan out to workers.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mertmetin/listing-alerts/internal/config"
	"github.com/mertmetin/listing-alerts/internal/db"
	"github.com/mertmetin/listing-alerts/internal/event"
	"github.com/mertmetin/listing-alerts/internal/geocode"
	"github.com/mertmetin/listing-alerts/internal/health"
	"github.com/mertmetin/listing-alerts/internal/hub"
	"github.com/mertmetin/listing-alerts/internal/ingest"
	"github.com/mertmetin/listing-alerts/internal/listing"
	"github.com/mertmetin/listing-alerts/internal/platform"
	"github.com/mertmetin/listing-alerts/internal/recorder"
	"github.com/mertmetin/listing-alerts/internal/reso"
	"github.com/mertmetin/listing-alerts/internal/sold"
	"github.com/mertmetin/listing-alerts/internal/vow"
)

const (
	defaultScope    = "PropertyType eq 'Residential Freehold' or PropertyType eq 'Residential Condo & Other'"
	defaultBaseline = "StandardStatus eq 'Active' or StandardStatus eq 'Active Under Contract'"
)

func main() {
	if err := run(); err != nil {
		os.Stderr.WriteString("poller: " + err.Error() + "\n")
		os.Exit(1)
	}
}

func run() error {
	source := os.Getenv("SOURCE")
	cfg, err := config.Load("poller-"+source, os.Getenv)
	if err != nil {
		return err
	}
	log := platform.NewLogger(cfg).With("source", source)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	deps, err := platform.Connect(ctx, cfg, ingest.ProducerOpts()...)
	if err != nil {
		return err
	}
	defer deps.Close()

	applied, err := migrateWithRetry(ctx, deps)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if len(applied) > 0 {
		log.Info("applied migrations", "names", applied)
	}

	reg := platform.NewRegistry(cfg)
	metrics := ingest.NewMetrics(reg)
	checks := health.New(2 * time.Second)
	deps.RegisterChecks(checks)

	store := ingest.PGStore{Pool: deps.PG}
	pub := ingest.KafkaPublisher{Client: deps.Kafka, Topic: ingest.TopicChanges}
	interval := duration("POLL_INTERVAL", time.Minute)

	var loop func(context.Context) error
	switch source {
	case event.SourceVOW, event.SourceIDX:
		token := os.Getenv("PROPTX_" + strings.ToUpper(source) + "_TOKEN")
		if token == "" {
			return fmt.Errorf("PROPTX_%s_TOKEN is not set (run `make tokens`)", strings.ToUpper(source))
		}
		client := reso.New(env("RESO_URL", "https://query.ampre.ca/odata"), token)
		if ua := os.Getenv("RESO_USER_AGENT"); ua != "" {
			client.WithUserAgent(ua)
		}
		var rec ingest.Recorder = ingest.NopRecorder{}
		if dir := os.Getenv("RECORD_DIR"); dir != "" {
			rec = &recorder.Recorder{Dir: dir}
		}
		reconcile := time.Duration(0)
		if source == event.SourceIDX {
			reconcile = duration("RECONCILE_EVERY", time.Hour)
		}
		fields := listing.RESOFields
		var hb *hub.Hub
		if source == event.SourceIDX && os.Getenv("HUB") == "1" {
			// The listing hub for the public sites: full records, photos, rooms.
			hb = &hub.Hub{Pool: deps.PG, Media: hub.PropTxMedia{Client: client}, Log: log.With("part", "hub")}
			fields = union(listing.RESOFields, hub.Fields)
		}
		p := &ingest.Poller{
			Source: source,
			Feed: &reso.Source{
				Client:         client,
				Scope:          env("SCOPE_FILTER", defaultScope),
				BaselineFilter: env("BASELINE_FILTER", defaultBaseline),
				Select:         fields,
				PageSize:       intEnv("PAGE_SIZE", 1000),
				Overlap:        5 * time.Minute,
			},
			Store: store, Pub: pub, Rec: rec, Log: log, Metrics: metrics, Now: time.Now,
			Interval:        interval,
			Lookback:        duration("LOOKBACK", 3*time.Minute),
			ReconcileEvery:  reconcile,
			MinKeepFraction: 0.5,
		}
		if hb != nil {
			p.Hub = hb
			scope, filter := env("SCOPE_FILTER", defaultScope), env("BASELINE_FILTER", defaultBaseline)
			loop = func(ctx context.Context) error {
				// Fill the hub once before polling: one writer at a time keeps the
				// feed's seq in commit order. Resumes where it stopped.
				for ctx.Err() == nil {
					if err := hb.Backfill(ctx, client, scope, filter, 500); err != nil {
						log.Error("hub backfill failed, retrying", "err", err)
						select {
						case <-ctx.Done():
						case <-time.After(30 * time.Second):
						}
						continue
					}
					break
				}
				return p.Run(ctx)
			}
		} else {
			loop = p.Run
		}
	case "sold", "offmarket":
		token := os.Getenv("PROPTX_VOW_TOKEN")
		if token == "" {
			return errors.New("PROPTX_VOW_TOKEN is not set")
		}
		client := reso.New(env("RESO_URL", "https://query.ampre.ca/odata"), token)
		if ua := os.Getenv("RESO_USER_AGENT"); ua != "" {
			client.WithUserAgent(ua)
		}
		since, err := time.Parse("2006-01-02", env("SOLD_SINCE", "2021-01-01"))
		if err != nil {
			return fmt.Errorf("SOLD_SINCE: %w", err)
		}
		area := env("SOLD_AREA", "CountyOrParish eq 'Ottawa'")
		scope, baseline, kind := sold.Scope(env("SCOPE_FILTER", defaultScope), area), sold.Since(since), sold.KindSold
		if source == "offmarket" {
			scope, baseline, kind = sold.OffMarketScope(env("SCOPE_FILTER", defaultScope), area), sold.ListedSince(since), sold.KindOffMarket
		}
		a := &sold.Archive{
			Kind: kind, Pool: deps.PG, Log: log, Now: time.Now, Interval: duration("POLL_INTERVAL", 15*time.Minute),
			Feed: &reso.Source{
				Client:         client,
				Scope:          scope,
				BaselineFilter: baseline,
				Select:         sold.Fields,
				PageSize:       intEnv("PAGE_SIZE", 500),
				Overlap:        10 * time.Minute,
			},
		}
		if path := os.Getenv("ADDRESS_POINTS_DB"); path != "" {
			g, err := geocode.Open(path)
			if err != nil {
				return fmt.Errorf("geocoder: %w", err)
			}
			defer g.Close()
			a.Geo = g
		}
		loop = a.Run
	case "vowmirror":
		// The VOW mirror for the market reports: every listing in VOW_MIRROR_AREA,
		// in any status, then every change. Writes vow_listings only (no events).
		token := os.Getenv("PROPTX_VOW_TOKEN")
		if token == "" {
			return errors.New("PROPTX_VOW_TOKEN is not set")
		}
		client := reso.New(env("RESO_URL", "https://query.ampre.ca/odata"), token)
		if ua := os.Getenv("RESO_USER_AGENT"); ua != "" {
			client.WithUserAgent(ua)
		}
		m := &vow.Mirror{
			Pool: deps.PG, Log: log, Now: time.Now, Interval: duration("POLL_INTERVAL", 2*time.Minute),
			ReconcileEvery: duration("RECONCILE_EVERY", time.Hour),
			Feed: &reso.Source{
				Client:   client,
				Scope:    env("VOW_MIRROR_AREA", "CountyOrParish eq 'Ottawa'"),
				Select:   vow.Fields,
				PageSize: intEnv("PAGE_SIZE", 1000),
				Overlap:  10 * time.Minute,
			},
		}
		loop = m.Run
	case event.SourceOffMLS:
		var paths []string
		for _, p := range strings.Split(os.Getenv("OFFMLS_FILES"), ",") {
			if p = strings.TrimSpace(p); p != "" {
				paths = append(paths, p)
			}
		}
		if len(paths) == 0 {
			return errors.New("OFFMLS_FILES is not set")
		}
		p := &ingest.SnapshotPoller{
			Source: source, Files: ingest.OffMLSFiles{Paths: paths},
			Store: store, Pub: pub, Log: log, Metrics: metrics, Now: time.Now, Interval: interval,
		}
		loop = p.Run
	default:
		return fmt.Errorf("SOURCE must be vow, idx, offmls, sold, offmarket or vowmirror, got %q", source)
	}

	srv := &http.Server{Addr: cfg.HTTPAddr, Handler: platform.OpsMux(checks, reg), ReadHeaderTimeout: 5 * time.Second}
	errc := make(chan error, 2)
	go func() { errc <- platform.Serve(ctx, log, srv, cfg.ShutdownTimeout) }()
	go func() { errc <- loop(ctx) }()

	log.Info("polling", "interval", interval)
	err = <-errc
	stop()
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

// migrateWithRetry waits for Postgres on startup instead of crash-looping.
func migrateWithRetry(ctx context.Context, deps *platform.Deps) ([]string, error) {
	var err error
	for i := 0; i < 30; i++ {
		var applied []string
		if applied, err = db.Migrate(ctx, deps.PG); err == nil {
			return applied, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return nil, err
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func duration(k string, def time.Duration) time.Duration {
	if d, err := time.ParseDuration(os.Getenv(k)); err == nil && d >= 0 {
		return d
	}
	return def
}

func intEnv(k string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(k)); err == nil && n > 0 {
		return n
	}
	return def
}

// union returns a's fields plus b's that a lacks, in order.
func union(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range append(append([]string{}, a...), b...) {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}
