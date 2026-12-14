"""Match MLS listings to restaurants, score each restaurant 0-100, and find
what changed since the last run. The weights are explained in README.md."""

from . import address
from .mls import HOT, SOLD, WARM

W_HOT = 50              # expired / terminated / suspended / withdrawn listing here (24 months)
W_HOT_PLAZA = 25        # the same, at a plaza address where the unit can't tell which restaurant
W_CLOSED_TEMP = 25      # Google: temporarily closed
W_RATING = 10           # rating under LOW_RATING, or down since last run
W_QUIET = 10            # almost no new reviews since last run
LOW_RATING = 3.8
RATING_DROP = 0.1
QUIET_REVIEWS = 1       # at most this many new reviews between monthly runs


def on_corridor(m, corridors):
    """The corridor an MLS listing's street and number put it on, or ''."""
    try:
        num = int("".join(ch for ch in m["number"] if ch.isdigit()) or -1)
    except ValueError:
        num = -1
    for c in corridors:
        lo, hi = c.get("numbers") or (0, 10 ** 9)
        if m["street"] in {address.street_key(s) for s in c["streets"]} and lo <= num <= hi:
            return c["name"]
    return ""


def match(places, listings):
    """{place_id: [(listing, how)]} where how is 'unit', 'address' or 'plaza',
    and the listings on a corridor that matched nobody."""
    by_addr = {}
    for p in places:
        if p["addr_key"]:
            by_addr.setdefault(p["addr_key"], []).append(p)
    out, unmatched = {}, []
    for m in listings:
        here = by_addr.get(m["addr_key"], []) if m["addr_key"] else []
        same_unit = [p for p in here if m["unit"] and p["unit"] == m["unit"]]
        if same_unit:
            hits, how = same_unit, "unit"
        elif len(here) == 1 and not (m["unit"] and here[0]["unit"]):
            hits, how = here, "address"
        else:
            # Several restaurants at one civic number: only the ones whose unit
            # isn't known to differ.
            hits = [p for p in here if not (m["unit"] and p["unit"])]
            how = "plaza"
        for p in hits:
            out.setdefault(p["place_id"], []).append((m, how))
        if not hits and m.get("corridor"):
            unmatched.append(m)
    return out, unmatched


def _money(v):
    return f"${v:,.0f}" if v and v > 10 else "price not shown"


def score(place, matches, prev, occupants):
    """One restaurant: {place_id, score, tags, notes, mls_keys}."""
    pts, notes, tags = 0, [], ["Resto-Farm", place["corridor"]]
    flags = set()

    hot = [(m, how) for m, how in matches if m["signal"] == HOT]
    if hot:
        m, how = max(hot, key=lambda x: (x[1] != "plaza", x[0]["off_date"] or ""))
        w = W_HOT_PLAZA if how == "plaza" else W_HOT
        pts += w
        flags.add("HOT")
        where = " (same plaza, unit unclear: check)" if how == "plaza" else ""
        notes.append(f"+{w} MLS {m['label']}{where} {m['off_date'] or ''}: {m['transaction'].lower()}, "
                     f"{_money(m['list_price'])}, listed {m['list_date'] or '?'} with {m['brokerage'] or '?'}")
    # Listed now: the owner is under a listing agreement with another
    # brokerage, so they must not be approached. No points; the restaurant is
    # held out of the mailing CSV and goes on the watch list until the
    # listing ends (then it comes back as HOT if it ended unsold).
    listed = False
    warm = [(m, how) for m, how in matches if m["signal"] == WARM]
    sure = [m for m, how in warm if how != "plaza"]
    if sure:
        m = sure[0]
        listed = True
        notes.append(f"LISTED with {m['brokerage'] or '?'} until {m['expires'] or '?'}: do not contact while listed")
    elif warm:
        m = warm[0][0]
        notes.append(f"a unit at this address is listed with {m['brokerage'] or '?'} (unit unclear): "
                     f"check it isn't this restaurant before contacting")
    sold = [m for m, how in matches if m["signal"] == SOLD and how != "plaza"]
    if sold:
        flags.add("NEW_OWNER")
        notes.append(f"business {sold[0]['label'].lower()} {sold[0]['off_date'] or ''}: new owner")

    if place["business_status"] == "CLOSED_TEMPORARILY":
        pts += W_CLOSED_TEMP
        notes.append(f"+{W_CLOSED_TEMP} Google shows it temporarily closed")

    rating, before = place["rating"], prev.get("rating") if prev else None
    if rating is not None and rating < LOW_RATING:
        pts += W_RATING
        notes.append(f"+{W_RATING} low rating {rating:.1f}")
    elif rating is not None and before is not None and rating <= before - RATING_DROP:
        pts += W_RATING
        notes.append(f"+{W_RATING} rating down {before:.1f} -> {rating:.1f}")

    if prev and place["rating_count"] is not None and prev.get("rating_count") is not None:
        new = place["rating_count"] - prev["rating_count"]
        if new <= QUIET_REVIEWS:
            pts += W_QUIET
            notes.append(f"+{W_QUIET} quiet: {max(new, 0)} new review{'s' if new != 1 else ''} since last run")

    if place["addr_key"]:
        others = {pid: n for pid, n in occupants.get((place["addr_key"], place["unit"] or ""), {}).items()
                  if pid != place["place_id"] and address.name_key(n) != address.name_key(place["name"])}
        if others:
            flags.add("NEW_OWNER")
            notes.append("new at this address, was " + ", ".join(sorted(set(others.values()))))

    tags += [t for t in ("HOT", "NEW_OWNER") if t in flags]
    return {"place_id": place["place_id"], "score": min(pts, 100), "tags": tags, "notes": notes, "listed": listed,
            "mls_keys": sorted({m["listing_key"] for m, _ in matches})}


def changes(cur_places, prev_places, cur_mls, prev_mls, corridors_now, since=""):
    """What moved since the last run (started on day `since`). Only corridors
    searched in both runs count. A listing the last run never saw (a new CSV
    import, say) is new only if its date is after `since`."""
    out = {"disappeared": [], "renamed": [], "newly_closed": [], "new_places": [], "newly_listed": [], "newly_expired": []}
    if prev_places is None:
        return out
    live = set(corridors_now)
    for pid, p in prev_places.items():
        if p["corridor"] in live and pid not in cur_places and not p["chain"]:
            out["disappeared"].append(p)
    for pid, p in cur_places.items():
        if p["chain"]:
            continue
        before = prev_places.get(pid)
        if before is None:
            if p["corridor"] in {q["corridor"] for q in prev_places.values()}:
                out["new_places"].append(p)
            continue
        if address.name_key(before["name"]) != address.name_key(p["name"]):
            out["renamed"].append((before, p))
        if p["business_status"] != before["business_status"] and (p["business_status"] or "").startswith("CLOSED"):
            out["newly_closed"].append(p)
    for key, m in cur_mls.items():
        if not m["corridor"]:
            continue
        was = (prev_mls or {}).get(key)
        if m["signal"] == WARM and (was["signal"] != WARM if was else (m["list_date"] or "9") >= since):
            out["newly_listed"].append(m)
        if m["signal"] == HOT and (was["signal"] != HOT if was else (m["off_date"] or "9") >= since):
            out["newly_expired"].append(m)
    return out
