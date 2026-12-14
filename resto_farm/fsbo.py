"""Restaurants for sale by their owners: Ottawa Kijiji ads that no realtor or
business broker represents, checked against MLS, new ones only.

An owner who has signed with a brokerage (MLS) or a business broker must not
be approached, so an ad is dropped when:
  - Kijiji says a business account posted it (brokerages post that way);
  - its text names a brokerage, a broker, MLS or realtor.ca;
  - its address, or its asking price in the same area, matches an active
    Ottawa commercial MLS listing.
What is left is checked by hand on the first call: "have you signed with
anyone?"

BusinessesForSale and BizQuest refuse scripted reads, and every Ottawa
restaurant on them in December 2026 was broker-listed, so only Kijiji is read.
"""

import json
import re
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone

from . import address

KIJIJI = "https://www.kijiji.ca"
# Ottawa (location 1700185) and Ottawa-Gatineau (1700184) keyword searches.
SEARCHES = [
    "b-ottawa/restaurant-for-sale/k0l1700185",
    "b-ottawa/restaurant-sale-by-owner/k0l1700185",
    "b-ottawa/restaurant-business-for-sale/k0l1700185",
    "b-ottawa/pizzeria-for-sale/k0l1700185",
    "b-ottawa/pizza-business-for-sale/k0l1700185",
    "b-ottawa/cafe-for-sale/k0l1700185",
    "b-ottawa/cafe-business-for-sale/k0l1700185",
    "b-ottawa/coffee-shop-for-sale/k0l1700185",
    "b-ottawa/bakery-for-sale/k0l1700185",
    "b-ottawa/take-out-for-sale/k0l1700185",
    "b-ottawa/shawarma-for-sale/k0l1700185",
    "b-ottawa/bar-for-sale/k0l1700185",
    "b-ottawa/food-business-for-sale/k0l1700185",
    "b-ottawa/turn-key-restaurant/k0l1700185",
    "b-ottawa/restaurant-turn-key/k0l1700185",
    "b-ottawa/pizza-restaurant/k0l1700185",
    "b-ottawa-gatineau-area/ottawa-restaurant-for-sale/k0l1700184",
    "b-real-estate/ottawa-gatineau-area/restaurants-for-sale/k0c34l1700184",
]
UA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130 Safari/537.36"

NOT_A_BUSINESS = re.compile(r"\bPOS\b|point of sale|equipment|appliance|fridge|freezer|cooler panel|mixer|tables?\b|chairs?\b|"
                            r"\bsigns?\b|print|food truck|step van|hiring|\bjob\b|staff|wanted|visuali[sz]ation|leaderboard|"
                            r"for rent|for lease|\bcondo\b|\d\s?bed|bathroom|camtainer|tray", re.I)
# "No agents please" is an owner talking, not a sign of representation.
NO_AGENTS = re.compile(r"\b(?:no|not|without|pas de|sans)\s+(?:real ?estate\s+)?(?:agents?|realtors?|brokers?|brokerages?|"
                       r"courtiers?)(?:\s+(?:please|svp))?", re.I)
REPRESENTED = re.compile(r"\bMLS\b|realtor\.ca|realty|brokerage|\bbroker\b|royal lepage|re/?max|century ?21|\bexp\b|"
                         r"coldwell|keller williams|sutton|sunbelt|carve real estate|sales representative|"
                         r"real estate (?:agent|team)", re.I)
PRICE = re.compile(r"(?:asking(?: price)?|price)\s*[:\-]?\s*\$\s*([\d,]+(?:\.\d+)?)\s*(k\b)?", re.I)


def _get(url, opener=None, tries=3):
    req = urllib.request.Request(url, headers={"User-Agent": UA, "Accept-Language": "en-CA,en"})
    for attempt in range(tries):
        try:
            with (opener or urllib.request.urlopen)(req, timeout=30) as r:
                return r.read().decode("utf-8", "replace")
        except urllib.error.HTTPError as e:
            if e.code in (429, 500, 502, 503) and attempt < tries - 1:
                time.sleep(5 * (attempt + 1))
                continue
            raise
        except urllib.error.URLError:
            if attempt < tries - 1:
                time.sleep(5 * (attempt + 1))
                continue
            raise


def _state(html):
    m = re.search(r'<script id="__NEXT_DATA__"[^>]*>(.*?)</script>', html, re.S)
    if not m:
        return {}
    return json.loads(m.group(1)).get("props", {}).get("pageProps", {}).get("__APOLLO_STATE__", {}) or {}


def _price(listing, text):
    p = listing.get("price") or {}
    if p.get("amount"):
        return p["amount"] / 100
    m = PRICE.search(text or "")
    if m:
        v = float(m.group(1).replace(",", ""))
        return v * 1000 if m.group(2) else v
    return None


def search(opener=None, pause=1.0):
    """Every ad id the searches return: {id: url}."""
    found = {}
    for path in SEARCHES:
        for key, v in _state(_get(f"{KIJIJI}/{path}", opener)).items():
            if key.split(":")[0].endswith("Listing") and v.get("id") and v.get("url"):
                found.setdefault(str(v["id"]), {"url": v["url"], "title": v.get("title") or "",
                                                "description": v.get("description") or ""})
        time.sleep(pause)
    return found


def details(ad_id, url, opener=None):
    """One ad: title, full text, seller type, poster, address, price, dates."""
    st = _state(_get(url, opener))
    listing = next((v for k, v in st.items() if k.split(":")[0].endswith("Listing") and str(v.get("id")) == ad_id), {})
    poster = (listing.get("posterInfo") or {})
    profile = st.get(f"StandardProfileV2:{poster.get('posterId')}") or {}
    loc = listing.get("location") or {}
    text = (listing.get("title") or "") + "\n" + (listing.get("description") or "")
    return {
        "id": ad_id, "url": url, "title": (listing.get("title") or "").strip(),
        "description": listing.get("description") or "",
        "seller_type": poster.get("sellerType") or profile.get("userType") or "",
        "poster": profile.get("name") or "", "poster_listings": profile.get("numberOfListings"),
        "location": loc.get("address") or loc.get("name") or "",
        "price": _price(listing, text), "posted": (listing.get("activationDate") or "")[:10],
        "views": (listing.get("metrics") or {}).get("views"), "status": listing.get("status") or "",
    }


# A restaurant business, not a bar stool: a food-business word, plus at
# least two signs the ad sells a going business.
FOOD_BUSINESS = re.compile(r"restaurant|pizzeria|pizza (?:shop|place|restaurant|business|store)|bistro|shawarma|"
                           r"take[- ]?out|bakery|diner|eatery|sushi|caf[eé] (?:business|for sale)|coffee shop|"
                           r"food business|\bpub\b|sports bar|bar (?:and|&) grill|burger (?:shop|joint|restaurant)", re.I)
BUSINESS_SIGNS = re.compile(r"turn[- ]?key|business for sale|sale of business|for sale|asking|established|customer base|"
                            r"\blease\b|\brent\b|revenue|\bsales\b|profit|chattels|equipment included|"
                            r"dine[- ]?in|seating|family[- ]owned|operating|appliances|walk[- ]in cooler|hood|serious (?:buyers|inquiries)|new owner|ownership|owner is|uber ?eats|doordash|skip ?the ?dishes|location", re.I)


def looks_like_restaurant_sale(title, description, price=None):
    text = f"{title}\n{description}"
    if NOT_A_BUSINESS.search(title) or not FOOD_BUSINESS.search(text):
        return False
    if price is not None and price < 10000:  # a business, not an item
        return False
    return len({m.group(0).lower() for m in BUSINESS_SIGNS.finditer(text)}) >= 2


ADDR = re.compile(r"\b(\d{1,5}[a-z]?)\s+((?:[A-Za-zÀ-ÿ'.\-]+\s){0,3}?(?:street|st|road|rd|avenue|ave|boulevard|blvd|"
                  r"drive|dr|way|chemin|rue|crescent|cres|place|pl|court|crt|lane|parkway|pkwy)\b\.?"
                  r"(?:\s+(?:east|west|north|south|e|w|n|s)\b)?)", re.I)


def addresses(text):
    """Civic addresses written in an ad: {'1730 montreal', ...}."""
    out = set()
    for m in ADDR.finditer(text or ""):
        k = address.addr_key(m.group(1), m.group(2))
        if k:
            out.add(k)
    for m in re.finditer(r"\b(\d{1,5})\s+(?:rue|chemin|boulevard|boul|avenue)\s+(?:de\s+|du\s+|des\s+)?([A-Za-zÀ-ÿ'\-]+)", text or "", re.I):
        out.add(address.addr_key(m.group(1), m.group(2)))
    return {k for k in out if k}


def mls_index(records):
    """Active Ottawa commercial MLS listings by address key and by price."""
    by_addr, by_price = {}, {}
    for r in records:
        k, _, street = address.from_mls(r)
        if k:
            by_addr.setdefault(k, []).append(r)
        if r.get("ListPrice") and r["ListPrice"] > 1000:
            by_price.setdefault(round(r["ListPrice"]), []).append(r)
    return by_addr, by_price


# Far enough from Ottawa that it is not this farm (Kijiji's Ottawa area reaches them).
AWAY = re.compile(r"\b(?:cornwall|kingston|brockville|pembroke|hawkesbury|renfrew|smiths falls|perth|arnprior|"
                  r"montr[eé]al,? (?:qc|quebec)|toronto|belleville|petawawa|mont-tremblant)\b", re.I)


def check(ad, index):
    """(verdict, reason): verdict is 'owner' or 'represented'."""
    text = ad["title"] + "\n" + ad["description"]
    if ad["seller_type"] and ad["seller_type"].upper() != "FSBO":
        return "represented", f"posted by a business account ({ad['seller_type'] or 'business'}: {ad['poster']})"
    m = REPRESENTED.search(NO_AGENTS.sub(" ", text))
    if m:
        return "represented", f"the ad mentions {m.group(0)!r}"
    m = AWAY.search(text + "\n" + ad["location"])
    if m:
        return "away", f"outside Ottawa ({m.group(0)})"
    by_addr, by_price = index
    for k in addresses(text + "\n" + ad["location"]):
        if k in by_addr:
            r = by_addr[k][0]
            return "represented", f"on MLS: {r.get('UnparsedAddress', '')[:60]} with {r.get('ListOfficeName', '?')}"
    if ad["price"] and round(ad["price"]) in by_price:
        food = [r for r in by_price[round(ad["price"])] if set(r.get("BusinessType") or []) & FOOD_TYPES]
        if food:
            r = food[0]
            return "represented", (f"same asking price as an MLS food listing: {r.get('UnparsedAddress', '')[:60]} "
                                   f"with {r.get('ListOfficeName', '?')} (check)")
    return "owner", "owner ad; not on MLS by address" + ("" if addresses(text) else " (no street number in the ad: confirm by phone)")


FOOD_TYPES = {"Restaurant", "Cafe", "Bar/Tavern/Pub", "Pub", "Fast Food/Takeout", "Pizzeria", "Coffee/Donut Shop",
              "Bakery", "Delicatessen", "Caterer/Cafeteria", "Cafeteria", "Food Court Outlet", "Hospitality/Food Related"}


def run(state_path, mls_records, opener=None, pause=1.0, log=print):
    """Read Kijiji, keep restaurant sales, check each, remember what was seen.
    Returns (new owner ads, still-listed owner ads seen before, represented count, gone)."""
    try:
        with open(state_path) as f:
            seen = json.load(f)
    except (FileNotFoundError, json.JSONDecodeError):
        seen = {}
    index = mls_index(mls_records)
    now = datetime.now(timezone.utc).isoformat(timespec="seconds")
    found = search(opener, pause)
    log(f"Kijiji: {len(found)} ads from {len(SEARCHES)} searches")
    new, again, represented = [], [], 0
    for ad_id, s in found.items():
        # Search results carry only the start of the ad: a light first pass.
        if NOT_A_BUSINESS.search(s["title"]) or not FOOD_BUSINESS.search(s["title"] + " " + s["description"]):
            continue
        prev = seen.get(ad_id)
        if prev and prev.get("verdict") in ("represented", "away"):
            represented += prev["verdict"] == "represented"
            prev["last_seen"] = now
            continue
        ad = details(ad_id, s["url"], opener)
        time.sleep(pause)
        if not looks_like_restaurant_sale(ad["title"], ad["description"], ad["price"]) or ad["status"] not in ("", "ACTIVE"):
            continue
        verdict, reason = check(ad, index)
        ad.update(verdict=verdict, reason=reason)
        if verdict == "represented":
            represented += 1
        elif verdict == "away":
            pass
        elif prev:
            again.append(ad)
        else:
            new.append(ad)
        seen[ad_id] = {"verdict": verdict, "reason": reason, "title": ad["title"], "url": ad["url"],
                       "first_seen": (prev or {}).get("first_seen", now), "last_seen": now}
    gone = [dict(v, id=k) for k, v in seen.items()
            if v.get("verdict") == "owner" and v.get("last_seen") != now and not v.get("gone")]
    for g in gone:
        seen[g["id"]]["gone"] = now
    with open(state_path, "w") as f:
        json.dump(seen, f, indent=1)
    return new, again, represented, gone


def _money(v):
    return f"${v:,.0f}" if v else "price not shown"


def summary(new, again, represented, gone, day):
    out = [f"# Restaurants for sale by owner, Ottawa, {day}", "",
           f"**{len(new)} new** owner ad{'s' if len(new) != 1 else ''}; {len(again)} still up from earlier; "
           f"{represented} represented by a realtor or broker (left out).", ""]

    def block(ad):
        snippet = re.sub(r"\s+", " ", ad["description"]).strip()[:280]
        return [f"### {ad['title']}", "",
                f"- **Asking:** {_money(ad['price'])} | **Where:** {ad['location'] or '?'} | **Posted:** {ad['posted']}"
                f" | **Views:** {ad['views'] if ad['views'] is not None else '?'}",
                f"- **Seller:** {ad['poster'] or '?'} (Kijiji: {ad['seller_type'] or '?'})",
                f"- **MLS check:** {ad['reason']}",
                f"- {snippet}{'…' if len(ad['description']) > 280 else ''}",
                f"- {ad['url']}", ""]

    if new:
        out += ["## New", ""]
        for ad in new:
            out += block(ad)
    if again:
        out += ["## Still for sale (seen before)", ""]
        for ad in again:
            out.append(f"- {ad['title']} — {_money(ad['price'])}, {ad['location'] or '?'}, since {ad['posted']}: {ad['url']}")
        out.append("")
    if gone:
        out += ["## Ad taken down (sold, listed with someone, or given up?)", ""]
        out += [f"- {g['title']}: {g['url']}" for g in gone] + [""]
    out += ["Before you call: ask whether they have signed with a realtor or business broker. "
            "If they have, stop there.", ""]
    return "\n".join(out)
