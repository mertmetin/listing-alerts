"""python -m resto_farm run | plan | import-mls FILE

  run          the monthly pull: Google Places along the corridors, MLS
               signals from the listing engine, scores, CSV + summary
  run --dry-run  one corridor, at most 5 Google calls, saved apart (never
               compared against)
  plan         circles and estimated Google calls per corridor; no API calls
  import-mls   load an MLS-website export (expired/terminated commercial,
               last 24 months) once; every later run uses it
  fsbo         daily: new Ottawa restaurants for sale by their owners
               (Kijiji), with realtor-, broker- and MLS-listed ones left out

Nothing here sends email, mail or texts, or writes to Follow Up Boss.
"""

import argparse
import os
import sys
import tomllib
from datetime import date, datetime
from pathlib import Path

from . import address, geo, mls, places, report, score
from .store import Store

PKG = Path(__file__).resolve().parent
CONFIG = PKG / "config"
DATA = Path(os.environ.get("RESTO_FARM_DATA") or PKG.parent / "data" / "resto_farm")


class Log:
    def __init__(self, path):
        path.parent.mkdir(parents=True, exist_ok=True)
        self.f = open(path, "a", encoding="utf-8")

    def __call__(self, msg):
        line = f"{datetime.now():%H:%M:%S} {msg}"
        print(msg)
        self.f.write(line + "\n")
        self.f.flush()


def load_config(path=None):
    cfg = tomllib.loads(Path(path or CONFIG / "corridors.toml").read_text())
    defaults = dict(circle_radius_m=400, circle_spacing_m=500, min_radius_m=100, max_offset_m=150)
    defaults.update(cfg.get("defaults", {}))
    corridors = cfg.get("corridor", [])
    for c in corridors:
        if not c.get("name") or len(c.get("line", [])) < 1 or not c.get("streets"):
            raise SystemExit(f"corridors.toml: each corridor needs name, line and streets: {c.get('name')!r}")
        c["line"] = [tuple(p) for p in c["line"]]
    return defaults, corridors


def load_chains(path=None):
    names = set()
    for line in Path(path or CONFIG / "chains.txt").read_text(encoding="utf-8").splitlines():
        if line.strip() and not line.lstrip().startswith("#"):
            names.add(address.name_key(line))
    return names


def chain_by_list(name, chains):
    k = address.name_key(name)
    return next((c for c in chains if k == c or k.startswith(c + " ")), None)


def place_row(p, corridor):
    loc = p.get("location") or {}
    key, unit, _ = address.from_place(p)
    hours = (p.get("regularOpeningHours") or {}).get("weekdayDescriptions") or []
    return {
        "place_id": p["id"], "corridor": corridor, "name": (p.get("displayName") or {}).get("text", ""),
        "address": (p.get("formattedAddress") or "").removesuffix(", Canada"),
        "phone": p.get("nationalPhoneNumber") or "", "website": p.get("websiteUri") or "",
        "rating": p.get("rating"), "rating_count": p.get("userRatingCount"),
        "business_status": p.get("businessStatus") or "", "hours": "; ".join(hours),
        "lat": loc.get("latitude"), "lng": loc.get("longitude"), "addr_key": key, "unit": unit, "chain": "",
    }


def mark_chains(rows, chains, client, log):
    """Chains from chains.txt, then any name seen 3+ times (on the corridors,
    else across Ottawa by Text Search)."""
    seen = {}
    for p in rows:
        seen.setdefault(address.name_key(p["name"]), []).append(p)
    for k, group in seen.items():
        hit = chain_by_list(group[0]["name"], chains)
        if hit:
            reason = f"chains.txt ({hit})"
        elif len(group) >= 3:
            reason = f"{len(group)} on the corridors"
        else:
            n = client.ottawa_count(group[0]["name"])
            if n is None:
                log(f"  chain check skipped for {group[0]['name']!r} (call budget)")
                continue
            reason = f"{n} in Ottawa" if n >= 3 else ""
        for p in group:
            p["chain"] = reason


def load_mls(args, st, log, warnings):
    records, source = [], ""
    if args.mls_file:
        path = Path(args.mls_file)
        records = mls.from_csv(path) if path.suffix.lower() == ".csv" else mls.from_json(path)
        source = "file"
    elif not args.no_mls:
        try:
            records, source = mls.from_engine(), "engine"
        except LookupError as e:
            warnings.append(f"No MLS signals from the listing engine this run: {e}.")
            log(f"  MLS: {e}")
    out = {}
    for r in records:
        out[r.get("ListingKey")] = (r, source)
    for r in st.imported_mls():  # the one-time MLS-website export
        out.setdefault(r.get("ListingKey"), (r, "import"))
    return [(r, s) for r, s in out.values() if r.get("ListingKey") and mls.is_food(r)]


def cmd_run(args):
    defaults, corridors = load_config(args.config)
    if args.corridor:
        wanted = {n.lower() for n in args.corridor}
        corridors = [c for c in corridors if c["name"].lower() in wanted]
        if not corridors:
            raise SystemExit("no corridor by that name in corridors.toml")
    if args.dry_run:
        corridors = corridors[:1]
    month = args.month or date.today().strftime("%Y-%m")
    DATA.mkdir(parents=True, exist_ok=True)
    log = Log(DATA / "logs" / f"{date.today():%Y-%m-%d}.log")
    st = Store(DATA / "farm.db")
    names = [c["name"] for c in corridors]
    run_id = st.start_run(month, args.dry_run, names)
    log(f"Restaurant farm {month}{' DRY RUN' if args.dry_run else ''}, run {run_id}: {', '.join(names)}")
    warnings = []

    budget = args.sample if args.dry_run else args.max_calls
    client = places.Places(DATA / "cache", budget=budget, cache_days=0 if args.refresh else 25, log=log)

    # 1. Restaurants along each corridor.
    rows, complete = {}, True
    for c in corridors:
        found, ok = client.corridor(c, defaults)
        complete &= ok
        kept = 0
        for pid, p in found.items():
            loc = p.get("location") or {}
            if pid in rows or "latitude" not in loc:
                continue
            limit = c.get("max_offset_m", defaults["max_offset_m"])
            if geo.distance_to_line((loc["latitude"], loc["longitude"]), c["line"]) > limit:
                continue
            rows[pid] = place_row(p, c["name"])
            kept += 1
        log(f"  {c['name']}: {kept} places within {c.get('max_offset_m', defaults['max_offset_m'])} m of the street"
            f"{'' if ok else ' (stopped early)'}")
    if not complete:
        warnings.append("The Google call budget ran out, so some corridors were only partly searched. "
                        "This run is not used for next month's comparison.")
    if client.saturated:
        warnings.append(f"{len(client.saturated)} search circle(s) were still full at the smallest size; "
                        "a few restaurants there may be missing.")

    # 2. Chains.
    mark_chains(list(rows.values()), load_chains(args.chains), client, log)

    # 3. MLS.
    today = date.today()
    listings = []
    for r, source in load_mls(args, st, log, warnings):
        m = mls.normalize(r, today)
        m["source"] = source
        m["corridor"] = score.on_corridor(m, corridors)
        listings.append(m)
    log(f"  MLS: {len(listings)} food-business listings, {sum(1 for m in listings if m['corridor'])} on the corridors")

    # 4. Match and score.
    prev = st.previous_run(run_id)
    prev_places = st.places(prev["id"]) if prev else None
    prev_mls = st.mls(prev["id"]) if prev else None
    occupants = st.occupants(run_id)
    live = [p for p in rows.values() if not p["chain"] and p["business_status"] != "CLOSED_PERMANENTLY"]
    matched, unmatched = score.match(live, [m for m in listings if m["signal"]])
    scored = [(p, score.score(p, matched.get(p["place_id"], []), (prev_places or {}).get(p["place_id"]), occupants))
              for p in live]
    scored.sort(key=lambda x: (-x[1]["score"], x[0]["corridor"], x[0]["name"]))

    # 5. Save and compare.
    st.save_places(run_id, rows.values())
    st.save_mls(run_id, listings)
    st.save_scores(run_id, [s for _, s in scored])
    usage = client.usage(st.calls_this_month(today.strftime("%Y-%m"), run_id))
    st.save_usage(run_id, usage)
    st.finish_run(run_id, complete and not args.dry_run)
    cur_mls = {m["listing_key"]: m for m in listings}
    diff = score.changes(rows, prev_places, cur_mls, prev_mls, names, since=prev["started_at"][:10] if prev else "")

    out_dir = DATA / "out"
    out_dir.mkdir(parents=True, exist_ok=True)
    stem = f"restaurant_farm_{month}" + ("-dryrun" if args.dry_run else "")
    # Listed restaurants never go in the CSV: their owners are under a listing
    # agreement and must not be approached. They go on the watch list instead.
    farm = [(p, s) for p, s in scored if not s["listed"]]
    watch = sorted((m for m in listings if m["signal"] == mls.WARM and m["corridor"] in names),
                   key=lambda m: (m["expires"] or "9999", m["address"]))
    report.write_csv(out_dir / f"{stem}.csv", farm)
    report.write_summary(
        out_dir / f"{stem}.md", month=month, dry_run=args.dry_run, rows=farm, diff=diff, watch=watch,
        unmatched=[m for m in unmatched if m["corridor"] in names], usage=usage,
        prev_month=prev["month"] if prev else None, warnings=warnings,
        counts={"places": len(live), "listed": len(scored) - len(farm), "chains": sum(1 for p in rows.values() if p["chain"]),
                "closed": sum(1 for p in rows.values() if p["business_status"] == "CLOSED_PERMANENTLY"),
                "mls": len(listings), "mls_on_corridors": sum(1 for m in listings if m["corridor"])})
    for sku, u in usage.items():
        log(f"  {sku}: {u['calls']} calls, {u['cached']} from cache, ${u['list_usd']:.2f} list, "
            f"${u['after_free_usd']:.2f} after the free tier")
    log(f"Wrote {out_dir / (stem + '.csv')} and {stem}.md")
    st.close()
    log.f.close()
    return 0


def cmd_plan(args):
    defaults, corridors = load_config(args.config)
    total = 0
    for c in corridors:
        n = len(geo.centres(c["line"], defaults["circle_spacing_m"]))
        length = sum(geo.metres(a, b) for a, b in zip(c["line"], c["line"][1:]))
        total += n
        print(f"{c['name']}: {length / 1000:.1f} km, {n} circles of {defaults['circle_radius_m']} m "
              f"(busy circles split into 4, so expect more)")
    price = places.PRICES["nearby_enterprise"]
    print(f"At least {total} Nearby Search calls a run (${total * price['per_1000'] / 1000:.2f} list; "
          f"{price['free_per_month']} free a month), plus one Text Search per new restaurant name for the chain "
          f"check (cached 90 days).")
    return 0


def cmd_import(args):
    recs = [r for r in mls.from_csv(args.file) if mls.is_food(r) or not r.get("BusinessType")]
    DATA.mkdir(parents=True, exist_ok=True)
    st = Store(DATA / "farm.db")
    n = st.import_mls(recs)
    st.close()
    print(f"Imported {n} listings from {args.file}. Rows without a business type were kept: "
          f"export only restaurant-type listings.")
    return 0


def cmd_fsbo(args):
    """Daily: new Ottawa restaurants for sale by owner (Kijiji), not on MLS."""
    from . import fsbo
    DATA.mkdir(parents=True, exist_ok=True)
    (DATA / "out").mkdir(exist_ok=True)
    if args.mls_file:
        records, source = mls.from_json(args.mls_file), args.mls_file
    elif os.environ.get("PROPTX_VOW_TOKEN"):
        records, source = mls.from_proptx_commercial(os.environ["PROPTX_VOW_TOKEN"]), "PropTx"
    else:
        raise SystemExit("Set PROPTX_VOW_TOKEN (or pass --mls-file): every ad is checked against MLS before it is shown.")
    print(f"MLS: {len(records)} active Ottawa commercial listings from {source}")
    new, again, represented, gone = fsbo.run(DATA / "fsbo_seen.json", records, pause=args.pause)
    day = date.today().isoformat()
    text = fsbo.summary(new, again, represented, gone, day)
    path = DATA / "out" / f"fsbo_{day}.md"
    path.write_text(text, encoding="utf-8")
    print(f"NEW {len(new)}")
    print(f"Wrote {path}")
    return 0


def main(argv=None):
    ap = argparse.ArgumentParser(prog="python -m resto_farm", description=__doc__,
                                 formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--config", help="corridors.toml (default: resto_farm/config/corridors.toml)")
    ap.add_argument("--chains", help="chains.txt (default: resto_farm/config/chains.txt)")
    sub = ap.add_subparsers(dest="cmd", required=True)
    r = sub.add_parser("run", help="the monthly run")
    r.add_argument("--dry-run", action="store_true", help="one corridor, a few Google calls, saved apart")
    r.add_argument("--sample", type=int, default=5, help="Google calls allowed in a dry run (default 5)")
    r.add_argument("--max-calls", type=int, default=800, help="Google calls allowed in a real run (default 800)")
    r.add_argument("--corridor", action="append", help="only this corridor (repeatable)")
    r.add_argument("--month", help="label for the files, YYYY-MM (default this month)")
    r.add_argument("--mls-file", help="PropTx records (.json/.jsonl) or an MLS export (.csv) instead of the engine")
    r.add_argument("--no-mls", action="store_true", help="skip MLS signals")
    r.add_argument("--refresh", action="store_true", help="ignore the Google cache")
    sub.add_parser("plan", help="circles and estimated calls, no API calls")
    i = sub.add_parser("import-mls", help="load an MLS-website export once")
    i.add_argument("file")
    f = sub.add_parser("fsbo", help="new Ottawa restaurants for sale by owner, not on MLS (daily)")
    f.add_argument("--mls-file", help="PropTx records (.json/.jsonl) instead of asking PropTx")
    f.add_argument("--pause", type=float, default=1.0, help="seconds between Kijiji pages (default 1)")
    args = ap.parse_args(argv)
    if args.cmd == "run" and args.month and len(args.month) != 7:
        ap.error("--month is YYYY-MM")
    return {"run": cmd_run, "plan": cmd_plan, "import-mls": cmd_import, "fsbo": cmd_fsbo}[args.cmd](args)


if __name__ == "__main__":
    sys.exit(main())
