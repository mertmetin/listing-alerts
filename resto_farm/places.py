"""Google Places API (New): Nearby Search along the corridors, Text Search
for the "3+ in Ottawa" chain check. Every answer is cached on disk, every
call is counted, and a call budget stops a run before it gets expensive.

The key comes from GOOGLE_PLACES_API_KEY and is never written anywhere.
"""

import hashlib
import json
import os
import time
import urllib.error
import urllib.request
from pathlib import Path

from . import geo
from .address import name_key

NEARBY_URL = "https://places.googleapis.com/v1/places:searchNearby"
TEXT_URL = "https://places.googleapis.com/v1/places:searchText"

TYPES = ["restaurant", "cafe", "bar", "meal_takeaway"]

# Only what we store. phone, website, rating, review count and hours put
# Nearby Search in Google's "Enterprise" price tier.
NEARBY_FIELDS = ",".join("places." + f for f in (
    "id", "displayName", "formattedAddress", "addressComponents", "location", "types", "primaryType",
    "nationalPhoneNumber", "websiteUri", "rating", "userRatingCount", "businessStatus", "regularOpeningHours",
))
# Name only: Text Search "Pro".
TEXT_FIELDS = "places.id,places.displayName"

# Rough box around the City of Ottawa, for the chain check.
OTTAWA_BOX = {"low": {"latitude": 44.96, "longitude": -76.36}, "high": {"latitude": 45.54, "longitude": -75.24}}

# Google list prices (USD per 1,000 calls) and free calls per month, per SKU.
# Check them in the Cloud console; edit here if Google changes them.
PRICES = {
    "nearby_enterprise": {"per_1000": 35.0, "free_per_month": 1000},
    "text_pro": {"per_1000": 32.0, "free_per_month": 5000},
}

MAX_RESULTS = 20  # Nearby Search never returns more; 20 means "split the circle"


class BudgetSpent(Exception):
    pass


class Places:
    def __init__(self, cache_dir, key=None, budget=None, cache_days=25, chain_cache_days=90,
                 min_interval=0.1, log=print, opener=None):
        self.key = key if key is not None else os.environ.get("GOOGLE_PLACES_API_KEY", "")
        self.cache = Path(cache_dir)
        self.cache.mkdir(parents=True, exist_ok=True)
        self.budget = budget  # None = no limit
        self.cache_days, self.chain_cache_days = cache_days, chain_cache_days
        self.min_interval = min_interval
        self.log = log
        self.open = opener or urllib.request.urlopen
        self.calls = {}   # sku -> calls made
        self.cached = {}  # sku -> answers from cache
        self._last = 0.0
        self.saturated = []  # circles still full at the smallest radius

    # --- plumbing ---------------------------------------------------------

    def _cached(self, sku, body, days):
        h = hashlib.sha256(json.dumps([sku, body], sort_keys=True).encode()).hexdigest()[:32]
        path = self.cache / sku / f"{h}.json"
        if path.exists() and time.time() - path.stat().st_mtime < days * 86400:
            self.cached[sku] = self.cached.get(sku, 0) + 1
            return path, json.loads(path.read_text())
        return path, None

    def _post(self, sku, url, body, fields, days):
        path, hit = self._cached(sku, body, days)
        if hit is not None:
            return hit
        if self.budget is not None and sum(self.calls.values()) >= self.budget:
            raise BudgetSpent()
        if not self.key:
            raise SystemExit("GOOGLE_PLACES_API_KEY is not set.")
        wait = self._last + self.min_interval - time.monotonic()
        if wait > 0:
            time.sleep(wait)
        req = urllib.request.Request(url, data=json.dumps(body).encode(), method="POST", headers={
            "Content-Type": "application/json", "X-Goog-Api-Key": self.key, "X-Goog-FieldMask": fields})
        for attempt in range(5):
            self._last = time.monotonic()
            try:
                with self.open(req, timeout=30) as r:
                    data = json.loads(r.read() or b"{}")
                break
            except urllib.error.HTTPError as e:
                text = e.read()[:300].decode("utf-8", "replace")
                if e.code == 429 or e.code >= 500:
                    if attempt < 4:
                        time.sleep(min(2 ** attempt, 30))
                        continue
                raise SystemExit(f"Google Places returned {e.code}: {text}")
            except urllib.error.URLError as e:
                if attempt < 4:
                    time.sleep(min(2 ** attempt, 30))
                    continue
                raise SystemExit(f"Could not reach Google Places: {e.reason}")
        self.calls[sku] = self.calls.get(sku, 0) + 1
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(data))
        return data

    # --- searches ---------------------------------------------------------

    def nearby(self, centre, radius_m):
        body = {
            "includedTypes": TYPES, "maxResultCount": MAX_RESULTS, "rankPreference": "DISTANCE",
            "locationRestriction": {"circle": {"center": {"latitude": round(centre[0], 6), "longitude": round(centre[1], 6)},
                                               "radius": round(radius_m, 1)}},
        }
        return self._post("nearby_enterprise", NEARBY_URL, body, NEARBY_FIELDS, self.cache_days).get("places", [])

    def corridor(self, corridor, defaults):
        """Every place within the corridor's circles, split where a circle is full.
        Returns (places by id, complete?); not complete when the call budget ran out."""
        found = {}
        todo = [(c, defaults["circle_radius_m"]) for c in geo.centres(corridor["line"], defaults["circle_spacing_m"])]
        while todo:
            centre, r = todo.pop(0)
            try:
                got = self.nearby(centre, r)
            except BudgetSpent:
                self.log(f"  call budget reached: {corridor['name']} only partly searched")
                return found, False
            for p in got:
                found[p["id"]] = p
            if len(got) >= MAX_RESULTS:
                if r / 2 >= defaults["min_radius_m"]:
                    todo.extend(geo.split(centre, r))
                else:
                    self.saturated.append((corridor["name"], centre))
                    self.log(f"  a {r:.0f} m circle at {centre[0]:.5f},{centre[1]:.5f} is still full; some places may be missed")
        return found, True

    def ottawa_count(self, name):
        """How many places in Ottawa carry this name (chain check), or None
        when the budget is spent."""
        body = {"textQuery": name, "pageSize": 20, "locationRestriction": {"rectangle": OTTAWA_BOX}}
        try:
            got = self._post("text_pro", TEXT_URL, body, TEXT_FIELDS, self.chain_cache_days).get("places", [])
        except BudgetSpent:
            return None
        want = name_key(name)
        return sum(1 for p in got if name_key((p.get("displayName") or {}).get("text", "")) == want)

    # --- cost -------------------------------------------------------------

    def usage(self, earlier_this_month=None):
        """Per SKU: calls, cache hits, list cost, and cost after the free tier
        given calls already made earlier this month."""
        earlier = earlier_this_month or {}
        out = {}
        for sku in sorted(set(self.calls) | set(self.cached)):
            n, price = self.calls.get(sku, 0), PRICES[sku]
            before = earlier.get(sku, 0)
            billable = max(0, before + n - price["free_per_month"]) - max(0, before - price["free_per_month"])
            out[sku] = {"calls": n, "cached": self.cached.get(sku, 0),
                        "list_usd": round(n * price["per_1000"] / 1000, 2),
                        "after_free_usd": round(billable * price["per_1000"] / 1000, 2)}
        return out
