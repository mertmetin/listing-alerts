// Command gamepick picks a week of "Which sold for more?" pairs (see
// internal/game) and stores it. By default it picks next Monday's week and
// does nothing if that week exists, so a weekly timer can run it safely.
//
//	POSTGRES_URL=... gamepick                     next Monday's week
//	POSTGRES_URL=... gamepick -week 2026-12-07    a given week
//	POSTGRES_URL=... gamepick -dry-run            print the pick, store nothing
//	POSTGRES_URL=... gamepick -week ... -replace  pick that week again
//
// The printout carries addresses and sold prices (VOW data): read it on the
// server, don't paste it anywhere public.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"os"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mertmetin/listing-alerts/internal/db"
	"github.com/mertmetin/listing-alerts/internal/game"
)

func main() {
	weekFlag := flag.String("week", "", "Monday the week opens, YYYY-MM-DD (default: next Monday)")
	dry := flag.Bool("dry-run", false, "print the pick without storing it")
	replace := flag.Bool("replace", false, "replace the week if it was already picked")
	seedFlag := flag.Int64("seed", 0, "random seed (default: derived from the week)")
	flag.Parse()
	if err := run(*weekFlag, *dry, *replace, *seedFlag); err != nil {
		fmt.Fprintln(os.Stderr, "gamepick:", err)
		os.Exit(1)
	}
}

func run(weekArg string, dry, replace bool, seed int64) error {
	week := game.Monday(time.Now()).AddDate(0, 0, 7)
	if weekArg != "" {
		w, err := time.Parse("2006-01-02", weekArg)
		if err != nil || w.Weekday() != time.Monday {
			return fmt.Errorf("-week must be a Monday as YYYY-MM-DD")
		}
		week = w
	}
	if seed == 0 {
		h := fnv.New64a()
		h.Write([]byte(week.Format("2006-01-02")))
		seed = int64(h.Sum64() >> 1)
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("POSTGRES_URL"))
	if err != nil {
		return err
	}
	defer pool.Close()
	if _, err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	st := game.Store{Pool: pool, County: env("GAME_COUNTY", "Ottawa")}

	homes, err := st.Homes(ctx, week)
	if err != nil {
		return err
	}
	used, err := st.Used(ctx)
	if err != nil {
		return err
	}
	if replace {
		// The week's own homes may be picked again.
		if old, err := st.Get(ctx, &week, week); err == nil && old != nil {
			for _, p := range old.Pairs {
				delete(used, p.A.Key)
				delete(used, p.B.Key)
			}
		}
	}
	cands := game.Candidates(homes)
	pairs := game.Choose(cands, used, seed)
	fmt.Printf("week %s: %d usable sales, %d fair pairs, %d used homes, picked %d of %d\n",
		week.Format("2006-01-02"), len(homes), len(cands), len(used), len(pairs), len(game.Ladder))
	printPairs(pairs)
	if len(pairs) < len(game.Ladder) {
		return fmt.Errorf("only %d pairs found; nothing stored", len(pairs))
	}
	if dry {
		return nil
	}
	if err := st.Save(ctx, week, seed, pairs, replace); errors.Is(err, game.ErrExists) {
		fmt.Println("week already picked; left as is (use -replace to pick again)")
		return nil
	} else if err != nil {
		return err
	}
	fmt.Println("stored")
	return nil
}

func printPairs(pairs []game.Pair) {
	tw := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "#\tlevel\tgap\ttype\tarea\tA\tA sold\tB\tB sold\thigher")
	for _, p := range pairs {
		fmt.Fprintf(tw, "%d\t%s\t%.1f%%\t%s\t%s\t%s\t$%.0f\t%s\t$%.0f\t%s\n", p.Pos, p.Level, p.Gap*100,
			p.A.SubType, p.A.Area, p.A.Full, p.A.Price, p.B.Full, p.B.Price, p.Higher)
	}
	tw.Flush()
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
