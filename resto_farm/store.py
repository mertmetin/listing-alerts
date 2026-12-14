"""Monthly snapshots in SQLite: each run's places, MLS signals and scores,
so the next run can see what changed."""

import json
import sqlite3
from datetime import datetime, timezone

SCHEMA = """
CREATE TABLE IF NOT EXISTS runs (
    id INTEGER PRIMARY KEY, month TEXT NOT NULL, started_at TEXT NOT NULL,
    dry_run INTEGER NOT NULL, complete INTEGER NOT NULL DEFAULT 0, corridors TEXT NOT NULL DEFAULT '[]'
);
CREATE TABLE IF NOT EXISTS usage (
    run_id INTEGER NOT NULL, sku TEXT NOT NULL, calls INTEGER NOT NULL, cached INTEGER NOT NULL,
    list_usd REAL NOT NULL, after_free_usd REAL NOT NULL, PRIMARY KEY (run_id, sku)
);
CREATE TABLE IF NOT EXISTS places (
    run_id INTEGER NOT NULL, place_id TEXT NOT NULL, corridor TEXT NOT NULL, name TEXT NOT NULL,
    address TEXT, phone TEXT, website TEXT, rating REAL, rating_count INTEGER, business_status TEXT,
    hours TEXT, lat REAL, lng REAL, addr_key TEXT, unit TEXT, chain TEXT,
    PRIMARY KEY (run_id, place_id)
);
CREATE TABLE IF NOT EXISTS mls (
    run_id INTEGER NOT NULL, listing_key TEXT NOT NULL, source TEXT NOT NULL, signal TEXT, label TEXT,
    mls_status TEXT, transaction_type TEXT, business_type TEXT, business_name TEXT, address TEXT,
    addr_key TEXT, unit TEXT, corridor TEXT, list_price REAL, list_date TEXT, off_date TEXT, dom INTEGER,
    brokerage TEXT, expires TEXT, PRIMARY KEY (run_id, listing_key)
);
-- MLS-website exports, kept for every later run (PropTx has no such history).
CREATE TABLE IF NOT EXISTS mls_imported (
    listing_key TEXT PRIMARY KEY, record TEXT NOT NULL, imported_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS scores (
    run_id INTEGER NOT NULL, place_id TEXT NOT NULL, score INTEGER NOT NULL, tags TEXT NOT NULL,
    notes TEXT NOT NULL, mls_keys TEXT NOT NULL, PRIMARY KEY (run_id, place_id)
);
"""


class Store:
    def __init__(self, path):
        self.db = sqlite3.connect(path)
        self.db.row_factory = sqlite3.Row
        self.db.executescript(SCHEMA)

    def close(self):
        self.db.close()

    # --- runs ---------------------------------------------------------------

    def start_run(self, month, dry_run, corridors):
        cur = self.db.execute("INSERT INTO runs (month, started_at, dry_run, corridors) VALUES (?, ?, ?, ?)",
                              (month, datetime.now(timezone.utc).isoformat(timespec="seconds"), int(dry_run),
                               json.dumps(corridors)))
        self.db.commit()
        return cur.lastrowid

    def finish_run(self, run_id, complete):
        self.db.execute("UPDATE runs SET complete = ? WHERE id = ?", (int(complete), run_id))
        self.db.commit()

    def previous_run(self, run_id):
        """The last complete, real run before this one (dry runs never count)."""
        return self.db.execute("SELECT * FROM runs WHERE id < ? AND dry_run = 0 AND complete = 1 ORDER BY id DESC LIMIT 1",
                               (run_id,)).fetchone()

    def calls_this_month(self, month, run_id):
        """Places calls already made this calendar month, per SKU (for the free tier)."""
        rows = self.db.execute("""SELECT u.sku, sum(u.calls) n FROM usage u JOIN runs r ON r.id = u.run_id
                                  WHERE substr(r.started_at, 1, 7) = ? AND r.id <> ? GROUP BY u.sku""", (month, run_id))
        return {r["sku"]: r["n"] for r in rows}

    def save_usage(self, run_id, usage):
        for sku, u in usage.items():
            self.db.execute("INSERT OR REPLACE INTO usage VALUES (?, ?, ?, ?, ?, ?)",
                            (run_id, sku, u["calls"], u["cached"], u["list_usd"], u["after_free_usd"]))
        self.db.commit()

    # --- snapshots ----------------------------------------------------------

    def save_places(self, run_id, places):
        self.db.executemany("""INSERT OR REPLACE INTO places VALUES
            (:run_id, :place_id, :corridor, :name, :address, :phone, :website, :rating, :rating_count,
             :business_status, :hours, :lat, :lng, :addr_key, :unit, :chain)""",
                            [dict(p, run_id=run_id) for p in places])
        self.db.commit()

    def save_mls(self, run_id, listings):
        self.db.executemany("""INSERT OR REPLACE INTO mls VALUES
            (:run_id, :listing_key, :source, :signal, :label, :mls_status, :transaction, :business_type,
             :business_name, :address, :addr_key, :unit, :corridor, :list_price, :list_date, :off_date, :dom,
             :brokerage, :expires)""", [dict(m, run_id=run_id) for m in listings])
        self.db.commit()

    def save_scores(self, run_id, scores):
        self.db.executemany("INSERT OR REPLACE INTO scores VALUES (?, ?, ?, ?, ?, ?)",
                            [(run_id, s["place_id"], s["score"], json.dumps(s["tags"]), json.dumps(s["notes"]),
                              json.dumps(s["mls_keys"])) for s in scores])
        self.db.commit()

    def places(self, run_id):
        return {r["place_id"]: dict(r) for r in self.db.execute("SELECT * FROM places WHERE run_id = ?", (run_id,))}

    def mls(self, run_id):
        return {r["listing_key"]: dict(r) for r in self.db.execute("SELECT * FROM mls WHERE run_id = ?", (run_id,))}

    def occupants(self, before_run_id):
        """Every (addr_key, unit) -> {place_id: name} seen in real runs before this one."""
        out = {}
        for r in self.db.execute("""SELECT p.addr_key, p.unit, p.place_id, p.name FROM places p JOIN runs r ON r.id = p.run_id
                                    WHERE r.id < ? AND r.dry_run = 0 AND p.addr_key <> ''""", (before_run_id,)):
            out.setdefault((r["addr_key"], r["unit"] or ""), {})[r["place_id"]] = r["name"]
        return out

    # --- imported MLS history ------------------------------------------------

    def import_mls(self, records):
        now = datetime.now(timezone.utc).isoformat(timespec="seconds")
        self.db.executemany("INSERT OR REPLACE INTO mls_imported VALUES (?, ?, ?)",
                            [(r["ListingKey"], json.dumps(r), now) for r in records])
        self.db.commit()
        return len(records)

    def imported_mls(self):
        return [json.loads(r["record"]) for r in self.db.execute("SELECT record FROM mls_imported")]
